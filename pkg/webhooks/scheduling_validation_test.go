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

package webhooks

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	schedulingv1alpha3 "k8s.io/api/scheduling/v1alpha3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/features"
)

func TestSchedulingRejectsTooManyPodGroupTemplates(t *testing.T) {
	features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, true)
	webhook := &jobSetWebhook{client: fake.NewFakeClient()}
	ctx := context.Background()

	// job: {} compiles one PodGroupTemplate per replica. The upstream Workload
	// API caps a Workload at 8 templates, so replicas > 8 must be rejected at
	// admission rather than failing Workload creation as Invalid on every
	// reconcile (which would create no Jobs).
	for _, tc := range []struct {
		name     string
		replicas int32
		wantErr  bool
	}{
		{name: "at the limit", replicas: 8},
		{name: "over the limit", replicas: 16, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js := &jobset.JobSet{ObjectMeta: metav1.ObjectMeta{Name: "too-many"}}
			js.Spec.ReplicatedJobs = []jobset.ReplicatedJob{{
				Name: "workers", GroupName: "default", Replicas: tc.replicas,
				Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: *TestPodTemplate.DeepCopy()}},
			}}
			js.Spec.Scheduling = &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"workers"}, Job: &jobset.JobScheduling{}},
				},
			}
			require.NoError(t, webhook.Default(ctx, js))

			_, err := webhook.ValidateCreate(ctx, js)
			if !tc.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, apierrors.IsInvalid(err))
			assert.Contains(t, err.Error(), "spec.scheduling: Too many: 16: must have at most 8 items")
		})
	}
}

func TestSchedulingRejectsTotalPodCountOverflow(t *testing.T) {
	features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, true)
	webhook := &jobSetWebhook{client: fake.NewFakeClient()}
	ctx := context.Background()

	// A top-level gang PodGroup's minCount is the sum of every ReplicatedJob's
	// pod count. Each per-RJ product is <= MaxInt32 (so the per-RJ check passes),
	// but their sum overflows int32 and must be rejected rather than saturated.
	makeJS := func(name string, perRJParallelism int32, rjCount int) *jobset.JobSet {
		js := &jobset.JobSet{ObjectMeta: metav1.ObjectMeta{Name: name}}
		for i := 0; i < rjCount; i++ {
			js.Spec.ReplicatedJobs = append(js.Spec.ReplicatedJobs, jobset.ReplicatedJob{
				Name: fmt.Sprintf("rj-%d", i), GroupName: "default", Replicas: 1,
				Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To(perRJParallelism), Template: *TestPodTemplate.DeepCopy()}},
			})
		}
		js.Spec.Scheduling = &jobset.JobSetScheduling{} // defaulted top-level gang
		return js
	}

	t.Run("total within int32 is accepted", func(t *testing.T) {
		js := makeJS("total-ok", 1000, 2)
		require.NoError(t, webhook.Default(ctx, js))
		_, err := webhook.ValidateCreate(ctx, js)
		require.NoError(t, err)
	})

	t.Run("total exceeding int32 is rejected", func(t *testing.T) {
		js := makeJS("total-overflow", math.MaxInt32, 2)
		require.NoError(t, webhook.Default(ctx, js))
		_, err := webhook.ValidateCreate(ctx, js)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err))
		assert.Contains(t, err.Error(), "total represented pod count across all replicatedJobs must not exceed")
	})
}

func TestSchedulingWithSequencedStartup(t *testing.T) {
	features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, true)
	webhook := &jobSetWebhook{client: fake.NewFakeClient()}
	ctx := context.Background()

	for _, startup := range []string{"AnyOrder", "DependsOn", "InOrder", "empty DependsOn"} {
		for _, tc := range []struct {
			name       string
			scheduling *jobset.JobSetScheduling
		}{
			{name: "no scheduling"},
			{name: "default top-level gang", scheduling: &jobset.JobSetScheduling{}},
			{
				name: "top-level Basic",
				scheduling: &jobset.JobSetScheduling{
					SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
						Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
					},
				},
			},
			{
				name: "top-level Gang without minGroupCount",
				scheduling: &jobset.JobSetScheduling{
					SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
						Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
					},
				},
			},
			{
				name: "top-level Gang with minGroupCount",
				scheduling: &jobset.JobSetScheduling{
					SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
						Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
					},
				},
			},
			{
				name: "explicit per-RJ gangs",
				scheduling: &jobset.JobSetScheduling{
					ReplicatedJobs: []jobset.ReplicatedJobScheduling{
						{TargetReplicatedJobs: []string{"driver"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
					},
				},
			},
		} {
			t.Run(startup+"/"+tc.name, func(t *testing.T) {
				js := &jobset.JobSet{ObjectMeta: metav1.ObjectMeta{Name: "sequenced"}}
				for _, name := range []string{"driver", "workers"} {
					js.Spec.ReplicatedJobs = append(js.Spec.ReplicatedJobs, jobset.ReplicatedJob{
						Name: name, GroupName: "default", Replicas: 1,
						Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: *TestPodTemplate.DeepCopy()}},
					})
				}
				switch startup {
				case "DependsOn":
					js.Spec.ReplicatedJobs[1].DependsOn = []jobset.DependsOn{{Name: "driver", Status: jobset.DependencyReady}}
				case "InOrder":
					js.Spec.StartupPolicy = &jobset.StartupPolicy{StartupPolicyOrder: jobset.InOrder}
				case "empty DependsOn":
					js.Spec.ReplicatedJobs[1].DependsOn = []jobset.DependsOn{}
				}
				require.NoError(t, webhook.Default(ctx, js))
				old := js.DeepCopy()
				old.Spec.Suspend = ptr.To(true)
				old.Status.Conditions = []metav1.Condition{{Type: string(jobset.JobSetSuspended), Status: metav1.ConditionTrue}}

				js.Spec.Scheduling = tc.scheduling.DeepCopy()
				require.NoError(t, webhook.Default(ctx, js))
				if tc.name == "default top-level gang" {
					// Empty spec.scheduling defaults to a top-level gang policy
					// regardless of startup order; the CEL rule (not defaulting)
					// then rejects the combination with sequenced startup.
					require.NotNil(t, js.Spec.Scheduling.SchedulingPolicy)
					assert.NotNil(t, js.Spec.Scheduling.SchedulingPolicy.Gang, "empty scheduling must default to a top-level gang policy")
				}
				_, createErr := webhook.ValidateCreate(ctx, js)
				js.Spec.Suspend = ptr.To(true)
				_, updateErr := webhook.ValidateUpdate(ctx, old, js)
				// The webhook must accept all of these configurations. Rejecting
				// top-level scheduling combined with sequenced startup is enforced by
				// CEL on the CRD (see the scheduling integration tests), not here, so
				// the webhook must not re-introduce that duplicate validation.
				for _, err := range []error{createErr, updateErr} {
					require.NoError(t, err)
				}
			})
		}
	}
}

func TestSchedulingRejectsZeroPodTemplatesAndZeroReplicaPerJob(t *testing.T) {
	features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, true)
	webhook := &jobSetWebhook{client: fake.NewFakeClient()}
	ctx := context.Background()

	makeRJob := func(name string, replicas int32, parallelism, completions *int32) jobset.ReplicatedJob {
		return jobset.ReplicatedJob{
			Name:      name,
			GroupName: "default",
			Replicas:  replicas,
			Template: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Parallelism: parallelism,
					Completions: completions,
					Template:    *TestPodTemplate.DeepCopy(),
				},
			},
		}
	}

	basicCompositePolicy := &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
		Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
	}
	basicLeafPolicy := &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{
		Basic: &schedulingv1alpha3.WorkloadPodGroupBasicSchedulingPolicy{},
	}

	tests := []struct {
		name            string
		rjobs           []jobset.ReplicatedJob
		scheduling      *jobset.JobSetScheduling
		wantErrContains string
	}{
		{
			name:            "top-level gang with zero replicas is rejected",
			rjobs:           []jobset.ReplicatedJob{makeRJob("workers", 0, ptr.To[int32](2), nil)},
			scheduling:      &jobset.JobSetScheduling{},
			wantErrContains: "must represent at least 1 pod for gang scheduling",
		},
		{
			name:            "top-level gang with zero parallelism is rejected",
			rjobs:           []jobset.ReplicatedJob{makeRJob("workers", 1, ptr.To[int32](0), nil)},
			scheduling:      &jobset.JobSetScheduling{},
			wantErrContains: "must represent at least 1 pod for gang scheduling",
		},
		{
			name:            "top-level gang with zero completions is rejected",
			rjobs:           []jobset.ReplicatedJob{makeRJob("workers", 1, ptr.To[int32](2), ptr.To[int32](0))},
			scheduling:      &jobset.JobSetScheduling{},
			wantErrContains: "must represent at least 1 pod for gang scheduling",
		},
		{
			name: "top-level basic with zero replicas is allowed",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("workers", 0, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				SchedulingPolicy: basicCompositePolicy,
			},
		},
		{
			name: "top-level gang with mixed zero and positive replicas is allowed",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("optional", 0, ptr.To[int32](2), nil),
				makeRJob("workers", 1, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{},
		},
		{
			name: "per-RJ gang with zero replicas is rejected",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("driver", 1, ptr.To[int32](1), nil),
				makeRJob("workers", 0, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"driver"}},
					{TargetReplicatedJobs: []string{"workers"}},
				},
			},
			wantErrContains: "spec.scheduling.replicatedJobs[1]",
		},
		{
			name: "per-RJ basic with zero replicas is allowed",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("workers", 0, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: basicCompositePolicy},
				},
			},
		},
		{
			name: "grouped gang with mixed zero and positive replicas is allowed",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("optional", 0, ptr.To[int32](2), nil),
				makeRJob("workers", 1, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"optional", "workers"}},
				},
			},
		},
		{
			name: "per-Job scheduling with zero replicas is rejected",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("workers", 0, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"workers"}, Job: &jobset.JobScheduling{}},
				},
			},
			wantErrContains: "spec.scheduling.replicatedJobs[0].job",
		},
		{
			name: "per-Job basic scheduling with zero replicas is rejected",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("driver", 1, ptr.To[int32](1), nil),
				makeRJob("workers", 0, ptr.To[int32](2), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"driver"}, SchedulingPolicy: basicCompositePolicy},
					{TargetReplicatedJobs: []string{"workers"}, Job: &jobset.JobScheduling{SchedulingPolicy: basicLeafPolicy}},
				},
			},
			wantErrContains: "spec.scheduling.replicatedJobs[1].job",
		},
		{
			name: "per-Job gang scheduling with zero parallelism is rejected",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("workers", 2, ptr.To[int32](0), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"workers"}, Job: &jobset.JobScheduling{}},
				},
			},
			wantErrContains: "spec.scheduling.replicatedJobs[0].job",
		},
		{
			name: "per-Job basic scheduling with zero parallelism and positive replicas is allowed",
			rjobs: []jobset.ReplicatedJob{
				makeRJob("workers", 1, ptr.To[int32](0), nil),
			},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"workers"}, Job: &jobset.JobScheduling{SchedulingPolicy: basicLeafPolicy}},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			js := &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{Name: "zero-pods"},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: tc.rjobs,
					Scheduling:     tc.scheduling.DeepCopy(),
				},
			}
			require.NoError(t, webhook.Default(ctx, js))

			// Exercise both create and suspended update (adding spec.scheduling).
			old := js.DeepCopy()
			old.Spec.Scheduling = nil
			old.Spec.Suspend = ptr.To(true)
			old.Status.Conditions = []metav1.Condition{{
				Type:   string(jobset.JobSetSuspended),
				Status: metav1.ConditionTrue,
			}}

			_, createErr := webhook.ValidateCreate(ctx, js)
			updated := js.DeepCopy()
			updated.Spec.Suspend = ptr.To(true)
			_, updateErr := webhook.ValidateUpdate(ctx, old, updated)

			for _, err := range []error{createErr, updateErr} {
				if tc.wantErrContains == "" {
					require.NoError(t, err)
					continue
				}
				require.Error(t, err)
				assert.True(t, apierrors.IsInvalid(err))
				assert.Contains(t, err.Error(), tc.wantErrContains)
			}
		})
	}
}
