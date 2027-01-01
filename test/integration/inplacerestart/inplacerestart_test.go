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

package inplacerestarttest

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
	"sigs.k8s.io/jobset/pkg/features"
	testingutil "sigs.k8s.io/jobset/pkg/util/testing"
	testutil "sigs.k8s.io/jobset/test/util"
)

const (
	timeout  = 10 * time.Second
	interval = time.Millisecond * 250
)

var _ = ginkgo.Describe("JobSet with InPlaceRestart strategy", func() {
	var ns *corev1.Namespace

	ginkgo.BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "jobset-inplace-ns-"}}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
	})

	ginkgo.AfterEach(func() {
		gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
	})

	type testCase struct {
		maxRestarts int32
		// podInPlaceRestartAttempt is the in-place restart attempt reported by the agent on every Pod.
		podInPlaceRestartAttempt int32
		wantFailed               bool
	}

	ginkgo.DescribeTable("a failed Job counts in-place restarts towards maxRestarts",
		func(tc testCase) {
			js := inPlaceRestartJobSet(ns.Name, tc.maxRestarts)

			ginkgo.By("creating the JobSet")
			gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
			gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))

			ginkgo.By(fmt.Sprintf("creating Pods at in-place restart attempt %d", tc.podInPlaceRestartAttempt))
			createAnnotatedPods(js, tc.podInPlaceRestartAttempt)

			ginkgo.By("waiting for the JobSet to sync the current in-place restart attempt")
			gomega.Eventually(func(g gomega.Gomega) {
				var got jobset.JobSet
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
				g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.Equal(ptr.To(tc.podInPlaceRestartAttempt)))
			}, timeout, interval).Should(gomega.Succeed())

			ginkgo.By("failing a Job")
			var jobList batchv1.JobList
			gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).To(gomega.Succeed())
			gomega.Expect(jobList.Items).NotTo(gomega.BeEmpty())
			failJob(&jobList.Items[0])

			if tc.wantFailed {
				testutil.JobSetFailed(ctx, k8sClient, js, timeout)
				var got jobset.JobSet
				gomega.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
				failed := apimeta.FindStatusCondition(got.Status.Conditions, string(jobset.JobSetFailed))
				gomega.Expect(failed).NotTo(gomega.BeNil())
				gomega.Expect(failed.Reason).To(gomega.Equal(constants.ReachedMaxRestartsReason))
				gomega.Expect(got.Status.Restarts).To(gomega.BeZero())
				return
			}

			gomega.Eventually(func(g gomega.Gomega) {
				var got jobset.JobSet
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
				g.Expect(got.Status.Restarts).To(gomega.Equal(int32(1)))
				g.Expect(got.Status.RestartsCountTowardsMax).To(gomega.Equal(int32(1)))
				g.Expect(got.Status.TerminalState).To(gomega.BeEmpty())
			}, timeout, interval).Should(gomega.Succeed())
		},
		ginkgo.Entry("fails the JobSet when in-place restarts reached maxRestarts", testCase{
			maxRestarts:              1,
			podInPlaceRestartAttempt: 1,
			wantFailed:               true,
		}),
		ginkgo.Entry("restarts the JobSet when in-place restarts are below maxRestarts", testCase{
			maxRestarts:              2,
			podInPlaceRestartAttempt: 1,
			wantFailed:               false,
		}),
	)

	ginkgo.It("does not count a RestartJobAndIgnoreMaxRestarts Job recreation towards maxRestarts", func() {
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.RestartJob, true)
		js := inPlaceRestartJobSet(ns.Name, 0)
		js.Spec.FailurePolicy.Rules = []jobset.FailurePolicyRule{{
			Action:              jobset.RestartJobAndIgnoreMaxRestarts,
			OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
		}}

		ginkgo.By("creating the JobSet")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))

		ginkgo.By("failing the Job with a reason matching the RestartJobAndIgnoreMaxRestarts rule")
		var jobList batchv1.JobList
		gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).To(gomega.Succeed())
		gomega.Expect(jobList.Items).To(gomega.HaveLen(1))
		failJobWithReason(&jobList.Items[0], batchv1.JobReasonPodFailurePolicy)

		ginkgo.By("waiting for the single Job restart")
		gomega.Eventually(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.ReplicatedJobsStatus).To(gomega.HaveLen(1))
			g.Expect(got.Status.ReplicatedJobsStatus[0].JobRestarts).To(gomega.Equal([]int32{1}))
			g.Expect(got.Status.ReplicatedJobsStatus[0].JobRestartsCountTowardsMax).To(gomega.BeEmpty())
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("creating the recreated Pods at the next in-place restart attempt")
		createAnnotatedPods(js, 1)

		ginkgo.By("waiting for the JobSet to sync the current in-place restart attempt")
		gomega.Eventually(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.Equal(ptr.To[int32](1)))
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("checking the JobSet is not failed with maxRestarts 0")
		gomega.Consistently(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(apimeta.FindStatusCondition(got.Status.Conditions, string(jobset.JobSetFailed))).To(gomega.BeNil())
			g.Expect(got.Status.TerminalState).To(gomega.BeEmpty())
		}, 2*time.Second, interval).Should(gomega.Succeed())
	})

	ginkgo.It("lifts the barrier when one Pod succeeds early and a sibling restarts in place", func() {
		js := inPlaceRestartJobSet(ns.Name, 3)

		ginkgo.By("creating the JobSet and initial Pods at attempt 0")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		job0 := waitForChildJob(ns.Name, "test-js-rjob-0", nil)
		pod0 := createPodForJob(job0, "test-js-rjob-0-0", 0, 0)
		pod1 := createPodForJob(job0, "test-js-rjob-0-1", 1, 0)
		waitForCurrentAttempt(js, 0)

		ginkgo.By("marking Pod 0 succeeded and restarting Pod 1 in place to attempt 1")
		markPodSucceeded(pod0)
		patchPodAttempt(pod1, 1)
		waitForCurrentAttempt(js, 1)

		ginkgo.By("restarting Pod 1 in place again to attempt 2 while Pod 0 remains succeeded")
		patchPodAttempt(pod1, 2)
		waitForCurrentAttempt(js, 2)
	})

	ginkgo.It("ignores terminating and prior-restart Pods after a Job failure triggers a JobSet restart", func() {
		js := inPlaceRestartJobSet(ns.Name, 3)

		ginkgo.By("creating the JobSet and initial Pods at restart 0")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		job0 := waitForChildJob(ns.Name, "test-js-rjob-0", func(j *batchv1.Job) bool {
			return j.Labels[constants.RestartsKey] == "0"
		})
		pod0 := createPodForJob(job0, "test-js-rjob-0-r0-0", 0, 0, "jobset.sigs.k8s.io/test-cleanup")
		createPodForJob(job0, "test-js-rjob-0-r0-1", 1, 0)
		ginkgo.DeferCleanup(func() {
			var latest corev1.Pod
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(pod0), &latest)
			if apierrors.IsNotFound(err) {
				return
			}
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			if len(latest.Finalizers) > 0 {
				latest.Finalizers = nil
				gomega.Expect(client.IgnoreNotFound(k8sClient.Update(ctx, &latest))).To(gomega.Succeed())
			}
		})
		waitForCurrentAttempt(js, 0)

		ginkgo.By("deleting Pod 0 so it remains terminating while leaving Pod 1 non-terminating")
		gomega.Expect(k8sClient.Delete(ctx, pod0)).To(gomega.Succeed())

		ginkgo.By("failing the child Job and waiting for JobSet restart 1")
		failJob(job0)
		gomega.Eventually(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.Restarts).To(gomega.Equal(int32(1)))
		}, timeout, interval).Should(gomega.Succeed())
		removeForegroundDeletionFinalizer(job0)
		job1 := waitForChildJob(ns.Name, "test-js-rjob-0", func(j *batchv1.Job) bool {
			return j.UID != job0.UID && j.Labels[constants.RestartsKey] == "1"
		})

		ginkgo.By("creating replacement Pods at attempt 1 while old terminating and stale Pods still exist")
		createPodForJob(job1, "test-js-rjob-0-r1-0", 0, 1)
		createPodForJob(job1, "test-js-rjob-0-r1-1", 1, 1)
		waitForCurrentAttempt(js, 1)
	})

	ginkgo.It("ignores stale Pods from a prior Job restart when RestartJob recreates a failed Job", func() {
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.RestartJob, true)

		jobTemplate := testingutil.MakeJobTemplate("job", ns.Name).
			PodSpec(testingutil.TestPodSpec).
			CompletionMode(batchv1.IndexedCompletion).
			Parallelism(1).
			Completions(1).
			Obj()
		jobTemplate.Spec.BackoffLimit = ptr.To[int32](math.MaxInt32)
		jobTemplate.Spec.PodReplacementPolicy = ptr.To(batchv1.Failed)

		js := testingutil.MakeJobSet("test-js", ns.Name).
			SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
			EnableDNSHostnames(true).
			FailurePolicy(&jobset.FailurePolicy{
				MaxRestarts:     3,
				RestartStrategy: jobset.InPlaceRestart,
				Rules: []jobset.FailurePolicyRule{
					{
						Name:   "restart-job",
						Action: jobset.RestartJob,
					},
				},
			}).
			ReplicatedJob(testingutil.MakeReplicatedJob("rjob").
				Job(jobTemplate).
				Replicas(2).
				Obj()).
			Obj()

		ginkgo.By("creating a 2-replica JobSet and initial Pods at job restart attempt 0")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		isAttempt0 := func(j *batchv1.Job) bool {
			return j.Labels[constants.JobRestartAttemptKey] == "0"
		}
		job0 := waitForChildJob(ns.Name, "test-js-rjob-0", isAttempt0)
		job1 := waitForChildJob(ns.Name, "test-js-rjob-1", isAttempt0)
		pod0 := createPodForJob(job0, "test-js-rjob-0-r0", 0, 0)
		createPodForJob(job1, "test-js-rjob-1-r0", 0, 0)
		waitForCurrentAttempt(js, 0)

		ginkgo.By("marking replica 0 Pod succeeded and failing replica 1 Job")
		markPodSucceeded(pod0)
		failJob(job1)
		gomega.Eventually(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.ReplicatedJobsStatus).To(gomega.HaveLen(1))
			g.Expect(got.Status.ReplicatedJobsStatus[0].JobRestarts).To(gomega.Equal([]int32{0, 1}))
		}, timeout, interval).Should(gomega.Succeed())
		removeForegroundDeletionFinalizer(job1)
		job1Recreated := waitForChildJob(ns.Name, "test-js-rjob-1", func(j *batchv1.Job) bool {
			return j.UID != job1.UID && j.Labels[constants.JobRestartAttemptKey] == "1"
		})

		ginkgo.By("creating replacement Pod for replica 1 while the stale job-restart-attempt=0 Pod still exists")
		createPodForJob(job1Recreated, "test-js-rjob-1-r1", 0, 1)
		waitForCurrentAttempt(js, 1)
	})

	ginkgo.It("ignores lingering Pods from a deleted same-name JobSet and out-of-bounds completion indices", func() {
		js1 := inPlaceRestartJobSet(ns.Name, 3)

		ginkgo.By("creating the first JobSet, a lingering Pod, and then deleting the JobSet")
		gomega.Expect(k8sClient.Create(ctx, js1)).To(gomega.Succeed())
		job1 := waitForChildJob(ns.Name, "test-js-rjob-0", func(j *batchv1.Job) bool {
			return j.Labels[jobset.JobSetUIDKey] == string(js1.UID)
		})
		createPodForJob(job1, "test-js-rjob-0-stale-uid", 0, 0)

		gomega.Expect(k8sClient.Delete(ctx, js1)).To(gomega.Succeed())
		// envtest does not run Kubernetes garbage collection, so delete job1 with Background propagation to avoid leaving orphan finalizers while preserving the unowned lingering Pod.
		gomega.Expect(k8sClient.Delete(ctx, job1, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(gomega.Succeed())
		gomega.Eventually(func(g gomega.Gomega) {
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(js1), &jobset.JobSet{}))).To(gomega.BeTrue())
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(job1), &batchv1.Job{}))).To(gomega.BeTrue())
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("recreating a same-name JobSet with a new UID and adding an out-of-bounds PodSucceeded Pod plus 1 active Pod")
		js2 := inPlaceRestartJobSet(ns.Name, 3)
		gomega.Expect(k8sClient.Create(ctx, js2)).To(gomega.Succeed())
		job2 := waitForChildJob(ns.Name, "test-js-rjob-0", func(j *batchv1.Job) bool {
			return j.Labels[jobset.JobSetUIDKey] == string(js2.UID)
		})
		oobPod := createPodForJob(job2, "test-js-rjob-0-oob", 2, 0)
		markPodSucceeded(oobPod)
		createPodForJob(job2, "test-js-rjob-0-new-0", 0, 1)

		gomega.Eventually(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js2), &got)).To(gomega.Succeed())
			g.Expect(got.Status.PreviousInPlaceRestartAttempt).To(gomega.Equal(ptr.To[int32](0)))
			g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.BeNil())
		}, timeout, interval).Should(gomega.Succeed())
		gomega.Consistently(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js2), &got)).To(gomega.Succeed())
			g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.BeNil())
		}, time.Second, interval).Should(gomega.Succeed())

		ginkgo.By("creating the second active Pod at index 1 and verifying the barrier lifts to 1")
		createPodForJob(job2, "test-js-rjob-0-new-1", 1, 1)
		waitForCurrentAttempt(js2, 1)
	})

	ginkgo.It("deduplicates duplicate indices and uses Job CompletedIndexes after PodGC", func() {
		jobTemplate := testingutil.MakeJobTemplate("job", ns.Name).
			PodSpec(testingutil.TestPodSpec).
			CompletionMode(batchv1.IndexedCompletion).
			Parallelism(3).
			Completions(3).
			Obj()
		jobTemplate.Spec.BackoffLimit = ptr.To[int32](math.MaxInt32)
		jobTemplate.Spec.PodReplacementPolicy = ptr.To(batchv1.Failed)

		js := testingutil.MakeJobSet("test-js", ns.Name).
			SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
			EnableDNSHostnames(true).
			FailurePolicy(&jobset.FailurePolicy{
				MaxRestarts:     3,
				RestartStrategy: jobset.InPlaceRestart,
			}).
			ReplicatedJob(testingutil.MakeReplicatedJob("rjob").
				Job(jobTemplate).
				Replicas(1).
				Obj()).
			Obj()

		ginkgo.By("creating a 3-Pod Indexed JobSet and initial Pods at attempt 0")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		job0 := waitForChildJob(ns.Name, "test-js-rjob-0", nil)
		pod0 := createPodForJob(job0, "test-js-rjob-0-0", 0, 0)
		pod1 := createPodForJob(job0, "test-js-rjob-0-1", 1, 0)
		pod2 := createPodForJob(job0, "test-js-rjob-0-2", 2, 0)
		waitForCurrentAttempt(js, 0)

		ginkgo.By("adding duplicate PodSucceeded at index 0 while index 2 is missing and index 1 is at attempt 1")
		pod0Dup := createPodForJob(job0, "test-js-rjob-0-0-dup", 0, 0)
		markPodSucceeded(pod0)
		markPodSucceeded(pod0Dup)
		gomega.Expect(k8sClient.Delete(ctx, pod2)).To(gomega.Succeed())
		patchPodAttempt(pod1, 1)

		gomega.Eventually(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.PreviousInPlaceRestartAttempt).To(gomega.Equal(ptr.To[int32](0)))
			g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.Equal(ptr.To[int32](0)))
		}, timeout, interval).Should(gomega.Succeed())
		gomega.Consistently(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.Equal(ptr.To[int32](0)))
		}, time.Second, interval).Should(gomega.Succeed())

		ginkgo.By("simulating PodGC deletion of index 0 Pods, setting Job CompletedIndexes=\"0\", and adding a duplicate active Pod at index 0")
		gomega.Expect(k8sClient.Delete(ctx, pod0)).To(gomega.Succeed())
		gomega.Expect(k8sClient.Delete(ctx, pod0Dup)).To(gomega.Succeed())
		gomega.Eventually(func(g gomega.Gomega) {
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod0), &corev1.Pod{}))).To(gomega.BeTrue())
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod0Dup), &corev1.Pod{}))).To(gomega.BeTrue())
		}, timeout, interval).Should(gomega.Succeed())

		gomega.Eventually(func(g gomega.Gomega) {
			var got batchv1.Job
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(job0), &got)).To(gomega.Succeed())
			if got.Status.StartTime == nil {
				got.Status.StartTime = ptr.To(metav1.Now())
			}
			got.Status.Active = 2
			got.Status.Succeeded = 1
			got.Status.CompletedIndexes = "0"
			g.Expect(k8sClient.Status().Update(ctx, &got)).To(gomega.Succeed())
		}, timeout, interval).Should(gomega.Succeed())
		dupActive := createPodForJob(job0, "test-js-rjob-0-0-dup-active", 0, 1)

		gomega.Consistently(func(g gomega.Gomega) {
			var got jobset.JobSet
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
			g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.Equal(ptr.To[int32](0)))
		}, time.Second, interval).Should(gomega.Succeed())

		ginkgo.By("patching the duplicate index 0 Pod to attempt 0, creating the remaining active Pod at index 2, and verifying the barrier lifts to 1 via Job CompletedIndexes")
		patchPodAttempt(dupActive, 0)
		createPodForJob(job0, "test-js-rjob-0-2-new", 2, 1)
		waitForCurrentAttempt(js, 1)
	})
})

// inPlaceRestartJobSet returns a JobSet with a single Job of two Pods using the InPlaceRestart strategy.
// The Job template meets the webhook requirements for in-place restart, even though the webhook is not
// installed in this suite.
func inPlaceRestartJobSet(namespace string, maxRestarts int32) *jobset.JobSet {
	jobTemplate := testingutil.MakeJobTemplate("job", namespace).
		PodSpec(testingutil.TestPodSpec).
		CompletionMode(batchv1.IndexedCompletion).
		Parallelism(2).
		Completions(2).
		Obj()
	jobTemplate.Spec.BackoffLimit = ptr.To[int32](math.MaxInt32)
	jobTemplate.Spec.PodReplacementPolicy = ptr.To(batchv1.Failed)

	return testingutil.MakeJobSet("test-js", namespace).
		SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
		EnableDNSHostnames(true).
		FailurePolicy(&jobset.FailurePolicy{
			MaxRestarts:     maxRestarts,
			RestartStrategy: jobset.InPlaceRestart,
		}).
		ReplicatedJob(testingutil.MakeReplicatedJob("rjob").
			Job(jobTemplate).
			Replicas(1).
			Obj()).
		Obj()
}

// createAnnotatedPods creates every Pod of the JobSet with the in-place restart attempt annotation,
// emulating the in-place restart agent since envtest runs no kubelet or job controller.
func createAnnotatedPods(js *jobset.JobSet, inPlaceRestartAttempt int32) {
	for _, rjob := range js.Spec.ReplicatedJobs {
		numPods := int(rjob.Replicas * ptr.Deref(rjob.Template.Spec.Parallelism, 1))
		for i := range numPods {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("%s-%s-%d", js.Name, rjob.Name, i),
					Namespace: js.Namespace,
					Labels: map[string]string{
						jobset.JobSetNameKey:        js.Name,
						jobset.ReplicatedJobNameKey: rjob.Name,
					},
					Annotations: map[string]string{
						jobset.InPlaceRestartAttemptKey: strconv.Itoa(int(inPlaceRestartAttempt)),
					},
				},
				Spec: testingutil.TestPodSpec,
			}
			gomega.Expect(k8sClient.Create(ctx, pod)).To(gomega.Succeed())
		}
	}
}

func waitForChildJob(ns, name string, check func(*batchv1.Job) bool) *batchv1.Job {
	var got batchv1.Job
	gomega.Eventually(func(g gomega.Gomega) {
		g.Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &got)).To(gomega.Succeed())
		if check != nil {
			g.Expect(check(&got)).To(gomega.BeTrue())
		}
	}, timeout, interval).Should(gomega.Succeed())
	return &got
}

func createPodForJob(job *batchv1.Job, name string, completionIdx int, attempt int32, finalizers ...string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  job.Namespace,
			Labels:     maps.Clone(job.Spec.Template.Labels),
			Finalizers: finalizers,
			Annotations: map[string]string{
				batchv1.JobCompletionIndexAnnotation: strconv.Itoa(completionIdx),
				jobset.InPlaceRestartAttemptKey:      strconv.Itoa(int(attempt)),
			},
		},
		Spec: testingutil.TestPodSpec,
	}
	gomega.Expect(k8sClient.Create(ctx, pod)).To(gomega.Succeed())
	return pod
}

func waitForCurrentAttempt(js *jobset.JobSet, want int32) {
	gomega.Eventually(func(g gomega.Gomega) {
		var got jobset.JobSet
		g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &got)).To(gomega.Succeed())
		g.Expect(got.Status.CurrentInPlaceRestartAttempt).To(gomega.Equal(ptr.To(want)))
	}, timeout, interval).Should(gomega.Succeed())
}

func markPodSucceeded(pod *corev1.Pod) {
	gomega.Eventually(func(g gomega.Gomega) {
		var got corev1.Pod
		g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), &got)).To(gomega.Succeed())
		got.Status.Phase = corev1.PodSucceeded
		g.Expect(k8sClient.Status().Update(ctx, &got)).To(gomega.Succeed())
	}, timeout, interval).Should(gomega.Succeed())
}

func patchPodAttempt(pod *corev1.Pod, attempt int32) {
	gomega.Eventually(func(g gomega.Gomega) {
		var got corev1.Pod
		g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), &got)).To(gomega.Succeed())
		if got.Annotations == nil {
			got.Annotations = map[string]string{}
		}
		got.Annotations[jobset.InPlaceRestartAttemptKey] = strconv.Itoa(int(attempt))
		g.Expect(k8sClient.Update(ctx, &got)).To(gomega.Succeed())
	}, timeout, interval).Should(gomega.Succeed())
}

// failJob marks the Job as failed, emulating the kube-controller-manager job controller.
func failJob(job *batchv1.Job) {
	failJobWithReason(job, "")
}

// failJobWithReason marks the Job as failed with the given JobFailed condition reason.
func failJobWithReason(job *batchv1.Job, reason string) {
	gomega.Eventually(func() error {
		var got batchv1.Job
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: job.Name, Namespace: job.Namespace}, &got); err != nil {
			return err
		}
		got.Status = batchv1.JobStatus{
			// A finished Job requires a non-empty startTime.
			StartTime: ptr.To(metav1.Now()),
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason},
			},
		}
		return k8sClient.Status().Update(ctx, &got)
	}, timeout, interval).Should(gomega.Succeed())
}

func removeForegroundDeletionFinalizer(job *batchv1.Job) {
	gomega.Eventually(func(g gomega.Gomega) {
		var got batchv1.Job
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(job), &got)
		if apierrors.IsNotFound(err) {
			return
		}
		g.Expect(err).NotTo(gomega.HaveOccurred())
		if got.UID != job.UID {
			return
		}
		idx := slices.Index(got.Finalizers, metav1.FinalizerDeleteDependents)
		g.Expect(idx).NotTo(gomega.Equal(-1))
		got.Finalizers = slices.Delete(got.Finalizers, idx, idx+1)
		g.Expect(k8sClient.Update(ctx, &got)).To(gomega.Succeed())
	}, timeout, interval).Should(gomega.Succeed())
}
