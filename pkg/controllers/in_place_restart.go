/*
Copyright The Kubernetes Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at
    http://www.apache.org/licenses/LICENSE-2.0
Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
)

type jobSlot struct {
	replicatedJob string
	jobIndex      int
}

type jobPodProgress struct {
	complete         bool
	completedIndexes map[int]struct{}
	nonIndexedDone   int
	jobSucceeded     int
	readyIndexes     map[int]struct{}
	unreadyIndexes   map[int]struct{}
	unindexedActive  int
	unindexedUnready bool
}

type inPlaceRestartPodState struct {
	attempts       []int32
	coveredActive  int
	completedCount int
}

// isInPlaceRestartStrategy returns true if the JobSet is configured to use the in-place restart strategy.
func isInPlaceRestartStrategy(js *jobset.JobSet) bool {
	return js.Spec.FailurePolicy != nil && js.Spec.FailurePolicy.RestartStrategy == jobset.InPlaceRestart
}

// reconcileInPlaceRestart reconciles the in-place restart for the JobSet.
func (r *JobSetReconciler) reconcileInPlaceRestart(ctx context.Context, js *jobset.JobSet, ownedJobs *childJobs, updateStatusOpts *statusUpdateOpts) error {
	log := ctrl.LoggerFrom(ctx)
	log.V(2).Info("Reconciling in-place restart")

	// Get Pods associated with this JobSet
	associatedPods, err := r.getAssociatedPods(ctx, js)
	if err != nil {
		log.Error(err, "getting associated pods")
		return err
	}
	rjobs := buildReplicatedJobMap(js)
	currentPods := filterCurrentPods(js, rjobs, associatedPods)

	// Fail JobSet if any container has exceeded max restarts
	// This is only done for handling the specific edge case of a container failing so fast that the barrier is never lifted
	maxContainerRestartCount := getMaxContainerRestartCount(currentPods)
	if maxContainerRestartCount > js.Spec.FailurePolicy.MaxRestarts {
		log.Info("Individual container restart count has exceeded max restarts, failing JobSet")
		setJobSetFailedCondition(js, constants.ReachedMaxRestartsReason, constants.ReachedMaxRestartsMessage, updateStatusOpts)
		return nil
	}

	// Extract Pod in-place restart attempts and slot coverage from associated Pods and owned Jobs
	podState, err := getPodInPlaceRestartState(js, rjobs, ownedJobs, currentPods)
	if err != nil {
		log.Error(err, "getting Pod in-place restart attempts")
		return err
	}

	// Fail JobSet if any Pod in-place restart attempt that counts towards max restarts exceeds max restarts
	if exceededMaxRestarts(js, podState.attempts) {
		log.Info("JobSet has exceeded max restarts during in-place restart, failing JobSet")
		setJobSetFailedCondition(js, constants.ReachedMaxRestartsReason, constants.ReachedMaxRestartsMessage, updateStatusOpts)
		return nil
	}

	// Get total number of pods
	totalNumberOfPods, err := getTotalNumberOfPods(js)
	if err != nil {
		log.Error(err, "getting total number of pods")
		return err
	}
	expectedActivePods := totalNumberOfPods - podState.completedCount

	// If all remaining active slots are covered and all active Pods share the same in-place restart attempt,
	// set the current in-place restart attempt to the common value so agents lift their barriers.
	// This is idempotent.
	if expectedActivePods > 0 && podState.coveredActive == expectedActivePods && allEqual(podState.attempts) {
		updateCurrentInPlaceRestartAttempt(log, js, podState.attempts, updateStatusOpts)
		return nil
	}

	// Otherwise, if there is no Pod in-place restart attempt or if the maximum Pod in-place restart attempt is 0, ignore
	// This is expected when the JobSet is first created
	if len(podState.attempts) == 0 || slices.Max(podState.attempts) == 0 {
		return nil
	}

	// Otherwise, there is a mismatch in the Pod in-place restart attempts, so set the previous in-place restart attempt to the maximum value minus one
	// This is done to make sure Pods not in the latest in-place restart attempt are restarted in-place to reach the latest in-place restart attempt
	// This is idempotent
	updatePreviousInPlaceRestartAttempt(log, js, podState.attempts, updateStatusOpts)

	return nil
}

// getAssociatedPods returns all pods associated with the JobSet.
func (r *JobSetReconciler) getAssociatedPods(ctx context.Context, js *jobset.JobSet) (*corev1.PodList, error) {
	namespacedJobSet := js.Namespace + "/" + js.Name
	var associatedPods corev1.PodList
	if err := r.List(ctx, &associatedPods, client.InNamespace(js.Namespace), client.MatchingFields{
		constants.PodsIndexByJobSetKey: namespacedJobSet,
	}); err != nil {
		return nil, err
	}

	return &associatedPods, nil
}

// getMaxContainerRestartCount returns the maximum restart count of containers in the associated Pods.
func getMaxContainerRestartCount(associatedPods *corev1.PodList) int32 {
	maxRestartCount := int32(0)
	for _, pod := range associatedPods.Items {
		for _, containerStatus := range pod.Status.InitContainerStatuses {
			if containerStatus.RestartCount > maxRestartCount {
				maxRestartCount = containerStatus.RestartCount
			}
		}
		for _, containerStatus := range pod.Status.ContainerStatuses {
			if containerStatus.RestartCount > maxRestartCount {
				maxRestartCount = containerStatus.RestartCount
			}
		}
	}

	return maxRestartCount
}

func buildReplicatedJobMap(js *jobset.JobSet) map[string]*jobset.ReplicatedJob {
	if js == nil {
		return nil
	}
	rjobs := make(map[string]*jobset.ReplicatedJob, len(js.Spec.ReplicatedJobs))
	for i := range js.Spec.ReplicatedJobs {
		rjob := &js.Spec.ReplicatedJobs[i]
		rjobs[rjob.Name] = rjob
	}
	return rjobs
}

func getJobProgress(byJob map[jobSlot]*jobPodProgress, jslot jobSlot) *jobPodProgress {
	p, ok := byJob[jslot]
	if !ok {
		p = &jobPodProgress{}
		byJob[jslot] = p
	}
	return p
}

// filterCurrentPods returns associated Pods excluding terminating Pods, Pods from prior restarts, and out-of-bounds or invalid indices.
func filterCurrentPods(js *jobset.JobSet, rjobs map[string]*jobset.ReplicatedJob, associatedPods *corev1.PodList) *corev1.PodList {
	jobRestartsByRJob := make(map[string][]int32, len(js.Status.ReplicatedJobsStatus))
	for i := range js.Status.ReplicatedJobsStatus {
		rjs := &js.Status.ReplicatedJobsStatus[i]
		jobRestartsByRJob[rjs.Name] = rjs.JobRestarts
	}

	n := 0
	for i := range associatedPods.Items {
		if isCurrentPod(js, rjobs, &associatedPods.Items[i], jobRestartsByRJob) {
			if n != i {
				associatedPods.Items[n] = associatedPods.Items[i]
			}
			n++
		}
	}
	return &corev1.PodList{Items: associatedPods.Items[:n]}
}

func isCurrentPod(js *jobset.JobSet, rjobs map[string]*jobset.ReplicatedJob, pod *corev1.Pod, jobRestartsByRJob map[string][]int32) bool {
	if !pod.DeletionTimestamp.IsZero() {
		return false
	}
	if js.UID != "" {
		if podUID, ok := pod.Labels[jobset.JobSetUIDKey]; ok && podUID != string(js.UID) {
			return false
		}
	}
	if rawRestarts, ok := pod.Labels[constants.RestartsKey]; ok {
		if restarts, err := strconv.Atoi(rawRestarts); err == nil && restarts < int(js.Status.Restarts) {
			return false
		}
	}
	rjobName := pod.Labels[jobset.ReplicatedJobNameKey]
	var rjob *jobset.ReplicatedJob
	if rjobName != "" {
		rjob = rjobs[rjobName]
		if rjob == nil {
			return false
		}
		if rawJobIdx, ok := pod.Labels[jobset.JobIndexKey]; ok {
			jobIdx, err := strconv.Atoi(rawJobIdx)
			if err != nil || jobIdx < 0 || jobIdx >= int(rjob.Replicas) {
				return false
			}
			if rawJobRestarts, ok := pod.Labels[constants.JobRestartAttemptKey]; ok {
				if jobRestarts, err := strconv.Atoi(rawJobRestarts); err == nil {
					currentJobRestarts := jobRestartsByRJob[rjobName]
					if jobIdx < len(currentJobRestarts) && jobRestarts < int(currentJobRestarts[jobIdx]) {
						return false
					}
				}
			}
		}
	}
	if rawCompIdx, ok := pod.Annotations[batchv1.JobCompletionIndexAnnotation]; ok {
		compIdx, err := strconv.Atoi(rawCompIdx)
		if err != nil || compIdx < 0 {
			return false
		}
		if rjob != nil && rjob.Template.Spec.Completions != nil && compIdx >= int(*rjob.Template.Spec.Completions) {
			return false
		}
	}
	return true
}

// getPodInPlaceRestartState returns active Pod restart attempts, distinct covered active slots,
// and distinct completed slots combined with current Job status for PodGC resilience.
func getPodInPlaceRestartState(js *jobset.JobSet, rjobs map[string]*jobset.ReplicatedJob, ownedJobs *childJobs, associatedPods *corev1.PodList) (inPlaceRestartPodState, error) {
	byJob := make(map[jobSlot]*jobPodProgress)
	collectCompletedJobSlots(js, ownedJobs, rjobs, byJob)

	unindexedSucceededOther := 0
	for i := range associatedPods.Items {
		pod := &associatedPods.Items[i]
		if !pod.DeletionTimestamp.IsZero() || pod.Status.Phase != corev1.PodSucceeded {
			continue
		}
		jslot, ok := getJobSlot(pod, rjobs)
		if !ok {
			unindexedSucceededOther++
			continue
		}
		p := getJobProgress(byJob, jslot)
		if p.complete {
			continue
		}
		if compIdx, ok := getCompletionIndex(pod, rjobs[jslot.replicatedJob].Template.Spec.Completions); ok {
			if p.completedIndexes == nil {
				p.completedIndexes = make(map[int]struct{})
			}
			p.completedIndexes[compIdx] = struct{}{}
		} else {
			p.nonIndexedDone++
		}
	}

	attempts := []int32{}
	unindexedActiveOther := 0
	for i := range associatedPods.Items {
		pod := &associatedPods.Items[i]
		if !pod.DeletionTimestamp.IsZero() || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		jslot, hasJobSlot := getJobSlot(pod, rjobs)
		var p *jobPodProgress
		var compIdx int
		var hasCompIdx bool
		if hasJobSlot {
			p = getJobProgress(byJob, jslot)
			if p.complete {
				continue
			}
			compIdx, hasCompIdx = getCompletionIndex(pod, rjobs[jslot.replicatedJob].Template.Spec.Completions)
			if hasCompIdx {
				if _, completed := p.completedIndexes[compIdx]; completed {
					continue
				}
			}
		}
		rawPodInPlaceRestartAttempt, ok := pod.Annotations[jobset.InPlaceRestartAttemptKey]
		// Skip it if the annotation is missing
		// It is likely due to the time between the Pod being created and the agent creating the annotation
		if !ok {
			if hasCompIdx {
				if p.unreadyIndexes == nil {
					p.unreadyIndexes = make(map[int]struct{})
				}
				p.unreadyIndexes[compIdx] = struct{}{}
			} else if hasJobSlot {
				p.unindexedUnready = true
			}
			continue
		}
		podInPlaceRestartAttempt, err := strconv.Atoi(rawPodInPlaceRestartAttempt)
		if err != nil || podInPlaceRestartAttempt < 0 {
			return inPlaceRestartPodState{}, fmt.Errorf("invalid value for annotation %s, must be non-negative integer", jobset.InPlaceRestartAttemptKey)
		}
		attempts = append(attempts, int32(podInPlaceRestartAttempt))
		if hasCompIdx {
			if p.readyIndexes == nil {
				p.readyIndexes = make(map[int]struct{})
			}
			p.readyIndexes[compIdx] = struct{}{}
		} else if hasJobSlot {
			p.unindexedActive++
		} else {
			unindexedActiveOther++
		}
	}

	completedCount := unindexedSucceededOther
	coveredActive := unindexedActiveOther
	for jslot, p := range byJob {
		rjob := rjobs[jslot.replicatedJob]
		if rjob == nil || rjob.Template.Spec.Completions == nil || *rjob.Template.Spec.Completions <= 0 {
			completedCount += p.nonIndexedDone
			if !p.unindexedUnready {
				coveredActive += p.unindexedActive
			}
			continue
		}
		completions := int(*rjob.Template.Spec.Completions)
		if p.complete {
			completedCount += completions
			continue
		}
		done := min(completions, max(len(p.completedIndexes)+p.nonIndexedDone, p.jobSucceeded))
		completedCount += done

		readyIdx := 0
		for idx := range p.readyIndexes {
			if _, unready := p.unreadyIndexes[idx]; !unready {
				readyIdx++
			}
		}
		coveredActive += readyIdx
		if !p.unindexedUnready {
			if remaining := completions - done - readyIdx; remaining > 0 {
				coveredActive += min(p.unindexedActive, remaining)
			}
		}
	}

	return inPlaceRestartPodState{
		attempts:       attempts,
		coveredActive:  coveredActive,
		completedCount: completedCount,
	}, nil
}

func collectCompletedJobSlots(js *jobset.JobSet, ownedJobs *childJobs, rjobs map[string]*jobset.ReplicatedJob, byJob map[jobSlot]*jobPodProgress) {
	if ownedJobs == nil {
		return
	}
	collect := func(jobs []*batchv1.Job, fromSuccessful bool) {
		for _, job := range jobs {
			if job == nil || !job.DeletionTimestamp.IsZero() {
				continue
			}
			if js != nil && js.UID != "" {
				if uid, ok := job.Labels[jobset.JobSetUIDKey]; ok && uid != string(js.UID) {
					continue
				}
			}
			jslot, ok := getJobSlot(job, rjobs)
			if !ok {
				continue
			}
			completions := rjobs[jslot.replicatedJob].Template.Spec.Completions
			if completions == nil || *completions <= 0 {
				continue
			}
			p := getJobProgress(byJob, jslot)
			if p.complete {
				continue
			}
			_, finishedType := JobFinished(job)
			if fromSuccessful || finishedType == batchv1.JobComplete {
				p.complete = true
				continue
			}
			if job.Status.CompletedIndexes != "" {
				if p.completedIndexes == nil {
					p.completedIndexes = make(map[int]struct{})
				}
				addCompletedIndexes(p.completedIndexes, job.Status.CompletedIndexes, int(*completions))
				continue
			}
			if job.Status.Succeeded <= 0 {
				continue
			}
			isIndexed := job.Spec.CompletionMode != nil && *job.Spec.CompletionMode == batchv1.IndexedCompletion
			if !isIndexed {
				p.jobSucceeded = max(p.jobSucceeded, min(int(job.Status.Succeeded), int(*completions)))
			} else if int(job.Status.Succeeded) >= int(*completions) {
				p.complete = true
			}
		}
	}
	collect(ownedJobs.successful, true)
	collect(ownedJobs.active, false)
}

func getJobSlot(obj metav1.Object, rjobs map[string]*jobset.ReplicatedJob) (jobSlot, bool) {
	labels := obj.GetLabels()
	rjobName := labels[jobset.ReplicatedJobNameKey]
	if rjobName == "" {
		return jobSlot{}, false
	}
	rjob := rjobs[rjobName]
	if rjob == nil || rjob.Replicas <= 0 {
		return jobSlot{}, false
	}
	jobIdx := 0
	if rawJobIdx, ok := labels[jobset.JobIndexKey]; ok {
		parsed, err := strconv.Atoi(rawJobIdx)
		if err != nil || parsed < 0 || parsed >= int(rjob.Replicas) {
			return jobSlot{}, false
		}
		jobIdx = parsed
	} else if rjob.Replicas > 1 {
		return jobSlot{}, false
	}
	return jobSlot{replicatedJob: rjobName, jobIndex: jobIdx}, true
}

func getCompletionIndex(pod *corev1.Pod, completions *int32) (int, bool) {
	if completions == nil || *completions <= 0 {
		return 0, false
	}
	rawCompIdx, ok := pod.Annotations[batchv1.JobCompletionIndexAnnotation]
	if !ok {
		return 0, false
	}
	compIdx, err := strconv.Atoi(rawCompIdx)
	if err != nil || compIdx < 0 || compIdx >= int(*completions) {
		return 0, false
	}
	return compIdx, true
}

func addCompletedIndexes(indexes map[int]struct{}, completedIndexes string, completions int) {
	if completedIndexes == "" || completions <= 0 {
		return
	}
	for _, token := range strings.Split(completedIndexes, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		startStr, endStr, hasRange := strings.Cut(token, "-")
		if !hasRange {
			idx, err := strconv.Atoi(startStr)
			if err != nil || idx < 0 || idx >= completions {
				continue
			}
			indexes[idx] = struct{}{}
			continue
		}
		start, err := strconv.Atoi(startStr)
		if err != nil {
			continue
		}
		end, err := strconv.Atoi(endStr)
		if err != nil {
			continue
		}
		if start < 0 {
			start = 0
		}
		if end >= completions {
			end = completions - 1
		}
		for idx := start; idx <= end; idx++ {
			indexes[idx] = struct{}{}
		}
	}
}

// exceededMaxRestarts returns true if the restarts that count towards max restarts, including the in-place
// restarts derived from the highest Pod in-place restart attempt, exceed max restarts.
//
// Pods recreated by a JobSet restart or by a single Job restart start at the next in-place restart attempt,
// so a recreation also advances the attempt. All recreations are subtracted from the attempt and the counted
// ones (RestartJobSet and RestartJob) are added back from the restart counters, so recreations that do not
// count towards max restarts (RestartJobSetAndIgnoreMaxRestarts and RestartJobAndIgnoreMaxRestarts) are
// ignored. Recreations triggered before the previous ones are in sync share one attempt, so the in-place
// part is clamped at zero, like inPlaceRestartsCountTowardsMax, and cannot offset counted recreations.
func exceededMaxRestarts(js *jobset.JobSet, podInPlaceRestartAttempts []int32) bool {
	podInPlaceRestartAttempt := int32(0)
	if len(podInPlaceRestartAttempts) > 0 {
		podInPlaceRestartAttempt = slices.Max(podInPlaceRestartAttempts)
	}
	inPlaceRestarts := max(0, podInPlaceRestartAttempt-js.Status.Restarts-sumJobRestarts(js))
	restartsCountTowardsMax := js.Status.RestartsCountTowardsMax + sumJobRestartsCountTowardsMax(js) + inPlaceRestarts

	return restartsCountTowardsMax > js.Spec.FailurePolicy.MaxRestarts
}

// getTotalNumberOfPods returns the total number of pods for the JobSet.
func getTotalNumberOfPods(js *jobset.JobSet) (int, error) {
	totalNumberOfPods := 0
	for _, rjob := range js.Spec.ReplicatedJobs {
		jobTemplate := rjob.Template
		if jobTemplate.Spec.Completions == nil || jobTemplate.Spec.Parallelism == nil || *jobTemplate.Spec.Completions != *jobTemplate.Spec.Parallelism {
			return 0, fmt.Errorf("%s: in-place restart requires jobTemplate.spec.completions == jobTemplate.spec.parallelism != nil", rjob.Name)
		}
		totalNumberOfPods += int(rjob.Replicas * *jobTemplate.Spec.Parallelism)
	}

	return totalNumberOfPods, nil
}

// allEqual returns true if all values in the slice are equal.
func allEqual(values []int32) bool {
	if len(values) == 0 {
		return false
	}
	for _, value := range values {
		if value != values[0] {
			return false
		}
	}

	return true
}

// updateCurrentInPlaceRestartAttempt updates the current in-place restart attempt of the JobSet.
func updateCurrentInPlaceRestartAttempt(log logr.Logger, js *jobset.JobSet, podInPlaceRestartAttempts []int32, updateStatusOpts *statusUpdateOpts) {
	// New value is the common value of all Pod in-place restart attempts
	// Since all values are equal, pick the first one
	newCurrentInPlaceRestartAttempt := podInPlaceRestartAttempts[0]
	// If the value didn't change, skip
	if js.Status.CurrentInPlaceRestartAttempt != nil && *js.Status.CurrentInPlaceRestartAttempt == newCurrentInPlaceRestartAttempt {
		return
	}
	// Else, update the status
	js.Status.CurrentInPlaceRestartAttempt = ptr.To(newCurrentInPlaceRestartAttempt)
	updateStatusOpts.shouldUpdate = true
	log.Info("Updated current in-place restart attempt", "currentInPlaceRestartAttempt", newCurrentInPlaceRestartAttempt)
}

// updatePreviousInPlaceRestartAttempt updates the previous in-place restart attempt of the JobSet.
func updatePreviousInPlaceRestartAttempt(log logr.Logger, js *jobset.JobSet, podInPlaceRestartAttempts []int32, updateStatusOpts *statusUpdateOpts) {
	// slices.Max(podInPlaceRestartAttempts) can't be calculated with empty slices
	// This is transient. Eventually the Pods start running and their agents create the annotation
	if len(podInPlaceRestartAttempts) == 0 {
		return
	}
	// New value is the maximum value of all Pod in-place restart attempts minus one
	newPreviousInPlaceRestartAttempt := slices.Max(podInPlaceRestartAttempts) - 1
	// If the new value is less than the old value, skip
	// This might happen while the JobSet is restarting since the Pod with the highest in-place restart attempt might not have been fully recreated yet
	if js.Status.PreviousInPlaceRestartAttempt != nil && newPreviousInPlaceRestartAttempt < *js.Status.PreviousInPlaceRestartAttempt {
		return
	}
	// If the value didn't change, skip
	if js.Status.PreviousInPlaceRestartAttempt != nil && *js.Status.PreviousInPlaceRestartAttempt == newPreviousInPlaceRestartAttempt {
		return
	}
	// Else, update the status
	js.Status.PreviousInPlaceRestartAttempt = ptr.To(newPreviousInPlaceRestartAttempt)
	updateStatusOpts.shouldUpdate = true
	log.Info("Updated previous in-place restart attempt", "previousInPlaceRestartAttempt", newPreviousInPlaceRestartAttempt)
}
