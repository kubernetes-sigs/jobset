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
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/utils/clock"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	schedulingv1beta1 "k8s.io/api/scheduling/v1beta1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
	"sigs.k8s.io/jobset/pkg/features"
	"sigs.k8s.io/jobset/pkg/metrics"
	"sigs.k8s.io/jobset/pkg/util/collections"
	"sigs.k8s.io/jobset/pkg/util/placement"
)

var apiGVStr = jobset.GroupVersion.String()

// JobSetReconciler reconciles a JobSet object
type JobSetReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Record events.EventRecorder
	clock  clock.Clock

	// compositePodGroupAPIMissing is set at setup when JobSetGangOfGangs is
	// enabled but the cluster does not serve the scheduling.k8s.io/v1beta1
	// CompositePodGroup API. Gang-of-gangs reconciles then fail with
	// errCompositePodGroupAPINotServed instead of creating a Workload whose
	// CompositePodGroup tree can never be materialized.
	compositePodGroupAPIMissing bool
}

type childJobs struct {
	// Only jobs with jobset.sigs.k8s.io/restart-attempt == jobset.status.restarts are included
	// in active, successful, and failed jobs. These jobs are part of the current JobSet run.
	active     []*batchv1.Job
	successful []*batchv1.Job
	failed     []*batchv1.Job

	// Jobs from a previous restart (marked for deletion) are mutually exclusive
	// with the set of jobs in active, successful, and failed.
	previous []*batchv1.Job
}

// statusUpdateOpts tracks if a JobSet status update should be performed at the end of the reconciliation
// attempt, as well as events that should be conditionally emitted if the status update succeeds.
type statusUpdateOpts struct {
	shouldUpdate bool
	events       []*eventParams
}

// eventParams contains parameters used for emitting a Kubernetes event.
type eventParams struct {
	// object is the object that caused the event or is for some other reason associated with the event.
	object runtime.Object
	// eventType is a machine interpretable CamelCase string like "PanicTypeFooBar" describing the type of event.
	eventType string
	// eventReason is a machine interpretable CamelCase string like "FailureReasonFooBar" describing the reason for the event.
	eventReason string
	// eventMessage is a human interpretable sentence with details about the event.
	eventMessage string
}

func NewJobSetReconciler(client client.Client, scheme *runtime.Scheme, record events.EventRecorder) *JobSetReconciler {
	return &JobSetReconciler{Client: client, Scheme: scheme, Record: record, clock: clock.RealClock{}}
}

//+kubebuilder:rbac:groups="",resources=events,verbs=create;watch;update;patch
//+kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;watch;update;patch
//+kubebuilder:rbac:groups=jobset.x-k8s.io,resources=jobsets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=jobset.x-k8s.io,resources=jobsets/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=jobset.x-k8s.io,resources=jobsets/finalizers,verbs=update
//+kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=batch,resources=jobs/status,verbs=get;patch;update
//+kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=scheduling.k8s.io,resources=workloads,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=scheduling.k8s.io,resources=podgroups,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=scheduling.k8s.io,resources=compositepodgroups,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;list;watch;create

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *JobSetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// Get JobSet from apiserver.
	var js jobset.JobSet
	if err := r.Get(ctx, req.NamespacedName, &js); err != nil {
		// we'll ignore not-found errors, since there is nothing we can do here.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Don't reconcile JobSets marked for deletion.
	if jobSetMarkedForDeletion(&js) {
		return ctrl.Result{}, nil
	}

	// Track JobSet status updates that should be performed at the end of the reconciliation attempt.
	updateStatusOpts := statusUpdateOpts{}

	// Reconcile the JobSet.
	result, err := r.reconcile(ctx, &js, &updateStatusOpts)
	if err != nil {
		return result, err
	}

	// At the end of this Reconcile attempt, do one API call to persist all the JobSet status changes.
	return ctrl.Result{RequeueAfter: result.RequeueAfter}, r.updateJobSetStatus(ctx, &js, &updateStatusOpts)
}

// reconcile is the internal method containing the core JobSet reconciliation logic.
func (r *JobSetReconciler) reconcile(ctx context.Context, js *jobset.JobSet, updateStatusOpts *statusUpdateOpts) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx).WithValues("jobset", klog.KObj(js), "jobSetUID", js.UID)
	ctx = ctrl.LoggerInto(ctx, log)

	// Check the controller configured for the JobSet.
	// See https://github.com/kubernetes-sigs/kueue/tree/559faa1aece36d3e3e09001673278396ec28b0cb/keps/693-multikueue
	// for why a JobSet would not be controlled by the default JobSet controller.
	if manager := managedByExternalController(js); manager != nil {
		log.V(5).Info("Skipping JobSet managed by a different controller", "managed-by", manager)
		// The built-in controller does not manage child Jobs or status for externally
		// managed JobSets. It still honors the TTL policy so that, once the external
		// controller has written a terminal condition and the configured TTL expires,
		// the JobSet CR is cleaned up. A JobSet without a TTL keeps the current
		// behavior of being retained indefinitely.
		if jobSetFinished(js) {
			requeueAfter, err := executeTTLAfterFinishedPolicy(ctx, r.Client, r.clock, js)
			if err != nil {
				log.Error(err, "executing ttl after finished policy for externally managed jobset")
				return ctrl.Result{}, err
			}
			if requeueAfter > 0 {
				return ctrl.Result{RequeueAfter: requeueAfter}, nil
			}
		}
		return ctrl.Result{}, nil
	}

	log.V(2).Info("Reconciling JobSet")

	// Get Jobs owned by JobSet.
	ownedJobs, err := r.getChildJobs(ctx, js)
	if err != nil {
		log.Error(err, "getting jobs owned by jobset")
		return ctrl.Result{}, err
	}

	// Calculate JobsReady and update statuses for each ReplicatedJob.
	rjobStatuses := r.calculateReplicatedJobStatuses(ctx, js, ownedJobs)
	updateReplicatedJobsStatuses(js, rjobStatuses, updateStatusOpts)

	// If JobSet is already completed or failed, clean up active child jobs,
	// remove any scheduling objects, and requeue if TTLSecondsAfterFinished is set.
	if jobSetFinished(js) {
		if err := r.deleteJobs(ctx, ownedJobs.active); err != nil {
			log.Error(err, "deleting jobs")
			return ctrl.Result{}, err
		}
		if features.Enabled(features.JobSetWorkloadAwareSchedulingAPI) && js.Spec.Scheduling != nil {
			if err := r.deleteSchedulingObjects(ctx, js); err != nil {
				log.Error(err, "deleting scheduling objects for finished JobSet")
				return ctrl.Result{}, err
			}
		}
		requeueAfter, err := executeTTLAfterFinishedPolicy(ctx, r.Client, r.clock, js)
		if err != nil {
			log.Error(err, "executing ttl after finished policy")
			return ctrl.Result{}, err
		}
		if requeueAfter > 0 {
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		return ctrl.Result{}, nil
	}

	// Delete all jobs from a previous restart that are marked for deletion.
	if err := r.deleteJobs(ctx, ownedJobs.previous); err != nil {
		log.Error(err, "deleting jobs")
		return ctrl.Result{}, err
	}

	if !jobSetSuspended(js) && allJobsReady(js, rjobStatuses) {
		setRestartingConditionFalse(js, constants.RestartingJobSetReasonJobsReady, constants.RestartingJobSetReasonJobsReadyMessage, updateStatusOpts)
	}

	// Maintain .status.startTime (the JobSet active-start time and the anchor for
	// spec.activeDeadlineSeconds). Self-gated: while the feature gate is off it clears
	// any existing startTime, so a JobSet carries no active-deadline status side
	// effects when disabled and a stale timestamp can't be enforced on re-enable.
	r.syncActiveDeadlineStartTime(js, updateStatusOpts)

	// deadlineRequeueAfter wakes the controller exactly at the active deadline.
	// It stays 0 (no extra requeue) unless the feature is enabled and armed.
	var deadlineRequeueAfter time.Duration

	// Decide policy ordering from a pure, side-effect-free check so nothing reorders
	// until the deadline has actually expired. Only an armed, expired deadline flips
	// to the success -> deadline ordering; every other case (gate off, no deadline,
	// or a live deadline) keeps the original failure -> success ordering, so merely
	// setting a not-yet-expired deadline never changes the terminal outcome.
	deadlineArmed, deadlineRemaining := r.activeDeadlineRemaining(js)
	if deadlineArmed && deadlineRemaining <= 0 {
		// Success still beats an expired deadline, so a completed JobSet wins.
		if len(ownedJobs.successful) > 0 {
			if completed := executeSuccessPolicy(js, ownedJobs, updateStatusOpts); completed {
				return ctrl.Result{}, nil
			}
		}
		// Otherwise fail with DeadlineExceeded (deleting active Jobs first) instead of
		// running the failure policy, which could restart and reset the deadline.
		if err := r.failJobSetOnActiveDeadline(ctx, js, ownedJobs, updateStatusOpts); err != nil {
			log.Error(err, "failing JobSet on active deadline")
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	// Armed but not expired: requeue to wake exactly at expiry.
	deadlineRequeueAfter = deadlineRemaining

	// Original failure -> success ordering, unchanged for JobSets that do not use the
	// feature and for deadline JobSets that have not yet expired.
	if len(ownedJobs.failed) > 0 {
		restartsBefore := js.Status.Restarts
		if err := executeFailurePolicy(ctx, js, ownedJobs, updateStatusOpts); err != nil {
			log.Error(err, "executing failure policy")
			return ctrl.Result{}, err
		}
		// A global restart (Status.Restarts bumped) begins a fresh run, so reset the
		// active-deadline timer. Self-gated: a no-op while the feature gate is off.
		r.resetStartTimeOnGlobalRestart(js, restartsBefore, updateStatusOpts)
		return ctrl.Result{}, nil
	}
	if len(ownedJobs.successful) > 0 {
		if completed := executeSuccessPolicy(js, ownedJobs, updateStatusOpts); completed {
			return ctrl.Result{}, nil
		}
	}

	// If pod DNS hostnames are enabled, create a headless service for the JobSet
	if err := r.createHeadlessSvcIfNecessary(ctx, js); err != nil {
		log.Error(err, "creating headless service")
		return ctrl.Result{}, err
	}

	// Reconcile VolumeClaimPolicies if it is set.
	if len(js.Spec.VolumeClaimPolicies) > 0 {
		if err := r.reconcileVolumeClaimPolicies(ctx, js); err != nil {
			log.Error(err, "reconciling persistent volume claim policies")
			return ctrl.Result{}, err
		}
	}

	// Reconcile Workload-Aware Scheduling objects if scheduling is configured.
	// When the JobSet is suspended, delete any existing scheduling objects so that
	// the scheduler releases all resource claims. They are recreated on resume.
	if features.Enabled(features.JobSetWorkloadAwareSchedulingAPI) && js.Spec.Scheduling != nil {
		if jobSetSuspended(js) {
			if err := r.deleteSchedulingObjects(ctx, js); err != nil {
				log.Error(err, "deleting scheduling objects for suspended JobSet")
				r.Record.Eventf(js, nil, corev1.EventTypeWarning, constants.SchedulingObjectsReconcileFailedReason, "Reconciling", err.Error())
				return ctrl.Result{}, err
			}
		} else {
			if err := r.reconcileSchedulingObjects(ctx, js); err != nil {
				log.Error(err, "reconciling scheduling objects")
				// Surface the failure on the JobSet so it is visible in
				// `kubectl describe jobset`; otherwise the blocked Job creation is
				// only logged in the controller.
				r.Record.Eventf(js, nil, corev1.EventTypeWarning, constants.SchedulingObjectsReconcileFailedReason, "Reconciling", err.Error())
				return ctrl.Result{}, err
			}
			// On spec drift, reconcileSchedulingObjects deletes the stale scheduling
			// objects and relies on the owned-object watch to requeue a reconcile that
			// recreates them. Don't create child Jobs until the Workload exists again,
			// or the Jobs would reference PodGroups that no longer exist.
			ready, err := r.schedulingObjectsReady(ctx, js)
			if err != nil {
				log.Error(err, "checking scheduling objects readiness")
				r.Record.Eventf(js, nil, corev1.EventTypeWarning, constants.SchedulingObjectsReconcileFailedReason, "Reconciling", err.Error())
				return ctrl.Result{}, err
			}
			if !ready {
				return ctrl.Result{}, nil
			}
		}
	}

	// Scheduling is mutable while a JobSet is suspended, but Job pod templates
	// are immutable. If the resumed Jobs still reference the previous scheduling
	// configuration, delete them now so the next reconciliation recreates them
	// with the new Workload/PodGroup mapping.
	if features.Enabled(features.JobSetWorkloadAwareSchedulingAPI) && js.Spec.Scheduling != nil &&
		!jobSetSuspended(js) && schedulingJobsNeedRecreation(js, ownedJobs.active) {
		if err := r.deleteJobs(ctx, ownedJobs.active); err != nil {
			log.Error(err, "deleting jobs with stale scheduling configuration")
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// Opportunistically patch existing active jobs for pod-level scaling
	if features.Enabled(features.ElasticJobSet) {
		if err := r.syncJobScaling(ctx, js, ownedJobs.active); err != nil {
			log.Error(err, "syncing job scaling")
			return ctrl.Result{}, err
		}
	}

	if err := r.syncExecutionAttempts(ctx, js, ownedJobs, updateStatusOpts); err != nil {
		if !apierrors.IsConflict(err) {
			log.Error(err, "syncing execution attempts")
		}
		return ctrl.Result{}, err
	}

	// If job has not failed or succeeded, reconcile the state of the replicatedJobs.
	if err := r.reconcileReplicatedJobs(ctx, js, ownedJobs, rjobStatuses, updateStatusOpts); err != nil {
		log.Error(err, "creating jobs")
		return ctrl.Result{}, err
	}

	// Handle suspending a jobset or resuming a suspended jobset.
	jobsetSuspended := jobSetSuspended(js)
	if jobsetSuspended {
		if err := r.suspendJobs(ctx, js, ownedJobs.active, updateStatusOpts); err != nil {
			log.Error(err, "suspending jobset")
			return ctrl.Result{}, err
		}
	} else {
		if err := r.resumeJobsIfNecessary(ctx, js, ownedJobs.active, rjobStatuses, updateStatusOpts); err != nil {
			log.Error(err, "resuming jobset")
			return ctrl.Result{}, err
		}
	}

	// The in-place restart strategy assumes that Jobs never fail because the backoffLimit is set to the max
	// (this is enforced by the webhook). If a job does fail, it is not optimal but it is also not a problem
	// because in-place restart can handle Pods being recreated. The JobSet controller will recreate the failed
	// Jobs as if the restart strategy is set to "Recreate". The barrier is lifted only when all agents are
	// ready and in the new "in-place restart attempt".
	if isInPlaceRestartStrategy(js) {
		if features.Enabled(features.InPlaceRestart) {
			if err := r.reconcileInPlaceRestart(ctx, js, ownedJobs, updateStatusOpts); err != nil {
				log.Error(err, "reconciling in-place restart")
				return ctrl.Result{}, err
			}
		} else {
			log.Info("in-place restart strategy cannot be used when the feature gate is disabled", "featureGate", features.InPlaceRestart)
		}
	}

	// Requeue at the active deadline so a wedged JobSet (which produces no child
	// events) is still failed at expiry. deadlineRequeueAfter is 0 when the deadline
	// is unset, disabled, or the JobSet is suspended, which leaves behavior unchanged.
	return ctrl.Result{RequeueAfter: deadlineRequeueAfter}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *JobSetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&jobset.JobSet{}).
		Owns(&batchv1.Job{}).
		Owns(&corev1.Service{})

	// Watch scheduling resources if WAS feature is enabled.
	if features.Enabled(features.JobSetWorkloadAwareSchedulingAPI) {
		controllerBuilder = controllerBuilder.
			Owns(&schedulingv1beta1.Workload{}).
			Owns(&schedulingv1beta1.PodGroup{})
		if features.Enabled(features.JobSetGangOfGangs) {
			// Only watch CompositePodGroup when the cluster actually serves the
			// scheduling.k8s.io/v1beta1 CompositePodGroup API (Kubernetes 1.38+
			// with the upstream CompositePodGroup feature gate enabled). Adding the watch when the API is absent
			// fails the informer cache sync and takes the whole manager down (and with
			// it the webhook). Skipping it keeps the manager healthy and lets
			// gang-of-gangs reconciles surface a clear per-JobSet error instead.
			served, err := compositePodGroupAPIServed(mgr.GetScheme(), mgr.GetRESTMapper())
			if err != nil {
				return err
			}
			if served {
				controllerBuilder = controllerBuilder.Owns(&schedulingv1beta1.CompositePodGroup{})
			} else {
				r.compositePodGroupAPIMissing = true
				mgr.GetLogger().Info("JobSetGangOfGangs is enabled but the CompositePodGroup API (scheduling.k8s.io/v1beta1) is not served; skipping the CompositePodGroup watch. Gang-of-gangs scheduling will fail at reconcile until the API is available.")
			}
		}
	}

	// Watch Pods if in-place restart feature is enabled.
	// This triggers the JobSet controller to reconcile when an associated Pod is created / modified / deleted.
	if features.Enabled(features.InPlaceRestart) {
		controllerBuilder = controllerBuilder.Watches(
			&corev1.Pod{},
			handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []ctrl.Request {
				pod := o.(*corev1.Pod)
				jobSetName, ok := pod.Labels[jobset.JobSetNameKey]
				if !ok {
					return nil
				}
				return []ctrl.Request{
					{NamespacedName: types.NamespacedName{
						Name:      jobSetName,
						Namespace: pod.Namespace,
					}},
				}
			}),
		)
	}

	return controllerBuilder.Complete(r)
}

// compositePodGroupAPIServed reports whether the cluster serves the
// scheduling.k8s.io/v1beta1 CompositePodGroup API. A no-match from the
// RESTMapper means the API is not served and is not an error; any other mapper
// failure is returned to the caller.
func compositePodGroupAPIServed(scheme *runtime.Scheme, mapper apimeta.RESTMapper) (bool, error) {
	gvks, _, err := scheme.ObjectKinds(&schedulingv1beta1.CompositePodGroup{})
	if err != nil {
		return false, err
	}
	gvk := gvks[0]
	if _, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
		if apimeta.IsNoMatchError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func SetupJobSetIndexes(ctx context.Context, indexer client.FieldIndexer) error {
	err := indexer.IndexField(ctx, &batchv1.Job{}, constants.JobsIndexByJobSetKey, func(obj client.Object) []string {
		o := obj.(*batchv1.Job)
		owner := metav1.GetControllerOf(o)
		if owner == nil {
			return nil
		}
		// ...make sure it's a JobSet...
		if owner.APIVersion != apiGVStr || owner.Kind != "JobSet" {
			return nil
		}
		return []string{string(owner.UID)}
	})
	if err != nil {
		return err
	}

	// Index Pods by namespaced JobSet name if in-place restart feature is enabled.
	// This is used to efficiently find all Pods associated with a JobSet.
	if features.Enabled(features.InPlaceRestart) {
		err = indexer.IndexField(ctx, &corev1.Pod{}, constants.PodsIndexByJobSetKey, func(obj client.Object) []string {
			pod := obj.(*corev1.Pod)
			jobSetName, ok := pod.Labels[jobset.JobSetNameKey]
			if !ok {
				return nil
			}
			namespacedJobSetName := fmt.Sprintf("%s/%s", pod.Namespace, jobSetName)
			return []string{namespacedJobSetName}
		})
	}
	return err
}

// updateJobSetStatus will update the JobSet status if updateStatusOpts requires it,
// and conditionally emit events in updateStatusOpts if the status update call succeeds.
func (r *JobSetReconciler) updateJobSetStatus(ctx context.Context, js *jobset.JobSet, updateStatusOpts *statusUpdateOpts) error {
	log := ctrl.LoggerFrom(ctx)

	if updateStatusOpts.shouldUpdate {
		// Make single API call to persist the JobSet status update.
		if err := r.Status().Update(ctx, js); err != nil {
			if !apierrors.IsConflict(err) {
				log.Error(err, "updating jobset status")
			}
			return err
		}
		// If the status update was successful, emit any enqueued events.
		for _, event := range updateStatusOpts.events {
			r.Record.Eventf(event.object, nil, event.eventType, event.eventReason, "Reconciling", event.eventMessage)
		}
	}
	return nil
}

// getChildJobs gets jobs owned by the JobSet then categorizes them by status (active, successful, failed).
// Another list (`delete`) is also added which tracks jobs marked for deletion.
func (r *JobSetReconciler) getChildJobs(ctx context.Context, js *jobset.JobSet) (*childJobs, error) {
	log := ctrl.LoggerFrom(ctx)

	// Get all active jobs owned by JobSet.
	var childJobList batchv1.JobList
	if err := r.List(ctx, &childJobList, client.InNamespace(js.Namespace), client.MatchingFields{constants.JobsIndexByJobSetKey: string(js.UID)}); err != nil {
		return nil, err
	}

	// Categorize each job into a bucket: active, successful, failed or previous.
	ownedJobs := childJobs{}
	for i, job := range childJobList.Items {
		// Jobs with jobset.sigs.k8s.io/restart-attempt < restarts are marked for deletion.

		jobRestarts, err := strconv.Atoi(job.Labels[constants.RestartsKey])
		if err != nil {
			log.Error(err, fmt.Sprintf("invalid value for label %s, must be integer", constants.RestartsKey))
			ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
			return nil, err
		}
		if int32(jobRestarts) < js.Status.Restarts {
			log.V(2).Info("child Job marked for recreation as value of restarts label is less than target", "name", job.Name, constants.RestartsKey, jobRestarts, "target", js.Status.Restarts)
			ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
			continue
		}

		if features.Enabled(features.RestartJob) {
			// A job is marked for deletion if its individual restart attempt is less than the target individual restart attempt.
			replicatedJobName, ok := job.Labels[jobset.ReplicatedJobNameKey]
			if !ok {
				err := fmt.Errorf("missing label %s", jobset.ReplicatedJobNameKey)
				log.Error(err, "")
				ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
				return nil, err
			}
			jobIndexStr, ok := job.Labels[jobset.JobIndexKey]
			if !ok {
				err := fmt.Errorf("missing label %s", jobset.JobIndexKey)
				log.Error(err, "")
				ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
				return nil, err
			}
			jobIndex, err := strconv.Atoi(jobIndexStr)
			if err != nil {
				log.Error(err, fmt.Sprintf("invalid value for label %s, must be integer", jobset.JobIndexKey))
				ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
				return nil, err
			}
			individualRestartsStr, ok := job.Labels[constants.JobRestartAttemptKey]
			// If the label is missing, just log instead of deleting the Job for backward compatibility
			// If this Job is ever recreated, it will have the label
			if !ok {
				log.Error(fmt.Errorf("missing label %s", constants.JobRestartAttemptKey), "")
			} else {
				individualRestarts, err := strconv.Atoi(individualRestartsStr)
				if err != nil {
					log.Error(err, fmt.Sprintf("invalid value for label %s, must be integer", constants.JobRestartAttemptKey))
					ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
					return nil, err
				}
				allTargetIndividualRestarts := getJobRestarts(js, replicatedJobName)
				if jobIndex >= len(allTargetIndividualRestarts) {
					err := fmt.Errorf("job index %d is out of bounds for replicated job %s", jobIndex, replicatedJobName)
					log.Error(err, "")
					ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
					return nil, err
				}
				targetIndividualRestarts := allTargetIndividualRestarts[jobIndex]
				if int32(individualRestarts) < targetIndividualRestarts {
					log.V(2).Info("child Job marked for recreation as value of job restart attempt is less than target", "name", job.Name, constants.JobRestartAttemptKey, individualRestarts, "targetJobRestartAttempt", targetIndividualRestarts)
					ownedJobs.previous = append(ownedJobs.previous, &childJobList.Items[i])
					continue
				}
			}
		}

		// Jobs with job.labels['jobset.sigs.k8s.io/restart-attempt'] == jobset.status.restarts and
		// job.labels['jobset.sigs.k8s.io/job-restart-attempt'] == jobset.status.replicatedJobsStatus[replicatedJobName].jobRestarts[jobIndex]
		// are part of the current JobSet run, and marked either active, successful, or failed.
		_, finishedType := JobFinished(&job)
		switch finishedType {
		case "": // active
			ownedJobs.active = append(ownedJobs.active, &childJobList.Items[i])
		case batchv1.JobFailed:
			ownedJobs.failed = append(ownedJobs.failed, &childJobList.Items[i])
		case batchv1.JobComplete:
			ownedJobs.successful = append(ownedJobs.successful, &childJobList.Items[i])
		}
	}
	return &ownedJobs, nil
}

// updateReplicatedJobsStatuses updates the replicatedJob statuses if they have changed.
func updateReplicatedJobsStatuses(js *jobset.JobSet, statuses []jobset.ReplicatedJobStatus, updateStatusOpts *statusUpdateOpts) {
	// If replicated job statuses haven't changed, there's nothing to do here.
	if replicatedJobStatusesEqual(js.Status.ReplicatedJobsStatus, statuses) {
		return
	}
	// Add a new status update to perform at the end of the reconciliation attempt.
	js.Status.ReplicatedJobsStatus = statuses
	updateStatusOpts.shouldUpdate = true
}

// calculateReplicatedJobStatuses uses the JobSet's child jobs to update the statuses
// of each of its replicatedJobs.
func (r *JobSetReconciler) calculateReplicatedJobStatuses(ctx context.Context, js *jobset.JobSet, jobs *childJobs) []jobset.ReplicatedJobStatus {
	log := ctrl.LoggerFrom(ctx)

	// Prepare replicatedJobsReady for optimal iteration
	replicatedJobsReady := map[string]map[string]int32{}
	for _, replicatedJob := range js.Spec.ReplicatedJobs {
		replicatedJobsReady[replicatedJob.Name] = map[string]int32{
			"ready":     0,
			"succeeded": 0,
			"failed":    0,
			"active":    0,
			"suspended": 0,
		}
	}

	// Calculate jobsReady for each Replicated Job
	for _, job := range jobs.active {
		if job.Labels == nil || job.Labels[jobset.ReplicatedJobNameKey] == "" {
			log.Error(nil, fmt.Sprintf("job %s missing ReplicatedJobName label, can't update status", job.Name))
			continue
		}
		replicatedJobName := job.Labels[jobset.ReplicatedJobNameKey]
		if replicatedJobsReady[replicatedJobName] == nil {
			log.Error(nil, fmt.Sprintf("job %s has ReplicatedJobName %s that is not part of JobSet", job.Name, replicatedJobName))
			continue
		}
		ready := ptr.Deref(job.Status.Ready, 0)
		// parallelism is always set as it is otherwise defaulted by k8s to 1
		podsCount := *(job.Spec.Parallelism)
		if job.Spec.Completions != nil && *job.Spec.Completions < podsCount {
			podsCount = *job.Spec.Completions
		}
		if job.Status.Succeeded+ready >= podsCount {
			replicatedJobsReady[replicatedJobName]["ready"]++
		}
		if job.Status.Active > 0 {
			replicatedJobsReady[replicatedJobName]["active"]++
		}
		if jobSuspended(job) {
			replicatedJobsReady[replicatedJobName]["suspended"]++
		}
	}

	// Calculate succeededJobs
	for _, job := range jobs.successful {
		if job.Labels == nil || job.Labels[jobset.ReplicatedJobNameKey] == "" {
			log.Error(nil, fmt.Sprintf("job %s missing ReplicatedJobName label, can't update status", job.Name))
			continue
		}
		replicatedJobName := job.Labels[jobset.ReplicatedJobNameKey]
		if replicatedJobsReady[replicatedJobName] == nil {
			log.Error(nil, fmt.Sprintf("job %s has ReplicatedJobName %s that is not part of JobSet", job.Name, replicatedJobName))
			continue
		}
		replicatedJobsReady[replicatedJobName]["succeeded"]++
	}

	// Calculate failedJobs
	for _, job := range jobs.failed {
		if job.Labels == nil || job.Labels[jobset.ReplicatedJobNameKey] == "" {
			log.Error(nil, fmt.Sprintf("job %s missing ReplicatedJobName label, can't update status", job.Name))
			continue
		}
		replicatedJobName := job.Labels[jobset.ReplicatedJobNameKey]
		if replicatedJobsReady[replicatedJobName] == nil {
			log.Error(nil, fmt.Sprintf("job %s has ReplicatedJobName %s that is not part of JobSet", job.Name, replicatedJobName))
			continue
		}
		replicatedJobsReady[replicatedJobName]["failed"]++
	}

	// Calculate ReplicatedJobsStatus
	var rjStatus []jobset.ReplicatedJobStatus
	for name, status := range replicatedJobsReady {
		rjs := jobset.ReplicatedJobStatus{
			Name:      name,
			Ready:     status["ready"],
			Succeeded: status["succeeded"],
			Failed:    status["failed"],
			Active:    status["active"],
			Suspended: status["suspended"],
		}

		if features.Enabled(features.RestartJob) {
			// Preserve existing JobRestarts and JobRestartsCountTowardsMax
			// They are possibly changed in the failure policy code later
			var jobRestarts, jobRestartsCountTowardsMax []int32
			for _, existing := range js.Status.ReplicatedJobsStatus {
				if existing.Name == name {
					jobRestarts = existing.JobRestarts
					jobRestartsCountTowardsMax = existing.JobRestartsCountTowardsMax
					break
				}
			}
			rjs.JobRestarts = jobRestarts
			rjs.JobRestartsCountTowardsMax = jobRestartsCountTowardsMax
		}

		rjStatus = append(rjStatus, rjs)
	}

	return rjStatus
}

func (r *JobSetReconciler) suspendJobs(ctx context.Context, js *jobset.JobSet, activeJobs []*batchv1.Job, updateStatusOpts *statusUpdateOpts) error {
	for _, job := range activeJobs {
		if !jobSuspended(job) {
			job.Spec.Suspend = ptr.To(true)
			if err := r.Update(ctx, job); err != nil {
				return err
			}
		}
	}
	setJobSetSuspendedCondition(js, updateStatusOpts)
	return nil
}

// syncExecutionAttempts handles initial setup and resume increments for ExecutionAttempts.
func (r *JobSetReconciler) syncExecutionAttempts(ctx context.Context, js *jobset.JobSet, ownedJobs *childJobs, updateStatusOpts *statusUpdateOpts) error {
	if !features.Enabled(features.ExecutionAttemptsTracking) {
		return nil
	}

	// jobSetSuspended(js) checks the current desired state (from Spec.Suspend),
	// while previouslySuspended checks if the JobSet was previously observed as suspended in status conditions.
	// This distinction detects the Suspended -> Active (resume) transition.
	previouslySuspended := apimeta.IsStatusConditionTrue(js.Status.Conditions, string(jobset.JobSetSuspended))
	isSuspended := jobSetSuspended(js)

	// If the JobSet is currently suspended, do not initialize ExecutionAttempts yet
	// (allows distinguishing between JobSets created suspended vs suspended after running).
	if isSuspended {
		return nil
	}

	// Not a resume transition (normal running reconcile or newly created unsuspended JobSet).
	if !previouslySuspended {
		if js.Status.ExecutionAttempts == nil {
			js.Status.ExecutionAttempts = ptr.To(js.Status.Restarts)
			updateStatusOpts.shouldUpdate = true
		}
		return nil
	}

	// The JobSet is transitioning from suspended to active (resuming).
	var updated bool
	// First resume after upgrade or first resume of a JobSet created suspended.
	if js.Status.ExecutionAttempts == nil {
		attempts := js.Status.Restarts
		if attempts > 0 {
			attempts++
		}
		js.Status.ExecutionAttempts = ptr.To(attempts)
		updated = true
	} else {
		// Determine whether ExecutionAttempts has already been incremented for this resume transition.
		// If any child job is already unsuspended, or if Status.ExecutionAttempts is already greater
		// than the attempt recorded on suspended child jobs, it was already incremented (e.g. on a reconcile retry).
		shouldIncrement := true
		if len(ownedJobs.active) > 0 {
			for _, job := range ownedJobs.active {
				if !jobSuspended(job) {
					shouldIncrement = false
					break
				}
				val, hasAnnotation := job.Annotations[constants.ExecutionAttemptsKey]
				if !hasAnnotation {
					// Child job was created suspended and has never executed with ExecutionAttempts.
					// Since Status.ExecutionAttempts is already non-nil, it was already initialized
					// for this resume transition in a prior reconcile attempt.
					shouldIncrement = false
					break
				} else if attempt, err := strconv.Atoi(val); err == nil {
					if *js.Status.ExecutionAttempts > int32(attempt) {
						// Status was already incremented and persisted in a prior reconcile attempt.
						shouldIncrement = false
						break
					}
				}
			}
		} else if len(ownedJobs.successful) > 0 || len(ownedJobs.failed) > 0 {
			// No active jobs exist (e.g. InOrder startup suspended between stages).
			// Inspect completed jobs to check if Status.ExecutionAttempts was already incremented in a prior reconcile attempt.
			for _, job := range slices.Concat(ownedJobs.successful, ownedJobs.failed) {
				val, hasAnnotation := job.Annotations[constants.ExecutionAttemptsKey]
				if hasAnnotation {
					if attempt, err := strconv.Atoi(val); err == nil {
						if *js.Status.ExecutionAttempts > int32(attempt) {
							shouldIncrement = false
							break
						}
					}
				}
			}
		} else {
			// No active, successful, or failed jobs exist (e.g. retry of initially suspended JobSet before jobs were created).
			shouldIncrement = false
		}

		if shouldIncrement {
			js.Status.ExecutionAttempts = ptr.To(*js.Status.ExecutionAttempts + 1)
			updated = true
		}
	}

	if updated {
		return r.Status().Update(ctx, js)
	}
	return nil
}

// resumeJobsIfNecessary iterates through each replicatedJob, resuming any suspended jobs if the JobSet
// is not suspended.
func (r *JobSetReconciler) resumeJobsIfNecessary(ctx context.Context, js *jobset.JobSet, activeJobs []*batchv1.Job, replicatedJobStatuses []jobset.ReplicatedJobStatus, updateStatusOpts *statusUpdateOpts) error {
	// Store pod template for each replicatedJob.
	replicatedJobTemplateMap := map[string]corev1.PodTemplateSpec{}
	for _, replicatedJob := range js.Spec.ReplicatedJobs {
		replicatedJobTemplateMap[replicatedJob.Name] = replicatedJob.Template.Spec.Template
	}

	// Map each replicatedJob to a list of its active jobs.
	replicatedJobToActiveJobs := map[string][]*batchv1.Job{}
	for _, job := range activeJobs {
		replicatedJobName := job.Labels[jobset.ReplicatedJobNameKey]
		replicatedJobToActiveJobs[replicatedJobName] = append(replicatedJobToActiveJobs[replicatedJobName], job)
	}

	startupPolicy := js.Spec.StartupPolicy

	// Map where key is the Job name and value is the Job replicas.
	rJobsReplicas := map[string]int32{}

	// If JobSpec is unsuspended, ensure all active child Jobs are also
	// unsuspended and update the suspend condition to false.
	for _, replicatedJob := range js.Spec.ReplicatedJobs {
		replicatedJobStatus := findReplicatedJobStatus(replicatedJobStatuses, replicatedJob.Name)

		rJobsReplicas[replicatedJob.Name] = replicatedJob.Replicas

		// For depends on, the ReplicatedJob is created only after the previous ReplicatedJob reached the status.
		if !dependencyReachedStatus(replicatedJob, rJobsReplicas, replicatedJobStatuses) {
			continue
		}

		// If this replicatedJob has already started, continue.
		if inOrderStartupPolicy(startupPolicy) && allReplicasStarted(replicatedJob.Replicas, replicatedJobStatus) {
			continue
		}

		jobsFromRJob := replicatedJobToActiveJobs[replicatedJob.Name]
		for _, job := range jobsFromRJob {
			if !jobSuspended(job) {
				continue
			}
			if err := r.resumeJob(ctx, js, job, replicatedJobTemplateMap); err != nil {
				return err
			}
		}
		// If in order startup policy, we need to return early and allow for
		// this replicatedJob to become ready before resuming the next.
		if inOrderStartupPolicy(startupPolicy) {
			setInOrderStartupPolicyInProgressCondition(js, updateStatusOpts)
			return nil
		}
	}

	// Finally, set the suspended condition on the JobSet to false to indicate
	// the JobSet is no longer suspended.
	setJobSetResumedCondition(js, updateStatusOpts)
	return nil
}

func (r *JobSetReconciler) resumeJob(ctx context.Context, js *jobset.JobSet, job *batchv1.Job, replicatedJobTemplateMap map[string]corev1.PodTemplateSpec) error {
	log := ctrl.LoggerFrom(ctx)
	// Kubernetes validates that a job template is immutable
	// so if the job has started i.e., startTime != nil), we must set it to nil first.
	if job.Status.StartTime != nil {
		job.Status.StartTime = nil
		if err := r.Status().Update(ctx, job); err != nil {
			return err
		}
	}

	// Get name of parent replicated job and use it to look up the pod template.
	replicatedJobName := job.Labels[jobset.ReplicatedJobNameKey]
	replicatedJobPodTemplate := replicatedJobTemplateMap[replicatedJobName]
	// resourcesPropagated records whether any container/initContainer resources were
	// actually replaced below, so that unrelated update failures are not reported as
	// resource propagation failures.
	resourcesPropagated := false
	if job.Labels != nil && job.Labels[jobset.ReplicatedJobNameKey] != "" {
		// Certain fields on the Job pod template may be mutated while a JobSet is suspended,
		// for integration with Kueue. Ensure these updates are propagated to the child Jobs
		// when the JobSet is resumed.
		// Labels and annotations are merged rather than overwritten, since a different
		// controller (e.g., the Job controller) may have added labels/annotations to the
		// Job that do not exist in the ReplicatedJob pod template.
		job.Spec.Template.Labels = collections.MergeMaps(
			job.Spec.Template.Labels,
			replicatedJobPodTemplate.Labels,
		)
		job.Spec.Template.Annotations = collections.MergeMaps(
			job.Spec.Template.Annotations,
			replicatedJobPodTemplate.Annotations,
		)
		// Scheduling directives are rebuilt from the pod template rather than merged:
		// no other controller adds entries to them on the Job, and merging would keep
		// directives injected for a previous admission (e.g., by Kueue for a different
		// ResourceFlavor), leaving pods unschedulable or placed on the wrong nodes.
		// JobSet-owned entries added by constructJob are re-applied below.
		job.Spec.Template.Spec.NodeSelector = maps.Clone(replicatedJobPodTemplate.Spec.NodeSelector)
		job.Spec.Template.Spec.Tolerations = slices.Clone(replicatedJobPodTemplate.Spec.Tolerations)
		job.Spec.Template.Spec.SchedulingGates = slices.Clone(replicatedJobPodTemplate.Spec.SchedulingGates)
		_, exclusivePlacement := job.Annotations[jobset.ExclusiveKey]
		_, nodeSelectorStrategy := job.Annotations[jobset.NodeSelectorStrategyKey]
		if exclusivePlacement && nodeSelectorStrategy {
			addNamespacedJobNodeSelector(job)
			addTaintToleration(job)
		}

		if features.Enabled(features.ExecutionAttemptsTracking) {
			attemptsStr := strconv.Itoa(int(ptr.Deref(js.Status.ExecutionAttempts, 0)))
			if job.Spec.Template.Annotations == nil {
				job.Spec.Template.Annotations = make(map[string]string)
			}
			job.Spec.Template.Annotations[constants.ExecutionAttemptsKey] = attemptsStr

			if job.Annotations == nil {
				job.Annotations = make(map[string]string)
			}
			job.Annotations[constants.ExecutionAttemptsKey] = attemptsStr
		}

		// Container/InitContainer resources may also be mutated while the
		// JobSet is suspended (e.g., by Kueue/DWS for right-sizing). Propagate the latest
		// values from the ReplicatedJob's pod template to the child Job's containers,
		// matched by container name, when the Job is resumed.
		if features.Enabled(features.MutablePodResourcesForSuspendedJobSets) {
			var containersChanged, initContainersChanged bool
			job.Spec.Template.Spec.Containers, containersChanged = mergeContainerResources(
				job.Spec.Template.Spec.Containers,
				replicatedJobPodTemplate.Spec.Containers,
			)
			job.Spec.Template.Spec.InitContainers, initContainersChanged = mergeContainerResources(
				job.Spec.Template.Spec.InitContainers,
				replicatedJobPodTemplate.Spec.InitContainers,
			)
			resourcesPropagated = containersChanged || initContainersChanged
		}
	} else {
		log.Error(nil, "job missing ReplicatedJobName label")
	}
	job.Spec.Suspend = ptr.To(false)
	if err := r.Update(ctx, job); err != nil {
		// If container/initContainer resources were mutated while suspended, an Invalid
		// update here likely means the Kubernetes MutablePodResourcesForSuspendedJobs
		// feature gate is not enabled on the API server. Surface this via a Warning event
		// rather than only retrying silently in the reconcile backoff. Routine conflicts or
		// transient errors do not carry that meaning, so they are not reported.
		if resourcesPropagated && apierrors.IsInvalid(err) {
			r.Record.Eventf(js, nil, corev1.EventTypeWarning, constants.FailedResourcePropagationReason, "Reconciling",
				"Failed to propagate mutated resources to child Job %s: %v. Ensure MutablePodResourcesForSuspendedJobs is enabled on the API server.", job.Name, err)
		}
		return err
	}
	return nil
}

// mergeContainerResources returns a copy of jobContainers where each container's
// Resources are replaced with a deep copy of those of the container with the same
// name in templateContainers, if one exists. This includes resources.claims references,
// but does not modify the Pod's resourceClaims. This propagates resource mutations made to the
// ReplicatedJob's pod template while the JobSet was suspended to the child Job's
// containers when the Job is resumed.
//
// The second return value reports whether any container's resources actually
// changed, so callers can distinguish a real resource propagation from a no-op.
func mergeContainerResources(jobContainers, templateContainers []corev1.Container) ([]corev1.Container, bool) {
	if len(jobContainers) == 0 {
		return jobContainers, false
	}

	templateResourcesByName := make(map[string]corev1.ResourceRequirements, len(templateContainers))
	for _, container := range templateContainers {
		templateResourcesByName[container.Name] = container.Resources
	}

	changed := false
	merged := make([]corev1.Container, len(jobContainers))
	copy(merged, jobContainers)
	for i := range merged {
		if resources, exists := templateResourcesByName[merged[i].Name]; exists {
			if !apiequality.Semantic.DeepEqual(merged[i].Resources, resources) {
				changed = true
			}
			merged[i].Resources = *resources.DeepCopy()
		}
	}
	return merged, changed
}

func (r *JobSetReconciler) reconcileReplicatedJobs(ctx context.Context, js *jobset.JobSet, ownedJobs *childJobs, replicatedJobStatuses []jobset.ReplicatedJobStatus, updateStatusOpts *statusUpdateOpts) error {
	log := ctrl.LoggerFrom(ctx)
	startupPolicy := js.Spec.StartupPolicy

	// Map where key is the Job name and value is the Job replicas.
	rJobsReplicas := map[string]int32{}

	for _, replicatedJob := range js.Spec.ReplicatedJobs {
		jobs := constructJobsFromTemplate(js, &replicatedJob, ownedJobs)
		replicatedJobStatus := findReplicatedJobStatus(replicatedJobStatuses, replicatedJob.Name)

		rJobsReplicas[replicatedJob.Name] = replicatedJob.Replicas

		// For depends on, the ReplicatedJob is created only after the previous ReplicatedJob reached the status.
		if !dependencyReachedStatus(replicatedJob, rJobsReplicas, replicatedJobStatuses) {
			continue
		}

		// For startup policy, if the replicatedJob is started we can skip this loop.
		// Jobs have been created.
		if !jobSetSuspended(js) && inOrderStartupPolicy(startupPolicy) && allReplicasStarted(replicatedJob.Replicas, replicatedJobStatus) {
			continue
		}

		// Create jobs as necessary.
		if err := r.createJobs(ctx, js, jobs); err != nil {
			log.Error(err, "creating jobs")
			r.Record.Eventf(js, nil, corev1.EventTypeWarning, constants.JobCreationFailedReason, "Reconciling", err.Error())
			return err
		}

		// If we are using inOrder StartupPolicy, then we return to wait for jobs to be ready.
		// This updates the StartupPolicy condition and notifies that we are waiting
		// for this replicated job to start up before moving onto the next one.
		if !jobSetSuspended(js) && inOrderStartupPolicy(startupPolicy) {
			setInOrderStartupPolicyInProgressCondition(js, updateStatusOpts)
			return nil
		}
	}

	// Skip emitting a condition for StartupPolicy if JobSet is suspended
	if !jobSetSuspended(js) && inOrderStartupPolicy(startupPolicy) {
		setInOrderStartupPolicyCompletedCondition(js, updateStatusOpts)
	}
	return nil
}

func (r *JobSetReconciler) createJobs(ctx context.Context, js *jobset.JobSet, jobs []*batchv1.Job) error {
	log := ctrl.LoggerFrom(ctx)

	var lock sync.Mutex
	var finalErrs []error
	workqueue.ParallelizeUntil(ctx, constants.MaxParallelism, len(jobs), func(i int) {
		job := jobs[i]

		// Set jobset controller as owner of the job for garbage collection and reconciliation.
		if err := ctrl.SetControllerReference(js, job, r.Scheme); err != nil {
			lock.Lock()
			defer lock.Unlock()
			finalErrs = append(finalErrs, err)
			return
		}

		// Create the job.
		// TODO(#18): Deal with the case where the job exists but is not owned by the jobset.
		if err := r.Create(ctx, job); err != nil {
			lock.Lock()
			defer lock.Unlock()
			finalErrs = append(finalErrs, fmt.Errorf("job %q creation failed with error: %v", job.Name, err))
			return
		}
		log.V(2).Info("successfully created job", "job", klog.KObj(job))
	})
	allErrs := errors.Join(finalErrs...)
	return allErrs
}

func (r *JobSetReconciler) deleteJobs(ctx context.Context, jobsForDeletion []*batchv1.Job) error {
	log := ctrl.LoggerFrom(ctx)
	lock := &sync.Mutex{}
	var finalErrs []error
	workqueue.ParallelizeUntil(ctx, constants.MaxParallelism, len(jobsForDeletion), func(i int) {
		targetJob := jobsForDeletion[i]
		// Skip deleting jobs with deletion timestamp already set.
		if targetJob.DeletionTimestamp != nil {
			return
		}
		// Delete job. This deletion event will trigger another reconciliation,
		// where the jobs are recreated.
		foregroundPolicy := metav1.DeletePropagationForeground
		if err := r.Delete(ctx, targetJob, &client.DeleteOptions{PropagationPolicy: &foregroundPolicy}); client.IgnoreNotFound(err) != nil {
			lock.Lock()
			defer lock.Unlock()
			log.Error(err, fmt.Sprintf("failed to delete job: %q", targetJob.Name))
			finalErrs = append(finalErrs, err)
			return
		}
		log.V(2).Info("successfully deleted job", "job", klog.KObj(targetJob), "restart attempt", targetJob.Labels[targetJob.Labels[constants.RestartsKey]])
	})
	return errors.Join(finalErrs...)
}

// TODO: look into adopting service and updating the selector
// if it is not matching the job selector.
// headlessSvcPorts collects the unique container ports declared across all
// replicatedJobs' pod templates, so service meshes like Istio (which only
// route to ports declared on the Service) can reach headless service pods.
// Ports with a zero container port are skipped, an empty protocol defaults to
// TCP, and entries are deduplicated by port number and protocol. If no
// container declares a port, this returns nil and the service is created
// without ports, preserving the previous behavior.
func headlessSvcPorts(js *jobset.JobSet) []corev1.ServicePort {
	seen := make(map[string]bool)
	var ports []corev1.ServicePort
	for i := range js.Spec.ReplicatedJobs {
		podSpec := js.Spec.ReplicatedJobs[i].Template.Spec.Template.Spec
		for c := range podSpec.Containers {
			for _, p := range podSpec.Containers[c].Ports {
				if p.ContainerPort == 0 {
					continue
				}
				proto := p.Protocol
				if proto == "" {
					proto = corev1.ProtocolTCP
				}
				key := fmt.Sprintf("%d/%s", p.ContainerPort, proto)
				if seen[key] {
					continue
				}
				seen[key] = true
				ports = append(ports, corev1.ServicePort{
					// Name is <transport>-<port> (e.g. tcp-8080) to give each port a
					// unique, deterministic identifier within the 15 character limit
					// Kubernetes enforces on port names. This is a naming scheme only;
					// meshes select L7 protocols via the name prefix (http-/grpc-/...)
					// or appProtocol, which this does not set.
					Name:       fmt.Sprintf("%s-%d", strings.ToLower(string(proto)), p.ContainerPort),
					Port:       p.ContainerPort,
					TargetPort: intstr.FromInt32(p.ContainerPort),
					Protocol:   proto,
				})
			}
		}
	}
	return ports
}

func (r *JobSetReconciler) createHeadlessSvcIfNecessary(ctx context.Context, js *jobset.JobSet) error {
	log := ctrl.LoggerFrom(ctx)

	// Headless service is only necessary for indexed jobs whose pods need to communicate with
	// each other via pod hostnames.
	if !dnsHostnamesEnabled(js) {
		return nil
	}

	// Check if service already exists. The service name should match the subdomain specified in
	// Spec.Network.Subdomain, with default of <jobSetName> set by the webhook.
	// If the service doesn't exist in the same namespace, create it.
	var headlessSvc corev1.Service
	subdomain := GetSubdomain(js)
	if err := r.Get(ctx, types.NamespacedName{Name: subdomain, Namespace: js.Namespace}, &headlessSvc); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		headlessSvc := corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      subdomain,
				Namespace: js.Namespace,
			},
			Spec: corev1.ServiceSpec{
				ClusterIP: "None",
				Selector: map[string]string{
					jobset.JobSetNameKey: js.Name,
				},
				PublishNotReadyAddresses: ptr.Deref(js.Spec.Network.PublishNotReadyAddresses, true),
				Ports:                    headlessSvcPorts(js),
			},
		}

		// Set controller owner reference for garbage collection and reconciliation.
		if err := ctrl.SetControllerReference(js, &headlessSvc, r.Scheme); err != nil {
			return err
		}

		// Create headless service.
		if err := r.Create(ctx, &headlessSvc); err != nil {
			r.Record.Eventf(js, nil, corev1.EventTypeWarning, constants.HeadlessServiceCreationFailedReason, "Reconciling", err.Error())
			return err
		}
		log.V(2).Info("successfully created headless service", "service", klog.KObj(&headlessSvc))
		return nil
	}

	// Service already exists. If we own it, keep its ports in sync with the
	// declared container ports (e.g. after an upgrade that adds port propagation
	// to a headless service created without ports).
	desiredPorts := headlessSvcPorts(js)
	if metav1.IsControlledBy(&headlessSvc, js) && !apiequality.Semantic.DeepEqual(headlessSvc.Spec.Ports, desiredPorts) {
		headlessSvc.Spec.Ports = desiredPorts
		if err := r.Update(ctx, &headlessSvc); err != nil {
			return err
		}
		log.V(2).Info("updated headless service ports", "service", klog.KObj(&headlessSvc))
	}
	return nil
}

// syncJobScaling applies in-place updates to the parallelism and completions of existing active child jobs
// to match the desired state in the JobSet template (Elastic Indexed Jobs).
func (r *JobSetReconciler) syncJobScaling(ctx context.Context, js *jobset.JobSet, activeJobs []*batchv1.Job) error {

	if !features.Enabled(features.ElasticJobSet) {
		return nil
	}

	log := ctrl.LoggerFrom(ctx)
	var finalErrs []error

	// Lookup map for the desired scaling configurations
	type scalingConfig struct {
		parallelism *int32
		completions *int32
	}
	desiredScaling := make(map[string]scalingConfig)
	for _, rjob := range js.Spec.ReplicatedJobs {
		desiredScaling[rjob.Name] = scalingConfig{
			parallelism: rjob.Template.Spec.Parallelism,
			completions: rjob.Template.Spec.Completions,
		}
	}

	// Iterate through active jobs and patch them if their scaling configuration is out of sync
	for _, job := range activeJobs {
		rjobName, ok := job.Labels[jobset.ReplicatedJobNameKey]
		if !ok {
			continue // Skip if label is missing
		}

		desired, exists := desiredScaling[rjobName]
		if !exists {
			continue
		}

		if jobScalingNeedsPatch(job, desired.parallelism, desired.completions) {
			patch := client.MergeFrom(job.DeepCopy())
			job.Spec.Parallelism = desired.parallelism
			job.Spec.Completions = desired.completions

			log.V(2).Info("Patching child Job for horizontal pod scaling",
				"job", klog.KObj(job),
				"parallelism", ptr.Deref(desired.parallelism, 0),
				"completions", ptr.Deref(desired.completions, 0))

			if err := r.Patch(ctx, job, patch); err != nil {
				finalErrs = append(finalErrs, fmt.Errorf("failed to patch job %q for scaling: %w", job.Name, err))
			}
		}
	}

	return errors.Join(finalErrs...)
}

// jobScalingNeedsPatch evaluates whether a job's parallelism or completions
// are out of sync with the desired state. It also guarantees we only trigger
// a patch if the desired state is valid for Elastic Indexed Jobs (P == C).
func jobScalingNeedsPatch(job *batchv1.Job, desiredParallelism, desiredCompletions *int32) bool {
	// Parallelism and Completions should be equal for elastic scaling.
	// If the desired state is out of sync with itself, it's an invalid configuration.
	if !ptr.Equal(desiredParallelism, desiredCompletions) {
		return false
	}

	// 2. Check if the Job has drifted from the desired state.
	parallelismChanged := !ptr.Equal(job.Spec.Parallelism, desiredParallelism)
	completionsChanged := !ptr.Equal(job.Spec.Completions, desiredCompletions)

	return parallelismChanged || completionsChanged
}

// executeSuccessPolicy checks the completed jobs against the jobset success policy
// and updates the jobset status to completed if the success policy conditions are met.
// Returns a boolean value indicating if the jobset was completed or not.
func executeSuccessPolicy(js *jobset.JobSet, ownedJobs *childJobs, updateStatusOpts *statusUpdateOpts) bool {
	if numJobsMatchingSuccessPolicy(js, ownedJobs.successful) >= numJobsExpectedToSucceed(js) {
		setJobSetCompletedCondition(js, updateStatusOpts)
		return true
	}
	return false
}

func constructJobsFromTemplate(js *jobset.JobSet, rjob *jobset.ReplicatedJob, ownedJobs *childJobs) []*batchv1.Job {
	var jobs []*batchv1.Job
	// If the JobSet is using the BlockingRecreate failure policy, we should not create any new jobs until
	// all the jobs slated for deletion (i.e. from the last restart index) have been deleted.
	useBlockingRecreate := js.Spec.FailurePolicy != nil && js.Spec.FailurePolicy.RestartStrategy == jobset.BlockingRecreate
	if len(ownedJobs.previous) > 0 && useBlockingRecreate {
		return jobs
	}

	for jobIdx := 0; jobIdx < int(rjob.Replicas); jobIdx++ {
		jobName := placement.GenJobName(js.Name, rjob.Name, jobIdx)
		if create := shouldCreateJob(jobName, ownedJobs); !create {
			continue
		}
		job := constructJob(js, rjob, jobIdx)
		jobs = append(jobs, job)
	}
	return jobs
}

func constructJob(js *jobset.JobSet, rjob *jobset.ReplicatedJob, jobIdx int) *batchv1.Job {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      maps.Clone(rjob.Template.Labels),
			Annotations: maps.Clone(rjob.Template.Annotations),
			Name:        placement.GenJobName(js.Name, rjob.Name, jobIdx),
			Namespace:   js.Namespace,
		},
		Spec: *rjob.Template.Spec.DeepCopy(),
	}
	// Label and annotate both job and pod template spec.
	labelAndAnnotateObject(job, js, rjob, jobIdx)
	labelAndAnnotateObject(&job.Spec.Template, js, rjob, jobIdx)

	// If enableDNSHostnames is set, update job spec to set subdomain as
	// job name (a headless service with same name as job will be created later).
	if dnsHostnamesEnabled(js) {
		job.Spec.Template.Spec.Subdomain = GetSubdomain(js)
	}

	// If this job is using the nodeSelectorStrategy implementation of exclusive placement,
	// add the job name label as a nodeSelector, and add a toleration for the no schedule taint.
	// The node label and node taint must be added to the nodes separately by a user/script.
	_, exclusivePlacement := job.Annotations[jobset.ExclusiveKey]
	_, nodeSelectorStrategy := job.Annotations[jobset.NodeSelectorStrategyKey]
	if exclusivePlacement && nodeSelectorStrategy {
		addNamespacedJobNodeSelector(job)
		addTaintToleration(job)
	}

	// if Suspend is set, then we assume all jobs will be suspended also.
	jobsetSuspended := jobSetSuspended(js)
	job.Spec.Suspend = ptr.To(jobsetSuspended)

	// If VolumeClaimPolicies are set, update Job spec to set volumes and volumeMounts.
	if len(js.Spec.VolumeClaimPolicies) > 0 {
		addVolumes(job, js)
	}

	// If scheduling is configured, annotate child jobs with downward mapping annotations
	// and inject schedulingGroup into the pod template so pods join the correct PodGroup.
	if features.Enabled(features.JobSetWorkloadAwareSchedulingAPI) && js.Spec.Scheduling != nil {
		if job.Annotations == nil {
			job.Annotations = make(map[string]string)
		}
		templateName := schedulingGroupTemplateName(js, rjob.Name, jobIdx)
		job.Annotations[SchedulingWorkloadNameKey] = workloadName(js)
		job.Annotations[SchedulingGroupTemplateNameKey] = templateName
		pgName := schedulingPodGroupName(js, templateName)

		// Inject schedulingGroup into the pod template so that pods are
		// associated with the PodGroup by the WAS scheduler.
		job.Spec.Template.Spec.SchedulingGroup = &corev1.PodSchedulingGroup{
			PodGroupName: ptr.To(pgName),
		}
	}

	return job
}

func addTaintToleration(job *batchv1.Job) {
	job.Spec.Template.Spec.Tolerations = append(job.Spec.Template.Spec.Tolerations,
		corev1.Toleration{
			Key:      jobset.NoScheduleTaintKey,
			Operator: corev1.TolerationOpExists,
			Effect:   corev1.TaintEffectNoSchedule,
		},
	)
}

func shouldCreateJob(jobName string, ownedJobs *childJobs) bool {
	// Check if this job exists already.
	// TODO: maybe we can use a job map here so we can do O(1) lookups
	// to check if the job already exists, rather than a linear scan
	// through all the jobs owned by the jobset.
	for _, job := range slices.Concat(ownedJobs.active, ownedJobs.successful, ownedJobs.failed, ownedJobs.previous) {
		if jobName == job.Name {
			return false
		}
	}
	return true
}

// labelAndAnnotateObjects adds standard JobSet related labels and annotations a k8s object.
// In practice it is used to label and annotate child Jobs and pods.
// The same set of labels are also as added as annotations for simplicity's sake.
// The two exceptions to this are:
//  1. "alpha.jobset.sigs.k8s.io/exclusive-topology" which is
//     a JobSet annotation optionally added by the user, so we only add it as an annotation
//     to child Jobs and pods if it is defined, and do not add it as a label.
//  2. "alpha.jobset.sigs.k8s.io/node-selector" which is another optional
//     annotation applied by the user to indicate they are using the
//     nodeSelector exclusive placement strategy, where they have manually
//     labelled the nodes ahead of time with hack/label_nodes/label_nodes.py
func labelAndAnnotateObject(obj metav1.Object, js *jobset.JobSet, rjob *jobset.ReplicatedJob, jobIdx int) {
	jobName := placement.GenJobName(js.Name, rjob.Name, jobIdx)

	// Set labels on the object.
	labels := make(map[string]string)
	maps.Copy(labels, obj.GetLabels())
	labels[jobset.JobSetNameKey] = js.Name
	labels[jobset.JobSetUIDKey] = string(js.GetUID())
	labels[jobset.ReplicatedJobNameKey] = rjob.Name
	labels[constants.RestartsKey] = strconv.Itoa(int(js.Status.Restarts))
	if features.Enabled(features.RestartJob) {
		labels[constants.JobRestartAttemptKey] = strconv.Itoa(int(getJobRestarts(js, rjob.Name)[jobIdx]))
	}
	labels[jobset.ReplicatedJobReplicas] = strconv.Itoa(int(rjob.Replicas))
	labels[jobset.GlobalReplicasKey] = globalReplicas(js)
	labels[jobset.JobIndexKey] = strconv.Itoa(jobIdx)
	labels[jobset.JobKey] = jobHashKey(js.Namespace, jobName)
	labels[jobset.JobGlobalIndexKey] = globalJobIndex(js, rjob.Name, jobIdx)
	labels[jobset.GroupNameKey] = rjob.GroupName
	labels[jobset.GroupReplicasKey] = groupReplicas(js, rjob.GroupName)
	labels[jobset.JobGroupIndexKey] = groupJobIndex(js, rjob.GroupName, rjob.Name, jobIdx)

	annotations := make(map[string]string)
	maps.Copy(annotations, obj.GetAnnotations())
	annotations[jobset.JobSetNameKey] = js.Name
	annotations[jobset.JobSetUIDKey] = string(js.GetUID())
	annotations[jobset.ReplicatedJobNameKey] = rjob.Name
	annotations[constants.RestartsKey] = strconv.Itoa(int(js.Status.Restarts))
	if features.Enabled(features.RestartJob) {
		annotations[constants.JobRestartAttemptKey] = strconv.Itoa(int(getJobRestarts(js, rjob.Name)[jobIdx]))
	}
	if features.Enabled(features.ExecutionAttemptsTracking) {
		if js.Status.ExecutionAttempts != nil {
			annotations[constants.ExecutionAttemptsKey] = strconv.Itoa(int(*js.Status.ExecutionAttempts))
		}
	}

	annotations[jobset.ReplicatedJobReplicas] = strconv.Itoa(int(rjob.Replicas))
	annotations[jobset.GlobalReplicasKey] = globalReplicas(js)
	annotations[jobset.JobIndexKey] = strconv.Itoa(jobIdx)
	annotations[jobset.JobKey] = jobHashKey(js.Namespace, jobName)
	annotations[jobset.JobGlobalIndexKey] = globalJobIndex(js, rjob.Name, jobIdx)
	annotations[jobset.GroupNameKey] = rjob.GroupName
	annotations[jobset.GroupReplicasKey] = groupReplicas(js, rjob.GroupName)
	annotations[jobset.JobGroupIndexKey] = groupJobIndex(js, rjob.GroupName, rjob.Name, jobIdx)

	// Apply coordinator annotation/label if a coordinator is defined in the JobSet spec.
	if js.Spec.Coordinator != nil {
		labels[jobset.CoordinatorKey] = CoordinatorEndpoint(js)
		annotations[jobset.CoordinatorKey] = CoordinatorEndpoint(js)
	}

	// Check for JobSet level exclusive placement.
	if topologyDomain, exists := js.Annotations[jobset.ExclusiveKey]; exists {
		annotations[jobset.ExclusiveKey] = topologyDomain
		// Check if we are using nodeSelectorStrategy implementation of exclusive placement at the JobSet level.
		if value, ok := js.Annotations[jobset.NodeSelectorStrategyKey]; ok {
			annotations[jobset.NodeSelectorStrategyKey] = value
		}
	}
	// Check for ReplicatedJob level exclusive placement.
	if topologyDomain, exists := rjob.Template.Annotations[jobset.ExclusiveKey]; exists {
		annotations[jobset.ExclusiveKey] = topologyDomain
		// Check if we are using nodeSelectorStrategy implementation of exclusive placement at the ReplicatedJob level.
		if value, ok := rjob.Template.Annotations[jobset.NodeSelectorStrategyKey]; ok {
			annotations[jobset.NodeSelectorStrategyKey] = value
		}
	}

	obj.SetLabels(labels)
	obj.SetAnnotations(annotations)
}

func JobFinished(job *batchv1.Job) (bool, batchv1.JobConditionType) {
	for _, c := range job.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true, c.Type
		}
	}
	return false, ""
}

func GetSubdomain(js *jobset.JobSet) string {
	// If enableDNSHostnames is set, and subdomain is unset, default the subdomain to be the JobSet name.
	// This must be done in the controller rather than in the request-time defaulting, since if a JobSet
	// uses generateName rather than setting the name explicitly, the JobSet name will still be an empty
	// string at that time.
	if js.Spec.Network != nil && js.Spec.Network.Subdomain != "" {
		return js.Spec.Network.Subdomain
	}
	return js.Name
}

// addNamespacedJobNodeSelector adds the namespaced job name as a nodeSelector for use by the
// nodeSelector exclusive job placement strategy, where the user has labeled nodes ahead of time
// with one job name label per nodepool using hack/label_nodes/label_nodes.py
func addNamespacedJobNodeSelector(job *batchv1.Job) {
	if job.Spec.Template.Spec.NodeSelector == nil {
		job.Spec.Template.Spec.NodeSelector = make(map[string]string)
	}
	job.Spec.Template.Spec.NodeSelector[jobset.NamespacedJobKey] = namespacedJobName(job.Namespace, job.Name)
}

// Human readable namespaced job name. We must use '_' to separate namespace and job instead of '/'
// since the '/' character is not allowed in label values.
func namespacedJobName(ns, jobName string) string {
	return fmt.Sprintf("%s_%s", ns, jobName)
}

// jobHashKey returns the SHA1 hash of the namespaced job name (i.e. <namespace>/<jobName>).
func jobHashKey(ns string, jobName string) string {
	return sha1Hash(fmt.Sprintf("%s/%s", ns, jobName))
}

// sha1Hash accepts an input string and returns the 40 character SHA1 hash digest of the input string.
func sha1Hash(s string) string {
	h := sha1.New()
	h.Write([]byte(s))
	return hex.EncodeToString(h.Sum(nil))
}

func jobSetFinished(js *jobset.JobSet) bool {
	for _, c := range js.Status.Conditions {
		if (c.Type == string(jobset.JobSetCompleted) || c.Type == string(jobset.JobSetFailed)) && c.Status == metav1.ConditionTrue {
			return true
		}
	}
	return false
}

func allJobsReady(js *jobset.JobSet, rjobStatuses []jobset.ReplicatedJobStatus) bool {
	totalReplicas := 0
	readyReplicas := 0
	for _, rjSpec := range js.Spec.ReplicatedJobs {
		totalReplicas += int(rjSpec.Replicas)
	}
	for _, rjStatus := range rjobStatuses {
		readyReplicas += int(rjStatus.Ready + rjStatus.Succeeded)
	}
	return totalReplicas == readyReplicas
}

func jobSetMarkedForDeletion(js *jobset.JobSet) bool {
	return js.DeletionTimestamp != nil
}

func dnsHostnamesEnabled(js *jobset.JobSet) bool {
	return js.Spec.Network != nil && js.Spec.Network.EnableDNSHostnames != nil && *js.Spec.Network.EnableDNSHostnames
}

func jobSetSuspended(js *jobset.JobSet) bool {
	return ptr.Deref(js.Spec.Suspend, false)
}

func jobSuspended(job *batchv1.Job) bool {
	return ptr.Deref(job.Spec.Suspend, false)
}

func findReplicatedJobStatus(replicatedJobStatus []jobset.ReplicatedJobStatus, replicatedJobName string) *jobset.ReplicatedJobStatus {
	for _, status := range replicatedJobStatus {
		if status.Name == replicatedJobName {
			return &status
		}
	}
	return nil
}

// managedByExternalController returns a pointer to the name of the external controller managing
// the JobSet, if one exists. Otherwise, it returns nil.
func managedByExternalController(js *jobset.JobSet) *string {
	if controllerName := js.Spec.ManagedBy; controllerName != nil && *controllerName != jobset.JobSetControllerName {
		return controllerName
	}
	return nil
}

// enqueueEvent appends a new k8s event to be emitted if and only after running the status
// update functions in the updateStatusOpts, the status update API call succeeds.
func enqueueEvent(updateStatusOpts *statusUpdateOpts, event *eventParams) {
	updateStatusOpts.events = append(updateStatusOpts.events, event)
}

// function parameters for setCondition
type conditionOpts struct {
	eventType string
	condition *metav1.Condition
}

// setCondition will add a new condition to the JobSet status (or update an existing one),
// and enqueue an event for emission if the status update succeeds at the end of the reconcile.
func setCondition(js *jobset.JobSet, condOpts *conditionOpts, updateStatusOpts *statusUpdateOpts) {
	// Return early if no status update is required for this condition.
	if !updateCondition(js, condOpts) {
		return
	}

	if updateStatusOpts == nil {
		updateStatusOpts = &statusUpdateOpts{}
	}

	// If we made some changes to the status conditions, configure updateStatusOpts
	// to persist the status update at the end of the reconciliation attempt.
	updateStatusOpts.shouldUpdate = true

	// Conditionally emit an event for each JobSet condition update if and only if
	// the status update call is successful.
	event := &eventParams{
		object:       js,
		eventType:    condOpts.eventType,
		eventReason:  condOpts.condition.Reason,
		eventMessage: condOpts.condition.Message,
	}
	enqueueEvent(updateStatusOpts, event)
}

// updateCondition accepts a given condition and does one of the following:
//  1. If an identical condition already exists, do nothing and return false (indicating
//     no change was made).
//  2. If a condition of the same type exists but with a different status, update
//     the condition in place and return true (indicating a condition change was made).
func updateCondition(js *jobset.JobSet, opts *conditionOpts) bool {
	if opts == nil || opts.condition == nil {
		return false
	}

	found := false
	shouldUpdate := false
	newCond := *opts.condition
	newCond.LastTransitionTime = metav1.Now()

	for i, currCond := range js.Status.Conditions {
		// If condition type has a status change, update it.
		if newCond.Type == currCond.Type {
			// Status change of an existing condition. Update status call will be required.
			if newCond.Status != currCond.Status {
				js.Status.Conditions[i] = newCond
				shouldUpdate = true
			} else if newCond.Reason != currCond.Reason || newCond.Message != currCond.Message {
				newCond.LastTransitionTime = currCond.LastTransitionTime
				js.Status.Conditions[i] = newCond
				shouldUpdate = true
			}

			found = true
		} else {
			// If conditions are of different types, only perform an update if they are both true
			// and they are mutually exclusive. If so, then set the existing condition status to
			// false before adding the new condition.
			if exclusiveConditions(currCond, newCond) &&
				currCond.Status == metav1.ConditionTrue &&
				newCond.Status == metav1.ConditionTrue {
				js.Status.Conditions[i].Status = metav1.ConditionFalse
				js.Status.Conditions[i].LastTransitionTime = newCond.LastTransitionTime
				shouldUpdate = true
			}
		}
	}

	// Condition doesn't exist, add it if condition status is true.
	if !found && newCond.Status == metav1.ConditionTrue {
		js.Status.Conditions = append(js.Status.Conditions, newCond)
		shouldUpdate = true
	}
	return shouldUpdate
}

// setJobSetCompletedCondition sets a condition and terminal state on the JobSet status indicating it has completed.
func setJobSetCompletedCondition(js *jobset.JobSet, updateStatusOpts *statusUpdateOpts) {
	setCondition(js, makeCompletedConditionsOpts(), updateStatusOpts)
	setRestartingConditionFalse(js, constants.RestartingJobSetReasonJobSetCompleted, constants.AllJobsCompletedMessage, updateStatusOpts)
	js.Status.TerminalState = string(jobset.JobSetCompleted)
	// Update the metrics
	metrics.JobSetCompleted(js.Name, js.Namespace)
}

// setJobSetSuspendedCondition sets a condition on the JobSet status indicating it is currently suspended.
func setJobSetSuspendedCondition(js *jobset.JobSet, updateStatusOpts *statusUpdateOpts) {
	setCondition(js, makeSuspendedConditionOpts(), updateStatusOpts)
	setRestartingConditionFalse(js, constants.RestartingJobSetReasonJobSetSuspended, constants.JobSetSuspendedMessage, updateStatusOpts)
}

// setJobSetResumedCondition sets a condition on the JobSet status indicating it has been resumed.
// This updates the "suspended" condition type from "true" to "false."
func setJobSetResumedCondition(js *jobset.JobSet, updateStatusOpts *statusUpdateOpts) {
	setCondition(js, makeResumedConditionOpts(), updateStatusOpts)
}

func setRestartingConditionFalse(js *jobset.JobSet, reason, message string, updateStatusOpts *statusUpdateOpts) {
	condOpts := &conditionOpts{
		eventType: corev1.EventTypeNormal,
		condition: &metav1.Condition{
			Type:    string(jobset.JobSetRestarting),
			Status:  metav1.ConditionFalse,
			Reason:  reason,
			Message: message,
		},
	}
	setCondition(js, condOpts, updateStatusOpts)
}

// completedConditionsOpts contains the options we use to generate the JobSet completed condition.
func makeCompletedConditionsOpts() *conditionOpts {
	return &conditionOpts{
		eventType: corev1.EventTypeNormal,
		condition: &metav1.Condition{
			Type:    string(jobset.JobSetCompleted),
			Status:  metav1.ConditionTrue,
			Reason:  constants.AllJobsCompletedReason,
			Message: constants.AllJobsCompletedMessage,
		},
	}
}

// makeSuspendedConditionOpts returns the options we use to generate the JobSet suspended condition.
func makeSuspendedConditionOpts() *conditionOpts {
	return &conditionOpts{
		eventType: corev1.EventTypeNormal,
		condition: &metav1.Condition{
			Type:               string(jobset.JobSetSuspended),
			Status:             metav1.ConditionTrue,
			LastTransitionTime: metav1.Now(),
			Reason:             constants.JobSetSuspendedReason,
			Message:            constants.JobSetSuspendedMessage,
		},
	}
}

// makeResumedConditionOpts returns the options we use to generate the JobSet resumed condition.
func makeResumedConditionOpts() *conditionOpts {
	return &conditionOpts{
		eventType: corev1.EventTypeNormal,
		condition: &metav1.Condition{
			Type:               string(jobset.JobSetSuspended),
			Status:             metav1.ConditionFalse,
			LastTransitionTime: metav1.Now(),
			Reason:             constants.JobSetResumedReason,
			Message:            constants.JobSetResumedMessage,
		},
	}
}

// replicatedJobStatusesEqual compares two slices of replicatedJob statuses, and returns
// a boolean value indicating if they are equal. This is a semantic equality check, not
// a memory equality check.
func replicatedJobStatusesEqual(oldStatuses, newStatuses []jobset.ReplicatedJobStatus) bool {
	sort.Slice(oldStatuses, func(i, j int) bool {
		return oldStatuses[i].Name > oldStatuses[j].Name
	})
	sort.Slice(newStatuses, func(i, j int) bool {
		return newStatuses[i].Name > newStatuses[j].Name
	})
	return apiequality.Semantic.DeepEqual(oldStatuses, newStatuses)
}

// exclusiveConditions accepts 2 conditions and returns a boolean indicating if
// they are mutually exclusive.
func exclusiveConditions(cond1, cond2 metav1.Condition) bool {
	inProgressAndCompleted := cond1.Type == string(jobset.JobSetStartupPolicyInProgress) &&
		cond2.Type == string(jobset.JobSetStartupPolicyCompleted)
	completedAndInProgress := cond1.Type == string(jobset.JobSetStartupPolicyCompleted) &&
		cond2.Type == string(jobset.JobSetStartupPolicyInProgress)
	return inProgressAndCompleted || completedAndInProgress
}

// CoordinatorEndpoint returns the stable network endpoint where the coordinator pod can be reached.
// This function assumes the caller has validated that jobset.Spec.Coordinator != nil.
func CoordinatorEndpoint(js *jobset.JobSet) string {
	return fmt.Sprintf("%s-%s-%d-%d.%s", js.Name, js.Spec.Coordinator.ReplicatedJob, js.Spec.Coordinator.JobIndex, js.Spec.Coordinator.PodIndex, GetSubdomain(js))
}

// globalJobIndex determines the job global index for a given job. The job global index is a unique
// global index for the job, with values ranging from 0 to N-1,
// where N=total number of jobs in the jobset. The job global index is calculated by
// iterating through the replicatedJobs in the order, as defined in the JobSet
// spec, keeping a cumulative sum of total replicas seen so far, then when we
// arrive at the parent replicatedJob of the target job, we add the local job
// index to our running sum of total jobs seen so far, in order to arrive at
// the final job global index value.
//
// Below is a diagram illustrating how job global indexes differ from job indexes.
//
// |                             my-jobset                             |
// |        replicated job A         |        replicated job B         |
// |    job index 0 |   job index 1  |   job index 0  | job index 1    |
// | global index 0 | global index 1 | global index 2 | global index 3 |
//
// Returns an empty string if the parent replicated Job does not exist,
// although this should never happen in practice.
func globalJobIndex(js *jobset.JobSet, replicatedJobName string, jobIdx int) string {
	currTotalJobs := 0
	for _, rjob := range js.Spec.ReplicatedJobs {
		if rjob.Name == replicatedJobName {
			return strconv.Itoa(currTotalJobs + jobIdx)
		}
		currTotalJobs += int(rjob.Replicas)
	}
	return ""
}

// globalReplicas calculates the total number of replicas across all replicated jobs in a JobSet.
func globalReplicas(js *jobset.JobSet) string {
	currGlobalReplicas := 0
	for _, rjob := range js.Spec.ReplicatedJobs {
		currGlobalReplicas += int(rjob.Replicas)
	}
	return strconv.Itoa(currGlobalReplicas)
}

// groupJobIndex determines the job group index for a given job. The job group index is a unique
// index for the job within its group, with values ranging from 0 to N-1,
// where N=total number of jobs in the group.
func groupJobIndex(js *jobset.JobSet, groupName string, replicatedJobName string, jobIdx int) string {
	currTotalJobs := 0
	for _, rjob := range js.Spec.ReplicatedJobs {
		if rjob.GroupName == groupName {
			if rjob.Name == replicatedJobName {
				return strconv.Itoa(currTotalJobs + jobIdx)
			}
			currTotalJobs += int(rjob.Replicas)
		}
	}
	return ""
}

// groupReplicas calculates the total number of replicas across all replicated jobs in a JobSet
// that belong to the same group.
func groupReplicas(js *jobset.JobSet, groupName string) string {
	currGroupReplicas := 0
	for _, rjob := range js.Spec.ReplicatedJobs {
		if rjob.GroupName == groupName {
			currGroupReplicas += int(rjob.Replicas)
		}
	}
	return strconv.Itoa(currGroupReplicas)
}
