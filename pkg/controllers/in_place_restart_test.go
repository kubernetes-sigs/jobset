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
	"testing"

	"github.com/go-logr/logr"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
	testutils "sigs.k8s.io/jobset/pkg/util/testing"
)

func TestIsInPlaceRestartStrategy(t *testing.T) {
	tests := []struct {
		name string
		js   *jobset.JobSet
		want bool
	}{
		{
			name: "in-place restart strategy",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					RestartStrategy: jobset.InPlaceRestart,
				}).Obj(),
			want: true,
		},
		{
			name: "recreate strategy",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					RestartStrategy: jobset.Recreate,
				}).Obj(),
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isInPlaceRestartStrategy(tc.js); got != tc.want {
				t.Errorf("isInPlaceRestartStrategy() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGetMaxContainerRestartCount(t *testing.T) {
	tests := []struct {
		name      string
		childPods *corev1.PodList
		want      int32
	}{
		{
			name: "single pod single container",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					{
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{RestartCount: 5},
							},
						},
					},
				},
			},
			want: 5,
		},
		{
			name: "multiple pods multiple containers",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					{
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{RestartCount: 1},
								{RestartCount: 3},
							},
						},
					},
					{
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{RestartCount: 2},
								{RestartCount: 4},
							},
						},
					},
				},
			},
			want: 4,
		},
		{
			name: "init containers",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					{
						Status: corev1.PodStatus{
							InitContainerStatuses: []corev1.ContainerStatus{
								{RestartCount: 10},
							},
							ContainerStatuses: []corev1.ContainerStatus{
								{RestartCount: 5},
							},
						},
					},
				},
			},
			want: 10,
		},
		{
			name: "no pods",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{},
			},
			want: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := getMaxContainerRestartCount(tc.childPods); got != tc.want {
				t.Errorf("getMaxContainerRestartCount() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGetInPlaceRestartAttempts(t *testing.T) {
	now := metav1.Now()
	terminatingPod := testutils.MakePod("pod-term", "default").
		Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj()
	terminatingPod.DeletionTimestamp = &now
	terminatingPod.Finalizers = []string{"jobset.sigs.k8s.io/test"}

	tests := []struct {
		name      string
		js        *jobset.JobSet
		ownedJobs *childJobs
		childPods *corev1.PodList
		want      inPlaceRestartPodState
		wantErr   bool
	}{
		{
			name: "pods with valid annotations",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					testutils.MakePod("pod-1", "default").
						Annotations(map[string]string{"jobset.sigs.k8s.io/in-place-restart-attempt": "0"}).Obj(),
					testutils.MakePod("pod-2", "default").
						Annotations(map[string]string{"jobset.sigs.k8s.io/in-place-restart-attempt": "1"}).Obj(),
				},
			},
			want: inPlaceRestartPodState{
				attempts:      []int32{0, 1},
				coveredActive: 2,
			},
		},
		{
			name: "pods with missing annotations",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					testutils.MakePod("pod-1", "default").Obj(),
					testutils.MakePod("pod-2", "default").
						Annotations(map[string]string{"jobset.sigs.k8s.io/in-place-restart-attempt": "1"}).Obj(),
				},
			},
			want: inPlaceRestartPodState{
				attempts:      []int32{1},
				coveredActive: 1,
			},
		},
		{
			name: "pods with invalid integer annotations",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					testutils.MakePod("pod-1", "default").
						Annotations(map[string]string{"jobset.sigs.k8s.io/in-place-restart-attempt": "invalid"}).Obj(),
				},
			},
			wantErr: true,
		},
		{
			name: "pods with negative integer annotations",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					testutils.MakePod("pod-1", "default").
						Annotations(map[string]string{"jobset.sigs.k8s.io/in-place-restart-attempt": "-1"}).Obj(),
				},
			},
			wantErr: true,
		},
		{
			name: "failed pod is skipped",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					testutils.MakePod("pod-1", "default").
						Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
					testutils.MakePod("pod-2", "default").
						SetStatus(corev1.PodStatus{Phase: corev1.PodFailed}).
						Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				},
			},
			want: inPlaceRestartPodState{
				attempts:      []int32{1},
				coveredActive: 1,
			},
		},
		{
			name: "succeeded pod is counted separately",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					testutils.MakePod("pod-1", "default").
						SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
						Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
					testutils.MakePod("pod-2", "default").
						Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				},
			},
			want: inPlaceRestartPodState{
				attempts:       []int32{1},
				coveredActive:  1,
				completedCount: 1,
			},
		},
		{
			name: "terminating pod is skipped",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{
					terminatingPod,
					testutils.MakePod("pod-2", "default").
						Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				},
			},
			want: inPlaceRestartPodState{
				attempts:      []int32{1},
				coveredActive: 1,
			},
		},
		{
			name: "no pods",
			childPods: &corev1.PodList{
				Items: []corev1.Pod{},
			},
			want: inPlaceRestartPodState{
				attempts: []int32{},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := getPodInPlaceRestartState(tc.js, buildReplicatedJobMap(tc.js), tc.ownedJobs, tc.childPods)
			if (err != nil) != tc.wantErr {
				t.Errorf("getPodInPlaceRestartState() error = %v, wantErr %v", err, tc.wantErr)
				return
			}
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(inPlaceRestartPodState{})); diff != "" {
				t.Errorf("getPodInPlaceRestartState() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAddCompletedIndexes(t *testing.T) {
	tests := []struct {
		name             string
		completedIndexes string
		completions      int
		want             []int
	}{
		{
			name:             "single index and range",
			completedIndexes: "0,2-4",
			completions:      5,
			want:             []int{0, 2, 3, 4},
		},
		{
			name:             "clamps out of bounds and ignores malformed tokens",
			completedIndexes: "-1,1,3-10,8-5,foo",
			completions:      5,
			want:             []int{1, 3, 4},
		},
		{
			name:             "negative reversed token ignored",
			completedIndexes: "-3--1,2",
			completions:      4,
			want:             []int{2},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotIndexes := make(map[int]struct{})
			addCompletedIndexes(gotIndexes, tc.completedIndexes, tc.completions)
			wantIndexes := make(map[int]struct{}, len(tc.want))
			for _, idx := range tc.want {
				wantIndexes[idx] = struct{}{}
			}
			if diff := cmp.Diff(wantIndexes, gotIndexes); diff != "" {
				t.Errorf("addCompletedIndexes() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestExceededMaxRestarts(t *testing.T) {
	tests := []struct {
		name                   string
		js                     *jobset.JobSet
		inPlaceRestartAttempts []int32
		want                   bool
	}{
		{
			name: "max restarts exceeded with 0 job recreations",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					Restarts:                0,
					RestartsCountTowardsMax: 0,
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 2},
			want:                   true,
		},
		{
			name: "max restarts not exceeded with 0 job recreations",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 2,
				}).
				SetStatus(jobset.JobSetStatus{
					Restarts:                0,
					RestartsCountTowardsMax: 0,
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 2},
			want:                   false,
		},
		{
			name: "max restarts exceeded with 1 job recreation",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					Restarts:                1,
					RestartsCountTowardsMax: 1,
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 2},
			want:                   true,
		},
		{
			name: "max restarts not exceeded with 1 job recreation",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 2,
				}).
				SetStatus(jobset.JobSetStatus{
					Restarts:                1,
					RestartsCountTowardsMax: 1,
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 2},
			want:                   false,
		},
		{
			name: "max restarts exceeded with uncounted restarts",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					Restarts:                2,
					RestartsCountTowardsMax: 1,
				}).Obj(),
			inPlaceRestartAttempts: []int32{2, 3},
			// max(inPlaceRestartAttempts) - (restarts - restartsCountTowardsMax) > maxRestarts ?
			// 3 - (2 - 1) = 2 > 1 is true !
			want: true,
		},
		{
			name: "max restarts not exceeded with uncounted restarts",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					Restarts:                2,
					RestartsCountTowardsMax: 1,
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 2},
			// max(inPlaceRestartAttempts) - (restarts - restartsCountTowardsMax) > maxRestarts ?
			// 2 - (2 - 1) = 1 > 1 is false !
			want: false,
		},
		{
			name: "max restarts not exceeded with uncounted single job restarts",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
						{
							Name:                       "rj",
							JobRestarts:                []int32{2, 0},
							JobRestartsCountTowardsMax: []int32{0, 0},
						},
					},
				}).Obj(),
			inPlaceRestartAttempts: []int32{2, 2},
			// Both attempts come from RestartJobAndIgnoreMaxRestarts recreations.
			// 0 + 0 + max(0, 2 - 0 - 2) = 0 > 1 is false !
			want: false,
		},
		{
			name: "max restarts exceeded with uncounted and counted single job restarts",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
						{
							Name:                       "rj",
							JobRestarts:                []int32{2, 1},
							JobRestartsCountTowardsMax: []int32{0, 1},
						},
					},
				}).Obj(),
			inPlaceRestartAttempts: []int32{4, 4},
			// 2 uncounted and 1 counted Job recreation plus 1 in-place restart.
			// 0 + 1 + max(0, 4 - 0 - 3) = 2 > 1 is true !
			want: true,
		},
		{
			name: "max restarts exceeded with counted single job restarts sharing one attempt",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts: 1,
				}).
				SetStatus(jobset.JobSetStatus{
					ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
						{
							Name:                       "rj",
							JobRestarts:                []int32{1, 1},
							JobRestartsCountTowardsMax: []int32{1, 1},
						},
					},
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 1},
			// 2 counted Job recreations triggered before either replacement synced advance the attempt once.
			// The in-place part is clamped so it cannot offset them.
			// 0 + 2 + max(0, 1 - 0 - 2) = 2 > 1 is true !
			want: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := exceededMaxRestarts(tc.js, tc.inPlaceRestartAttempts); got != tc.want {
				t.Errorf("exceededMaxRestarts() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGetTotalNumberOfPods(t *testing.T) {
	tests := []struct {
		name    string
		js      *jobset.JobSet
		want    int
		wantErr bool
	}{
		{
			name: "valid replicated jobs",
			js: testutils.MakeJobSet("test-jobset", "default").
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-2").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-2", "default").
						Parallelism(3).
						Completions(3).Obj()).Obj()).
				Obj(),
			// 2*2 + 1*3 = 7
			want: 7,
		},
		{
			name: "invalid replicated job (completions != parallelism)",
			js: testutils.MakeJobSet("test-jobset", "default").
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(2).
						Completions(1).Obj()).Obj()).
				Obj(),
			wantErr: true,
		},
		{
			name: "invalid replicated job (nil completions)",
			js: testutils.MakeJobSet("test-jobset", "default").
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(2).Obj()).Obj()).
				Obj(),
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := getTotalNumberOfPods(tc.js)
			if (err != nil) != tc.wantErr {
				t.Errorf("getTotalNumberOfPods() error = %v, wantErr %v", err, tc.wantErr)
				return
			}
			if got != tc.want {
				t.Errorf("getTotalNumberOfPods() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAllEqual(t *testing.T) {
	tests := []struct {
		name   string
		values []int32
		want   bool
	}{
		{
			name:   "empty slice",
			values: []int32{},
			want:   false,
		},
		{
			name:   "single value",
			values: []int32{1},
			want:   true,
		},
		{
			name:   "all equal values",
			values: []int32{1, 1, 1},
			want:   true,
		},
		{
			name:   "different values",
			values: []int32{1, 2, 1},
			want:   false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := allEqual(tc.values); got != tc.want {
				t.Errorf("allEqual() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUpdateCurrentInPlaceRestartAttempt(t *testing.T) {
	tests := []struct {
		name                   string
		js                     *jobset.JobSet
		inPlaceRestartAttempts []int32
		wantStatus             *int32
		wantUpdated            bool
	}{
		{
			name: "update status",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 1},
			wantStatus:             ptr.To[int32](1),
			wantUpdated:            true,
		},
		{
			name: "no update needed",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](1),
				}).Obj(),
			inPlaceRestartAttempts: []int32{1, 1},
			wantStatus:             ptr.To[int32](1),
			wantUpdated:            false,
		},
		{
			name: "nil current attempt (all attempts 0) (JobSet synced for the first time since creation)",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: nil,
				}).Obj(),
			inPlaceRestartAttempts: []int32{0, 0},
			wantStatus:             ptr.To[int32](0),
			wantUpdated:            true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := &statusUpdateOpts{}
			updateCurrentInPlaceRestartAttempt(logr.Discard(), tc.js, tc.inPlaceRestartAttempts, opts)
			if opts.shouldUpdate != tc.wantUpdated {
				t.Errorf("updateCurrentInPlaceRestartAttempt() updated = %v, want %v", opts.shouldUpdate, tc.wantUpdated)
			}
			if diff := cmp.Diff(tc.wantStatus, tc.js.Status.CurrentInPlaceRestartAttempt); diff != "" {
				t.Errorf("updateCurrentInPlaceRestartAttempt() status mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestUpdatePreviousInPlaceRestartAttempt(t *testing.T) {
	tests := []struct {
		name                   string
		js                     *jobset.JobSet
		inPlaceRestartAttempts []int32
		wantStatus             *int32
		wantUpdated            bool
	}{
		{
			name: "update status (max - 1 > current)",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					PreviousInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			inPlaceRestartAttempts: []int32{2, 1},
			wantStatus:             ptr.To[int32](1),
			wantUpdated:            true,
		},
		{
			name: "no update needed (max - 1 == current)",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					PreviousInPlaceRestartAttempt: ptr.To[int32](1),
				}).Obj(),
			inPlaceRestartAttempts: []int32{2, 1},
			wantStatus:             ptr.To[int32](1),
			wantUpdated:            false,
		},
		{
			name: "no update needed (max - 1 < current)",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					PreviousInPlaceRestartAttempt: ptr.To[int32](1),
				}).Obj(),
			inPlaceRestartAttempts: []int32{1},
			wantStatus:             ptr.To[int32](1),
			wantUpdated:            false,
		},
		{
			name: "empty attempts",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					PreviousInPlaceRestartAttempt: nil,
				}).Obj(),
			inPlaceRestartAttempts: []int32{},
			wantStatus:             nil,
			wantUpdated:            false,
		},
		{
			name: "empty previous attempt (first restart)",
			js: testutils.MakeJobSet("test-jobset", "default").
				SetStatus(jobset.JobSetStatus{
					PreviousInPlaceRestartAttempt: nil,
				}).Obj(),
			inPlaceRestartAttempts: []int32{0, 1},
			wantStatus:             ptr.To[int32](0),
			wantUpdated:            true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := &statusUpdateOpts{}
			updatePreviousInPlaceRestartAttempt(logr.Discard(), tc.js, tc.inPlaceRestartAttempts, opts)
			if opts.shouldUpdate != tc.wantUpdated {
				t.Errorf("updatePreviousInPlaceRestartAttempt() updated = %v, want %v", opts.shouldUpdate, tc.wantUpdated)
			}
			if diff := cmp.Diff(tc.wantStatus, tc.js.Status.PreviousInPlaceRestartAttempt); diff != "" {
				t.Errorf("updatePreviousInPlaceRestartAttempt() status mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestGetAssociatedPods(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add corev1 to scheme: %v", err)
	}
	if err := jobset.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add jobset to scheme: %v", err)
	}

	js := testutils.MakeJobSet("test-jobset", "default").Obj()

	tests := []struct {
		name string
		pods []corev1.Pod
		want []string
	}{
		{
			name: "pods associated with jobset",
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: js.Name}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: js.Name}).Obj(),
			},
			want: []string{"pod-1", "pod-2"},
		},
		{
			name: "some pods not associated with jobset",
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: js.Name}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "other-jobset"}).Obj(),
				testutils.MakePod("pod-3", "default").Obj(),
			},
			want: []string{"pod-1"},
		},
		{
			name: "no pods",
			pods: []corev1.Pod{},
			want: []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithIndex(&corev1.Pod{}, constants.PodsIndexByJobSetKey, func(obj client.Object) []string {
					pod := obj.(*corev1.Pod)
					jobSetName, ok := pod.Labels[jobset.JobSetNameKey]
					if !ok {
						return nil
					}
					namespacedJobSetName := fmt.Sprintf("%s/%s", pod.Namespace, jobSetName)
					return []string{namespacedJobSetName}
				}).
				WithLists(&corev1.PodList{Items: tc.pods}).
				Build()

			r := &JobSetReconciler{Client: fakeClient}
			gotPods, err := r.getAssociatedPods(ctx, js)
			if err != nil {
				t.Errorf("getAssociatedPods() error = %v", err)
				return
			}

			gotNames := []string{}
			for _, pod := range gotPods.Items {
				gotNames = append(gotNames, pod.Name)
			}

			if diff := cmp.Diff(tc.want, gotNames, cmpopts.SortSlices(func(a, b string) bool { return a < b })); diff != "" {
				t.Errorf("getAssociatedPods() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReconcileInPlaceRestart(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add corev1 to scheme: %v", err)
	}
	if err := jobset.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add jobset to scheme: %v", err)
	}

	now := metav1.Now()
	terminatingOldPod := testutils.MakePod("pod-term", "default").
		Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
		Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj()
	terminatingOldPod.DeletionTimestamp = &now
	terminatingOldPod.Finalizers = []string{"jobset.sigs.k8s.io/test"}

	recreatedJobSet := testutils.MakeJobSet("test-jobset", "default").
		FailurePolicy(&jobset.FailurePolicy{
			MaxRestarts:     3,
			RestartStrategy: jobset.InPlaceRestart,
		}).
		ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
			Replicas(2).
			Job(testutils.MakeJobTemplate("job-1", "default").
				Parallelism(1).
				Completions(1).Obj()).Obj()).
		SetStatus(jobset.JobSetStatus{
			CurrentInPlaceRestartAttempt: ptr.To[int32](0),
		}).Obj()
	recreatedJobSet.UID = "new-uid"

	tests := []struct {
		name             string
		js               *jobset.JobSet
		ownedJobs        *childJobs
		pods             []corev1.Pod
		wantStatus       jobset.JobSetStatus
		wantShouldUpdate bool
		wantFailed       bool
	}{
		{
			name: "JobSet failed because a container exceeded max restarts",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     1,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					SetStatus(corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{RestartCount: 2},
						},
					}).Obj(),
			},
			wantFailed:       true,
			wantShouldUpdate: true,
		},
		{
			name: "JobSet failed because a Pod in-place restart attempt exceeded max restarts",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     1,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "2"}).
					Obj(),
			},
			wantFailed:       true,
			wantShouldUpdate: true,
		},
		{
			name: "Current in-place restart attempt was updated because all Pods are in sync (Pod synced for the first time ever)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Current in-place restart attempt was updated because all Pods are in sync (Pod just finished syncing after the first restart)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
					PreviousInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](1),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "No need to fail JobSet or update status (JobSet just got created and is waiting for Pods to become in sync)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods:             []corev1.Pod{},
			wantStatus:       jobset.JobSetStatus{},
			wantShouldUpdate: false,
		},
		{
			name: "No need to fail JobSet or update status (JobSet just got created and is waiting for Pods to become in sync)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Obj(), // No annotation
			},
			wantStatus:       jobset.JobSetStatus{},
			wantShouldUpdate: false,
		},
		{
			name: "No need to fail JobSet or update status (JobSet just got created and is waiting for Pods to become in sync)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Obj(), // No annotation
			},
			wantStatus:       jobset.JobSetStatus{},
			wantShouldUpdate: false,
		},
		{
			name: "No need to fail JobSet or update status (JobSet just got created and is waiting for Pods to become in sync)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Obj(),
			},
			wantStatus:       jobset.JobSetStatus{},
			wantShouldUpdate: false,
		},
		{
			name: "Updated previous in-place restart attempt because all Pods were in sync but one of them just restarted",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Updated previous in-place restart attempt because all Pods were in sync but one of them just restarted",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt:  ptr.To[int32](1),
					PreviousInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "2"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](1),
				PreviousInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Early PodSucceeded and sibling in-place restart lifts barrier (2 pods)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Early PodSucceeded with 2 active Pods out of sync sets PreviousInPlaceRestartAttempt (3 pods)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(3).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-3", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Early PodSucceeded lifts barrier once remaining 2 active Pods reach attempt 1 (3 pods)",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(3).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
					PreviousInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				testutils.MakePod("pod-3", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](1),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "All Pods Succeeded is a clean no-op",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: false,
		},
		{
			name: "Terminating Pod is skipped so active Pods lift barrier",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				terminatingOldPod,
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{jobset.JobSetNameKey: "test-jobset"}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Stale prior-restart PodSucceeded Pod does not decrement expected active pods or prematurely lift barrier",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					Restarts:                     1,
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-stale-succeeded", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:  "test-jobset",
						constants.RestartsKey: "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:  "test-jobset",
						constants.RestartsKey: "1",
					}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				Restarts:                      1,
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Per-Job RestartJob skips stale JobRestartAttemptKey Pod while counting current completed sibling Pod",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
					ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
						{
							Name:        "rj-1",
							JobRestarts: []int32{0, 1},
						},
					},
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-0-succeeded", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:           "test-jobset",
						jobset.ReplicatedJobNameKey:    "rj-1",
						jobset.JobIndexKey:             "0",
						constants.JobRestartAttemptKey: "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-1-stale", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:           "test-jobset",
						jobset.ReplicatedJobNameKey:    "rj-1",
						jobset.JobIndexKey:             "1",
						constants.JobRestartAttemptKey: "0",
					}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-1-recreated", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:           "test-jobset",
						jobset.ReplicatedJobNameKey:    "rj-1",
						jobset.JobIndexKey:             "1",
						constants.JobRestartAttemptKey: "1",
					}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
				ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
					{
						Name:        "rj-1",
						JobRestarts: []int32{0, 1},
					},
				},
			},
			wantShouldUpdate: true,
		},
		{
			name: "Stale out-of-bounds completion-index PodSucceeded Pod is skipped and does not prematurely lift barrier",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-oob-succeeded", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "2",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-0", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Deleted same-name JobSet PodSucceeded Pod with mismatched UID is ignored and does not prematurely lift barrier",
			js:   recreatedJobSet,
			pods: []corev1.Pod{
				testutils.MakePod("pod-old-uid-succeeded", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey: "test-jobset",
						jobset.JobSetUIDKey:  "old-uid",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "0"}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey: "test-jobset",
						jobset.JobSetUIDKey:  "new-uid",
					}).
					Annotations(map[string]string{jobset.InPlaceRestartAttemptKey: "1"}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Duplicate PodSucceeded Pods at index 0 with missing index 2 keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(3).
						Completions(3).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-0-a", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-0-b", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Duplicate active Pods at index 0 with missing index 1 keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-0-a", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-0-b", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Duplicate active Pods at index 0 with conflicting attempts keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-0-old", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-0-new", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Duplicate active Pod at index 0 with missing annotation keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-0-ready", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-0-unready", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
					}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Overlapping CompletedIndexes and duplicate active Pod at index 0 with missing index 2 keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(3).
						Completions(3).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					makeTestOwnedJob(batchv1.IndexedCompletion, 3, 1, "0"),
				},
			},
			pods: []corev1.Pod{
				testutils.MakePod("pod-0-dup-active", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "PodGC-deleted PodSucceeded Pod covered via Job CompletedIndexes lifts barrier",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(3).
						Completions(3).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					makeTestOwnedJob(batchv1.IndexedCompletion, 3, 1, "0"),
				},
			},
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "2",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "PodGC-deleted PodSucceeded Pod on NonIndexed Job covered via Job Status.Succeeded lifts barrier",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.NonIndexedCompletion).
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					makeTestOwnedJob(batchv1.NonIndexedCompletion, 2, 1, ""),
				},
			},
			pods: []corev1.Pod{
				testutils.MakePod("pod-active", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Lagging Job status still lifts barrier via observed PodSucceeded Pod",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(3).
						Completions(3).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					makeTestOwnedJob(batchv1.IndexedCompletion, 3, 0, ""),
				},
			},
			pods: []corev1.Pod{
				testutils.MakePod("pod-0", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-2", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "2",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Previous replaced Job CompletedIndexes is ignored and keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					Restarts:                     1,
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			ownedJobs: &childJobs{
				previous: []*batchv1.Job{
					makeTestOwnedJob(batchv1.IndexedCompletion, 2, 1, "0"),
				},
				active: []*batchv1.Job{
					makeTestOwnedJob(batchv1.IndexedCompletion, 2, 0, ""),
				},
			},
			pods: []corev1.Pod{
				testutils.MakePod("pod-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
						constants.RestartsKey:       "1",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				Restarts:                      1,
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Multi-replica same completion index across different Jobs uses distinct slots",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-job0-idx0", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-job1-idx0", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "1",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Malformed completion-index Pod is rejected by isCurrentPod",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(1).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(2).
						Completions(2).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-0", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-bad-index", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "bad",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "Early-completed child Job via SuccessPolicy counts all its slots and lifts barrier for sibling Job",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.IndexedCompletion).
						Parallelism(3).
						Completions(3).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			ownedJobs: &childJobs{
				successful: []*batchv1.Job{
					makeTestOwnedJobAtIndex("0", batchv1.IndexedCompletion, 3, 1, "0", true),
				},
				active: []*batchv1.Job{
					makeTestOwnedJobAtIndex("1", batchv1.IndexedCompletion, 3, 0, "", false),
				},
			},
			pods: []corev1.Pod{
				testutils.MakePod("pod-job0-lingering", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "0",
					}).Obj(),
				testutils.MakePod("pod-job1-0", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "1",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "0",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-job1-1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "1",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "1",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
				testutils.MakePod("pod-job1-2", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "1",
					}).
					Annotations(map[string]string{
						batchv1.JobCompletionIndexAnnotation: "2",
						jobset.InPlaceRestartAttemptKey:      "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt: ptr.To[int32](1),
			},
			wantShouldUpdate: true,
		},
		{
			name: "NonIndexed duplicate active Pods in one Job with missing sibling Job keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.NonIndexedCompletion).
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-job0-a", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "1",
					}).Obj(),
				testutils.MakePod("pod-job0-b", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "NonIndexed duplicate active Pod with missing annotation keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(2).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.NonIndexedCompletion).
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-job0-ready", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "1",
					}).Obj(),
				testutils.MakePod("pod-job0-unready", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).Obj(),
				testutils.MakePod("pod-job1", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "1",
					}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
		{
			name: "NonIndexed duplicate PodSucceeded Pods in one Job with missing sibling Job keeps barrier closed",
			js: testutils.MakeJobSet("test-jobset", "default").
				FailurePolicy(&jobset.FailurePolicy{
					MaxRestarts:     3,
					RestartStrategy: jobset.InPlaceRestart,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob("rj-1").
					Replicas(3).
					Job(testutils.MakeJobTemplate("job-1", "default").
						CompletionMode(batchv1.NonIndexedCompletion).
						Parallelism(1).
						Completions(1).Obj()).Obj()).
				SetStatus(jobset.JobSetStatus{
					CurrentInPlaceRestartAttempt: ptr.To[int32](0),
				}).Obj(),
			pods: []corev1.Pod{
				testutils.MakePod("pod-job0-a", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "0",
					}).Obj(),
				testutils.MakePod("pod-job0-b", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "0",
					}).
					SetStatus(corev1.PodStatus{Phase: corev1.PodSucceeded}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "0",
					}).Obj(),
				testutils.MakePod("pod-job2", "default").
					Labels(map[string]string{
						jobset.JobSetNameKey:        "test-jobset",
						jobset.ReplicatedJobNameKey: "rj-1",
						jobset.JobIndexKey:          "2",
					}).
					Annotations(map[string]string{
						jobset.InPlaceRestartAttemptKey: "1",
					}).Obj(),
			},
			wantStatus: jobset.JobSetStatus{
				CurrentInPlaceRestartAttempt:  ptr.To[int32](0),
				PreviousInPlaceRestartAttempt: ptr.To[int32](0),
			},
			wantShouldUpdate: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithIndex(&corev1.Pod{}, constants.PodsIndexByJobSetKey, func(obj client.Object) []string {
					pod := obj.(*corev1.Pod)
					jobSetName, ok := pod.Labels[jobset.JobSetNameKey]
					if !ok {
						return nil
					}
					namespacedJobSetName := fmt.Sprintf("%s/%s", pod.Namespace, jobSetName)
					return []string{namespacedJobSetName}
				}).
				WithLists(&corev1.PodList{Items: tc.pods}).
				Build()

			r := &JobSetReconciler{Client: fakeClient}
			updateStatusOpts := &statusUpdateOpts{}

			// Use a logger that doesn't print to stdout
			ctx = ctrl.LoggerInto(ctx, logr.Discard())

			err := r.reconcileInPlaceRestart(ctx, tc.js, tc.ownedJobs, updateStatusOpts)
			if err != nil {
				t.Errorf("reconcileInPlaceRestart() error = %v", err)
				return
			}

			if updateStatusOpts.shouldUpdate != tc.wantShouldUpdate {
				t.Errorf("reconcileInPlaceRestart() updated = %v, want %v", updateStatusOpts.shouldUpdate, tc.wantShouldUpdate)
			}

			if tc.wantFailed {
				if !checkCondition(tc.js.Status.Conditions, jobset.JobSetFailed, metav1.ConditionTrue) {
					t.Errorf("reconcileInPlaceRestart() expected JobSetFailed condition")
				}
			} else {
				if diff := cmp.Diff(tc.wantStatus, tc.js.Status, cmpopts.IgnoreFields(jobset.JobSetStatus{}, "Conditions")); diff != "" {
					t.Errorf("reconcileInPlaceRestart() status mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func makeTestOwnedJob(mode batchv1.CompletionMode, completions, succeeded int32, completedIndexes string) *batchv1.Job {
	return makeTestOwnedJobAtIndex("0", mode, completions, succeeded, completedIndexes, false)
}

func makeTestOwnedJobAtIndex(jobIdx string, mode batchv1.CompletionMode, completions, succeeded int32, completedIndexes string, complete bool) *batchv1.Job {
	job := testutils.MakeJob("test-jobset-rj-1-"+jobIdx, "default").
		JobLabels(map[string]string{
			jobset.ReplicatedJobNameKey: "rj-1",
			jobset.JobIndexKey:          jobIdx,
		}).
		Parallelism(completions).
		Completions(completions).
		Succeeded(succeeded).
		Obj()
	job.Spec.CompletionMode = ptr.To(mode)
	job.Status.CompletedIndexes = completedIndexes
	if complete {
		job.Status.Conditions = []batchv1.JobCondition{{
			Type:   batchv1.JobComplete,
			Status: corev1.ConditionTrue,
		}}
	}
	return job
}

func checkCondition(conditions []metav1.Condition, t jobset.JobSetConditionType, status metav1.ConditionStatus) bool {
	for _, c := range conditions {
		if c.Type == string(t) && c.Status == status {
			return true
		}
	}
	return false
}
