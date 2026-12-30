/*
Copyright The Kubernetes Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at
    htcp://www.apache.org/licenses/LICENSE-2.0
Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2/ktesting"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	schedulingv1beta1 "k8s.io/api/scheduling/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
	"sigs.k8s.io/jobset/pkg/features"
	testutils "sigs.k8s.io/jobset/pkg/util/testing"
)

func TestIsJobFinished(t *testing.T) {
	tests := []struct {
		name              string
		conditions        []batchv1.JobCondition
		finished          bool
		wantConditionType batchv1.JobConditionType
	}{
		{
			name: "succeeded",
			conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				},
			},
			finished:          true,
			wantConditionType: batchv1.JobComplete,
		},
		{
			name: "failed",
			conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
				},
			},
			finished:          true,
			wantConditionType: batchv1.JobFailed,
		},
		{
			name: "active",
			conditions: []batchv1.JobCondition{
				{
					Type:   "",
					Status: corev1.ConditionTrue,
				},
			},
			finished:          false,
			wantConditionType: "",
		},
		{
			name: "suspended",
			conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobSuspended,
					Status: corev1.ConditionTrue,
				},
			},
			finished:          false,
			wantConditionType: "",
		},
		{
			name: "failure target",
			conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobFailureTarget,
					Status: corev1.ConditionTrue,
				},
			},
			finished:          false,
			wantConditionType: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			finished, conditionType := JobFinished(&batchv1.Job{
				Status: batchv1.JobStatus{
					Conditions: tc.conditions,
				},
			})
			if diff := cmp.Diff(tc.finished, finished); diff != "" {
				t.Errorf("unexpected finished value (+got/-want): %s", diff)
			}
			if diff := cmp.Diff(tc.wantConditionType, conditionType); diff != "" {
				t.Errorf("unexpected condition type (+got/-want): %s", diff)
			}
		})
	}
}

func TestConstructJobsFromTemplate(t *testing.T) {
	var (
		jobSetName        = "test-jobset"
		replicatedJobName = "replicated-job"
		jobName           = "test-job"
		ns                = "default"
		jobAnnotations    = map[string]string{
			"job-annotation-key1": "job-annotation-value1",
			"job-annotation-key2": "job-annotation-value2",
		}
		jobLabels = map[string]string{
			"job-label-key1": "job-label-value1",
			"job-label-key2": "job-label-value2",
		}
		podAnnotations = map[string]string{
			"pod-annotation-key1": "pod-annotation-value1",
			"pod-annotation-key2": "pod-annotation-value2",
		}
		podLabels = map[string]string{
			"pod-label-key1": "pod-label-value1",
			"pod-label-key2": "pod-label-value2",
		}
		topologyDomain      = "test-topology-domain"
		coordinatorKeyValue = map[string]string{
			jobset.CoordinatorKey: fmt.Sprintf("%s-%s-%d-%d.%s", jobSetName, replicatedJobName, 0, 0, jobSetName),
		}
	)

	tests := []struct {
		name                             string
		restartJobEnabled                bool
		executionAttemptsTrackingEnabled bool
		js                               *jobset.JobSet
		ownedJobs                        *childJobs
		want                             []*batchv1.Job
	}{
		{
			name:              "no jobs created",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					testutils.MakeJob("test-jobset-replicated-job-0", ns).Obj(),
				},
			},
		},
		{
			name:              "all jobs created",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					GroupName("default").
					Replicas(2).
					Obj()).Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          2,
					jobIdx:            0}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "all jobs/pods created with labels and annotations",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).
						SetLabels(jobLabels).
						SetPodLabels(podLabels).
						SetAnnotations(jobAnnotations).
						SetPodAnnotations(podAnnotations).
						Obj()).
					GroupName("default").
					Replicas(2).
					Obj()).Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					jobLabels:         jobLabels,
					jobAnnotations:    jobAnnotations,
					podLabels:         podLabels,
					podAnnotations:    podAnnotations,
					replicas:          2,
					jobIdx:            0}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					jobLabels:         jobLabels,
					jobAnnotations:    jobAnnotations,
					podLabels:         podLabels,
					podAnnotations:    podAnnotations,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "one job created, one job not created (already active)",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					testutils.MakeJob("test-jobset-replicated-job-0", ns).Obj(),
				},
			},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "one job created, one job not created (already succeeded)",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).Obj(),
			ownedJobs: &childJobs{
				successful: []*batchv1.Job{
					testutils.MakeJob("test-jobset-replicated-job-0", ns).Obj(),
				},
			},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "one job created, one job not created (already failed)",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).Obj(),
			ownedJobs: &childJobs{
				failed: []*batchv1.Job{
					testutils.MakeJob("test-jobset-replicated-job-0", ns).Obj(),
				},
			},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "one job created, one job not created (marked for deletion)",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).Obj(),
			ownedJobs: &childJobs{
				previous: []*batchv1.Job{
					testutils.MakeJob("test-jobset-replicated-job-0", ns).Obj(),
				},
			},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name: "job creation blocked until all previous jobs no longer exist",
			js: testutils.MakeJobSet(jobSetName, ns).
				FailurePolicy(&jobset.FailurePolicy{
					RestartStrategy: jobset.BlockingRecreate,
				}).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					Obj()).Obj(),
			ownedJobs: &childJobs{
				previous: []*batchv1.Job{
					testutils.MakeJob("test-jobset-replicated-job-0", ns).Obj(),
				},
			},
			want: nil,
		},
		{
			name:              "multiple replicated jobs",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-A").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-B").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{
				active: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-B",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-B-0",
						ns:                ns,
						replicas:          2,
						jobIdx:            0}).
						Suspend(false).Obj(),
				},
			},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: "replicated-job-A",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-A-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: "replicated-job-B",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-B-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "exclusive placement for a ReplicatedJob",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				// Replicated Job A has exclusive placement annotation.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-A").
					Job(testutils.MakeJobTemplate(jobName, ns).
						SetAnnotations(map[string]string{jobset.ExclusiveKey: topologyDomain}).
						Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				// Replicated Job B has no exclusive placement annotation.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-B").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName + "-A",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-A-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0,
					topology:          topologyDomain}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName + "-B",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-B-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "exclusive placement using nodeSelectorStrategy for a ReplicatedJob",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				// Replicated Job A has exclusive placement annotation.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-A").
					Job(testutils.MakeJobTemplate(jobName, ns).
						SetAnnotations(map[string]string{
							jobset.ExclusiveKey:            topologyDomain,
							jobset.NodeSelectorStrategyKey: "true",
							jobset.GroupNameKey:            "default",
						}).
						Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				// Replicated Job B has no exclusive placement annotation.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-B").
					Job(testutils.MakeJobTemplate(jobName, ns).
						SetAnnotations(map[string]string{
							jobset.GroupNameKey: "default",
						}).
						Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:           jobSetName,
					replicatedJobName:    replicatedJobName + "-A",
					groupName:            "default",
					jobName:              "test-jobset-replicated-job-A-0",
					ns:                   ns,
					replicas:             1,
					jobIdx:               0,
					topology:             topologyDomain,
					nodeSelectorStrategy: true}).
					Suspend(false).
					NodeSelector(map[string]string{
						jobset.NamespacedJobKey: namespacedJobName(ns, "test-jobset-replicated-job-A-0"),
					}).
					Tolerations([]corev1.Toleration{
						{
							Key:      jobset.NoScheduleTaintKey,
							Operator: corev1.TolerationOpExists,
							Effect:   corev1.TaintEffectNoSchedule,
						},
					}).
					Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName + "-B",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-B-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "exclusive placement for entire JobSet",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				SetAnnotations(map[string]string{jobset.ExclusiveKey: topologyDomain}).
				// Replicated Job A has.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-A").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				// Replicated Job B.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-B").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName + "-A",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-A-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0,
					topology:          topologyDomain}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName + "-B",
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-B-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0,
					topology:          topologyDomain}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "exclusive placement using nodeSelectorStrategy for entire JobSet",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				SetAnnotations(map[string]string{
					jobset.ExclusiveKey:            topologyDomain,
					jobset.NodeSelectorStrategyKey: "true",
				}).
				// Replicated Job A has.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-A").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					//					GroupName("default").
					Obj()).
				// Replicated Job B.
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName + "-B").
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					//					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:           jobSetName,
					replicatedJobName:    replicatedJobName + "-A",
					jobName:              "test-jobset-replicated-job-A-0",
					ns:                   ns,
					replicas:             1,
					jobIdx:               0,
					topology:             topologyDomain,
					nodeSelectorStrategy: true}).
					Suspend(false).
					NodeSelector(map[string]string{
						jobset.NamespacedJobKey: namespacedJobName(ns, "test-jobset-replicated-job-A-0"),
					}).
					Tolerations([]corev1.Toleration{
						{
							Key:      jobset.NoScheduleTaintKey,
							Operator: corev1.TolerationOpExists,
							Effect:   corev1.TaintEffectNoSchedule,
						},
					}).
					Obj(),
				makeJob(&makeJobArgs{
					jobSetName:           jobSetName,
					replicatedJobName:    replicatedJobName + "-B",
					jobName:              "test-jobset-replicated-job-B-0",
					ns:                   ns,
					replicas:             1,
					jobIdx:               0,
					topology:             topologyDomain,
					nodeSelectorStrategy: true}).
					Suspend(false).
					NodeSelector(map[string]string{
						jobset.NamespacedJobKey: namespacedJobName(ns, "test-jobset-replicated-job-B-0"),
					}).
					Tolerations([]corev1.Toleration{
						{
							Key:      jobset.NoScheduleTaintKey,
							Operator: corev1.TolerationOpExists,
							Effect:   corev1.TaintEffectNoSchedule,
						},
					}).
					Obj(),
			},
		},
		{
			name:              "pod dns hostnames enabled",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).
					Subdomain(jobSetName).Obj(),
			},
		},
		{
			name:              "suspend job set",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				Suspend(true).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(true).
					Subdomain(jobSetName).Obj(),
			},
		},
		{
			name:              "resume job set",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				Suspend(false).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).
					Subdomain(jobSetName).Obj(),
			},
		},
		{
			name:                             "resume job set with >0 ExecutionAttempts",
			restartJobEnabled:                true,
			executionAttemptsTrackingEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				Suspend(false).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				SetExecutionAttempts(1).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0,
					executionAttempts: 1}).
					Suspend(false).
					Subdomain(jobSetName).Obj(),
			},
		},
		{
			name:              "node selector exclusive placement strategy enabled",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).
						SetAnnotations(map[string]string{
							jobset.ExclusiveKey:            topologyDomain,
							jobset.NodeSelectorStrategyKey: "true",
						}).
						Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:           jobSetName,
					replicatedJobName:    replicatedJobName,
					groupName:            "default",
					jobName:              "test-jobset-replicated-job-0",
					ns:                   ns,
					replicas:             1,
					jobIdx:               0,
					topology:             topologyDomain,
					nodeSelectorStrategy: true}).
					Suspend(false).
					Subdomain(jobSetName).
					NodeSelector(map[string]string{
						jobset.NamespacedJobKey: namespacedJobName(ns, "test-jobset-replicated-job-0"),
					}).
					Tolerations([]corev1.Toleration{
						{
							Key:      jobset.NoScheduleTaintKey,
							Operator: corev1.TolerationOpExists,
							Effect:   corev1.TaintEffectNoSchedule,
						},
					}).Obj(),
			},
		},
		{
			name:              "coordinator",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				Coordinator(&jobset.Coordinator{
					ReplicatedJob: replicatedJobName,
					JobIndex:      0,
					PodIndex:      0,
				}).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					JobAnnotations(coordinatorKeyValue).
					JobLabels(coordinatorKeyValue).
					PodAnnotations(coordinatorKeyValue).
					PodLabels(coordinatorKeyValue).
					Suspend(false).
					Subdomain(jobSetName).Obj(),
			},
		},
		{
			name:              "startup-policy",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				StartupPolicy(&jobset.StartupPolicy{
					StartupPolicyOrder: jobset.InOrder,
				}).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).
					Subdomain(jobSetName).Obj(),
			},
		},
		{
			name:              "volume-claim-policies",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				VolumeClaimPolicies(
					[]jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: corev1.PersistentVolumeClaimSpec{
										AccessModes: []corev1.PersistentVolumeAccessMode{
											corev1.ReadWriteMany,
										},
										Resources: corev1.VolumeResourceRequirements{
											Requests: corev1.ResourceList{
												corev1.ResourceStorage: resource.MustParse("1Gi"),
											},
										},
									},
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyRetain),
							},
						},
					},
				).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).
						PodSpec(corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "test-container",
									Image: "busybox:latest",
									VolumeMounts: []corev1.VolumeMount{
										{
											Name:      "test-volume",
											MountPath: "/data",
										},
									},
								},
							},
						}).
						Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0}).
					Suspend(false).
					PodSpec(corev1.PodSpec{
						Subdomain: jobSetName,
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "busybox:latest",
								VolumeMounts: []corev1.VolumeMount{
									{
										Name:      "test-volume",
										MountPath: "/data",
									},
								},
							},
						},
						Volumes: []corev1.Volume{
							{
								Name: "test-volume",
								VolumeSource: corev1.VolumeSource{
									PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
										ClaimName: "test-volume-test-jobset",
									},
								},
							},
						},
					}).Obj(),
			},
		},
		{
			name:              "JobRestartAttempt based on ReplicatedJobsStatus",
			restartJobEnabled: true,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).
				SetStatus(jobset.JobSetStatus{
					ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
						{
							Name:        replicatedJobName,
							JobRestarts: []int32{1, 0},
						},
					},
				}).Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          2,
					jobIdx:            0,
					jobRestartAttempt: 1}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-1",
					ns:                ns,
					replicas:          2,
					jobIdx:            1,
					jobRestartAttempt: 0}).
					Suspend(false).Obj(),
			},
		},
		{
			name:              "JobRestartAttempt not added when RestartJob feature is disabled",
			restartJobEnabled: false,
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(2).
					GroupName("default").
					Obj()).
				SetStatus(jobset.JobSetStatus{
					ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
						{
							Name:        replicatedJobName,
							JobRestarts: []int32{1, 0},
						},
					},
				}).Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:            jobSetName,
					replicatedJobName:     replicatedJobName,
					groupName:             "default",
					jobName:               "test-jobset-replicated-job-0",
					ns:                    ns,
					replicas:              2,
					jobIdx:                0,
					omitJobRestartAttempt: true}).
					Suspend(false).Obj(),
				makeJob(&makeJobArgs{
					jobSetName:            jobSetName,
					replicatedJobName:     replicatedJobName,
					groupName:             "default",
					jobName:               "test-jobset-replicated-job-1",
					ns:                    ns,
					replicas:              2,
					jobIdx:                1,
					omitJobRestartAttempt: true}).
					Suspend(false).Obj(),
			},
		},
		{
			name:                             "ExecutionAttemptsTracking disabled does not inject execution attempts annotation",
			restartJobEnabled:                true,
			executionAttemptsTrackingEnabled: false,
			js: testutils.MakeJobSet(jobSetName, ns).
				Suspend(false).
				EnableDNSHostnames(true).
				NetworkSubdomain(jobSetName).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Subdomain(jobSetName).
					Replicas(1).
					GroupName("default").
					Obj()).
				SetExecutionAttempts(1).
				Obj(),
			ownedJobs: &childJobs{},
			want: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					groupName:         "default",
					jobName:           "test-jobset-replicated-job-0",
					ns:                ns,
					replicas:          1,
					jobIdx:            0,
					executionAttempts: 1}).
					Suspend(false).
					Subdomain(jobSetName).Obj(),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			features.SetFeatureGateDuringTest(t, features.RestartJob, tc.restartJobEnabled)
			featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ExecutionAttemptsTracking, tc.executionAttemptsTrackingEnabled)
			// Here we update the expected Jobs with certain features which require
			// direct access to the JobSet object itself to calculate. For example,
			// the `jobset.sigs.k8s.io/job-global-index` annotation requires access to the
			// full JobSet spec to calculate a unique ID for each Job.
			for _, expectedJob := range tc.want {
				addJobGlobalIndex(t, tc.js, expectedJob)
				addGlobalReplicas(t, tc.js, expectedJob)
				addJobGroupIndex(t, tc.js, expectedJob)
				addGroupReplicas(t, tc.js, expectedJob)
				addExecutionAttempts(t, tc.js, expectedJob)
			}

			// Now get the actual output of constructJobsFromTemplate, and diff the results.
			var got []*batchv1.Job
			for _, rjob := range tc.js.Spec.ReplicatedJobs {
				jobs := constructJobsFromTemplate(tc.js, &rjob, tc.ownedJobs)
				got = append(got, jobs...)
			}

			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("constructJobsFromTemplate() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// addJobGlobalIndex modifies the Job object in place by adding
// the `jobset.sigs.k8s.io/job-global-index` label/annotation to both the
// Job itself and the Job template spec.`
func addJobGlobalIndex(t *testing.T, js *jobset.JobSet, job *batchv1.Job) {
	t.Helper()

	rjobName := job.Annotations[jobset.ReplicatedJobNameKey]
	jobIdx, err := strconv.Atoi(job.Annotations[jobset.JobIndexKey])
	if err != nil {
		t.Fatalf("invalid test case: %v", err)
	}

	// Job label/annotation
	job.Labels[jobset.JobGlobalIndexKey] = globalJobIndex(js, rjobName, jobIdx)
	job.Annotations[jobset.JobGlobalIndexKey] = globalJobIndex(js, rjobName, jobIdx)

	// Job template spec label/annotation
	job.Spec.Template.Labels[jobset.JobGlobalIndexKey] = globalJobIndex(js, rjobName, jobIdx)
	job.Spec.Template.Annotations[jobset.JobGlobalIndexKey] = globalJobIndex(js, rjobName, jobIdx)
}

func addGlobalReplicas(t *testing.T, js *jobset.JobSet, job *batchv1.Job) {
	t.Helper()

	// Job label/annotation
	job.Labels[jobset.GlobalReplicasKey] = globalReplicas(js)
	job.Annotations[jobset.GlobalReplicasKey] = globalReplicas(js)

	// Job template spec label/annotation
	job.Spec.Template.Labels[jobset.GlobalReplicasKey] = globalReplicas(js)
	job.Spec.Template.Annotations[jobset.GlobalReplicasKey] = globalReplicas(js)
}

func addJobGroupIndex(t *testing.T, js *jobset.JobSet, job *batchv1.Job) {
	t.Helper()

	rjobName := job.Annotations[jobset.ReplicatedJobNameKey]
	groupName := job.Annotations[jobset.GroupNameKey]
	jobIdx, err := strconv.Atoi(job.Annotations[jobset.JobIndexKey])
	if err != nil {
		t.Fatalf("invalid test case: %v", err)
	}

	// Job label/annotation
	job.Labels[jobset.JobGroupIndexKey] = groupJobIndex(js, groupName, rjobName, jobIdx)
	job.Annotations[jobset.JobGroupIndexKey] = groupJobIndex(js, groupName, rjobName, jobIdx)

	// Job template spec label/annotation
	job.Spec.Template.Labels[jobset.JobGroupIndexKey] = groupJobIndex(js, groupName, rjobName, jobIdx)
	job.Spec.Template.Annotations[jobset.JobGroupIndexKey] = groupJobIndex(js, groupName, rjobName, jobIdx)
}

func addGroupReplicas(t *testing.T, js *jobset.JobSet, job *batchv1.Job) {
	t.Helper()

	groupName := job.Annotations[jobset.GroupNameKey]

	// Job label/annotation
	job.Labels[jobset.GroupReplicasKey] = groupReplicas(js, groupName)
	job.Annotations[jobset.GroupReplicasKey] = groupReplicas(js, groupName)

	// Job template
	job.Spec.Template.Labels[jobset.GroupReplicasKey] = groupReplicas(js, groupName)
	job.Spec.Template.Annotations[jobset.GroupReplicasKey] = groupReplicas(js, groupName)
}

func addExecutionAttempts(t *testing.T, js *jobset.JobSet, job *batchv1.Job) {
	t.Helper()
	if features.Enabled(features.ExecutionAttemptsTracking) {
		val := strconv.Itoa(int(ptr.Deref(js.Status.ExecutionAttempts, 0)))
		job.Annotations[constants.ExecutionAttemptsKey] = val
		job.Spec.Template.Annotations[constants.ExecutionAttemptsKey] = val
	} else {
		delete(job.Annotations, constants.ExecutionAttemptsKey)
		delete(job.Spec.Template.Annotations, constants.ExecutionAttemptsKey)
	}
}

func TestResumeJob(t *testing.T) {
	var (
		jobSetName        = "test-jobset"
		replicatedJobName = "replicated-job"
		ns                = "default"
		jobName           = "test-jobset-replicated-job-0"
	)

	// Scheduling directives from a previous admission (e.g. Kueue flavor A) and from the
	// current admission (flavor B), plus the entries JobSet adds for exclusive placement.
	flavorASelector := map[string]string{"flavor-a": "true"}
	flavorBSelector := map[string]string{"flavor-b": "true"}
	flavorAToleration := corev1.Toleration{Key: "flavor-a", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}
	flavorBToleration := corev1.Toleration{Key: "flavor-b", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}
	exclusiveToleration := corev1.Toleration{Key: jobset.NoScheduleTaintKey, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}

	// previouslyAdmittedJob returns a started, suspended Job that still carries the
	// pod template metadata and scheduling directives of a previous admission.
	previouslyAdmittedJob := func(jobAnnotations, nodeSelector map[string]string, tolerations []corev1.Toleration) *batchv1.Job {
		j := testutils.MakeJob(jobName, ns).
			Suspend(true).
			JobLabels(map[string]string{jobset.ReplicatedJobNameKey: replicatedJobName}).
			PodLabels(map[string]string{"flavor": "a", "other.example.com/label": "kept"}).
			PodAnnotations(map[string]string{"flavor": "a", "other.example.com/annotation": "kept"}).
			NodeSelector(nodeSelector).
			Tolerations(tolerations).
			Obj()
		j.Annotations = jobAnnotations
		j.Spec.Template.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "gate-a"}}
		j.Status.StartTime = &metav1.Time{Time: time.Now()}
		return j
	}
	// flavorBTemplate is the ReplicatedJob pod template after re-admission on flavor B.
	flavorBTemplate := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      map[string]string{"flavor": "b"},
			Annotations: map[string]string{"flavor": "b"},
		},
		Spec: corev1.PodSpec{
			NodeSelector:    flavorBSelector,
			Tolerations:     []corev1.Toleration{flavorBToleration},
			SchedulingGates: []corev1.PodSchedulingGate{{Name: "gate-b"}},
		},
	}
	// resumedJob returns the expected Job after resume: pod template metadata is merged
	// and scheduling directives are exactly the given ones.
	resumedJob := func(jobAnnotations, nodeSelector map[string]string, tolerations []corev1.Toleration, gates []corev1.PodSchedulingGate) *batchv1.Job {
		j := testutils.MakeJob(jobName, ns).
			Suspend(false).
			JobLabels(map[string]string{jobset.ReplicatedJobNameKey: replicatedJobName}).
			PodLabels(map[string]string{"flavor": "b", "other.example.com/label": "kept"}).
			PodAnnotations(map[string]string{"flavor": "b", "other.example.com/annotation": "kept"}).
			NodeSelector(nodeSelector).
			Tolerations(tolerations).
			Obj()
		j.Annotations = jobAnnotations
		j.Spec.Template.Spec.SchedulingGates = gates
		return j
	}

	tests := []struct {
		name                     string
		enableExecutionAttempts  bool
		js                       *jobset.JobSet
		job                      *batchv1.Job
		replicatedJobTemplateMap map[string]corev1.PodTemplateSpec
		want                     *batchv1.Job
	}{
		{
			name:                    "resume job updates execution-attempt annotations and wipes start time",
			enableExecutionAttempts: true,
			js:                      testutils.MakeJobSet(jobSetName, ns).SetExecutionAttempts(2).Obj(),
			job: func() *batchv1.Job {
				j := testutils.MakeJob("test-jobset-replicated-job-0", ns).Suspend(true).JobLabels(map[string]string{jobset.ReplicatedJobNameKey: replicatedJobName}).Obj()
				j.Status.StartTime = &metav1.Time{Time: time.Now()}
				return j
			}(),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: {
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{"foo": "bar"},
					},
				},
			},
			want: testutils.MakeJob("test-jobset-replicated-job-0", ns).
				Suspend(false).
				JobLabels(map[string]string{jobset.ReplicatedJobNameKey: replicatedJobName}).
				JobAnnotations(map[string]string{constants.ExecutionAttemptsKey: "2"}).
				PodAnnotations(map[string]string{"foo": "bar", constants.ExecutionAttemptsKey: "2"}).
				Obj(),
		},
		{
			name:                    "resume job with ExecutionAttemptsTracking disabled does not update execution-attempt annotations",
			enableExecutionAttempts: false,
			js:                      testutils.MakeJobSet(jobSetName, ns).SetExecutionAttempts(2).Obj(),
			job: func() *batchv1.Job {
				j := testutils.MakeJob("test-jobset-replicated-job-0", ns).Suspend(true).JobLabels(map[string]string{jobset.ReplicatedJobNameKey: replicatedJobName}).Obj()
				j.Status.StartTime = &metav1.Time{Time: time.Now()}
				return j
			}(),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: {
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{"foo": "bar"},
					},
				},
			},
			want: testutils.MakeJob("test-jobset-replicated-job-0", ns).
				Suspend(false).
				JobLabels(map[string]string{jobset.ReplicatedJobNameKey: replicatedJobName}).
				PodAnnotations(map[string]string{"foo": "bar"}).
				Obj(),
		},
		{
			name: "resume job replaces scheduling directives from a previous admission and keeps unrelated pod metadata",
			js:   testutils.MakeJobSet(jobSetName, ns).Obj(),
			job:  previouslyAdmittedJob(nil, flavorASelector, []corev1.Toleration{flavorAToleration}),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: flavorBTemplate,
			},
			want: resumedJob(nil, flavorBSelector, []corev1.Toleration{flavorBToleration}, []corev1.PodSchedulingGate{{Name: "gate-b"}}),
		},
		{
			name: "resume job clears scheduling directives that are no longer in the pod template",
			js:   testutils.MakeJobSet(jobSetName, ns).Obj(),
			job:  previouslyAdmittedJob(nil, flavorASelector, []corev1.Toleration{flavorAToleration}),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: {ObjectMeta: flavorBTemplate.ObjectMeta},
			},
			want: resumedJob(nil, nil, nil, nil),
		},
		{
			name: "resume job with exclusive placement keeps the JobSet node selector and toleration exactly once",
			js:   testutils.MakeJobSet(jobSetName, ns).Obj(),
			job: previouslyAdmittedJob(
				map[string]string{jobset.ExclusiveKey: "topology.kubernetes.io/zone", jobset.NodeSelectorStrategyKey: "true"},
				map[string]string{jobset.NamespacedJobKey: ns + "_" + jobName, "flavor-a": "true"},
				[]corev1.Toleration{flavorAToleration, exclusiveToleration},
			),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: flavorBTemplate,
			},
			want: resumedJob(
				map[string]string{jobset.ExclusiveKey: "topology.kubernetes.io/zone", jobset.NodeSelectorStrategyKey: "true"},
				map[string]string{jobset.NamespacedJobKey: ns + "_" + jobName, "flavor-b": "true"},
				[]corev1.Toleration{flavorBToleration, exclusiveToleration},
				[]corev1.PodSchedulingGate{{Name: "gate-b"}},
			),
		},
		{
			name: "resume job with only the exclusive-topology annotation does not add the exclusive placement directives",
			js:   testutils.MakeJobSet(jobSetName, ns).Obj(),
			job:  previouslyAdmittedJob(map[string]string{jobset.ExclusiveKey: "topology.kubernetes.io/zone"}, flavorASelector, []corev1.Toleration{flavorAToleration}),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: flavorBTemplate,
			},
			want: resumedJob(map[string]string{jobset.ExclusiveKey: "topology.kubernetes.io/zone"}, flavorBSelector, []corev1.Toleration{flavorBToleration}, []corev1.PodSchedulingGate{{Name: "gate-b"}}),
		},
		{
			name: "resume job with only the node-selector-strategy annotation does not add the exclusive placement directives",
			js:   testutils.MakeJobSet(jobSetName, ns).Obj(),
			job:  previouslyAdmittedJob(map[string]string{jobset.NodeSelectorStrategyKey: "true"}, flavorASelector, []corev1.Toleration{flavorAToleration}),
			replicatedJobTemplateMap: map[string]corev1.PodTemplateSpec{
				replicatedJobName: flavorBTemplate,
			},
			want: resumedJob(map[string]string{jobset.NodeSelectorStrategyKey: "true"}, flavorBSelector, []corev1.Toleration{flavorBToleration}, []corev1.PodSchedulingGate{{Name: "gate-b"}}),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ExecutionAttemptsTracking, tc.enableExecutionAttempts)
			localScheme := runtime.NewScheme()
			utilruntime.Must(jobset.AddToScheme(localScheme))
			utilruntime.Must(batchv1.AddToScheme(localScheme))
			utilruntime.Must(corev1.AddToScheme(localScheme))

			fakeClient := fake.NewClientBuilder().WithScheme(localScheme).WithObjects(tc.job).WithStatusSubresource(&batchv1.Job{}).Build()
			r := &JobSetReconciler{
				Client: fakeClient,
				Scheme: localScheme,
			}
			err := r.resumeJob(context.Background(), tc.js, tc.job, tc.replicatedJobTemplateMap)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// Verify the job was updated correctly.
			var actual batchv1.Job
			if err := fakeClient.Get(context.Background(), client.ObjectKey{Name: tc.job.Name, Namespace: tc.job.Namespace}, &actual); err != nil {
				t.Fatalf("failed to get job: %v", err)
			}
			if diff := cmp.Diff(tc.want, &actual, cmpopts.IgnoreFields(batchv1.Job{}, "TypeMeta", "ResourceVersion", "Status")); diff != "" {
				t.Errorf("unexpected job mutation (+got/-want): %s", diff)
			}
			if actual.Status.StartTime != nil {
				t.Errorf("expected job start time to be nil, got: %v", actual.Status.StartTime)
			}
		})
	}
}

func TestUpdateConditions(t *testing.T) {
	var (
		jobSetName        = "test-jobset"
		replicatedJobName = "replicated-job"
		jobName           = "test-job"
		ns                = "default"
	)

	tests := []struct {
		name           string
		js             *jobset.JobSet
		opts           *conditionOpts
		expectedUpdate bool
	}{
		{
			name: "no existing conditions, not adding conditions",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			opts:           &conditionOpts{},
			expectedUpdate: false,
		},
		{
			name: "no existing conditions, add a condition",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			opts:           makeCompletedConditionsOpts(),
			expectedUpdate: true,
		},
		{
			name: "suspended",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			opts:           makeSuspendedConditionOpts(),
			expectedUpdate: true,
		},
		{
			name: "resume (update suspended condition type in-place)",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).
				Conditions([]metav1.Condition{
					// JobSet is currently suspended.
					{
						Type:    string(jobset.JobSetSuspended),
						Reason:  constants.JobSetSuspendedReason,
						Message: constants.JobSetSuspendedMessage,
						Status:  metav1.ConditionTrue,
					},
				}).
				Obj(),
			opts:           makeResumedConditionOpts(),
			expectedUpdate: true,
		},
		{
			name: "existing conditions, attempt to add duplicate",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).TerminalState(jobset.JobSetCompleted).
				Conditions([]metav1.Condition{
					// JobSet is completed..
					{
						Type:    string(jobset.JobSetCompleted),
						Reason:  constants.AllJobsCompletedReason,
						Message: constants.AllJobsCompletedMessage,
						Status:  metav1.ConditionTrue,
					},
				}).Obj(),
			opts:           makeCompletedConditionsOpts(),
			expectedUpdate: false,
		},
		{
			name: "existing conditions, update reason/message but keep status same",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Obj()).
					Replicas(1).
					Obj()).
				Conditions([]metav1.Condition{
					{
						Type:    string(jobset.JobSetRestarting),
						Reason:  constants.RestartingJobSetReasonDefaultFailurePolicy,
						Message: "old message",
						Status:  metav1.ConditionTrue,
					},
				}).Obj(),
			opts: &conditionOpts{
				condition: &metav1.Condition{
					Type:    string(jobset.JobSetRestarting),
					Reason:  "NewReason",
					Message: "new message",
					Status:  metav1.ConditionTrue,
				},
			},
			expectedUpdate: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var oldTime *metav1.Time
			var oldStatus *metav1.ConditionStatus
			for _, c := range tc.js.Status.Conditions {
				if tc.opts.condition != nil && c.Type == tc.opts.condition.Type {
					oldTime = &c.LastTransitionTime
					status := c.Status
					oldStatus = &status
				}
			}
			gotUpdate := updateCondition(tc.js, tc.opts)
			if gotUpdate != tc.expectedUpdate {
				t.Errorf("updateCondition return mismatch (want: %v, got %v)", tc.expectedUpdate, gotUpdate)
			}
			if gotUpdate && tc.opts.condition != nil && oldTime != nil && oldStatus != nil {
				for _, c := range tc.js.Status.Conditions {
					if c.Type == tc.opts.condition.Type {
						if *oldStatus == c.Status && c.LastTransitionTime != *oldTime {
							t.Errorf("LastTransitionTime changed when status did not change")
						}
					}
				}
			}
		})
	}
}

func TestUpdateConditionExclusiveConditionTransitionTime(t *testing.T) {
	inProgressSince := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	js := testutils.MakeJobSet("test-jobset", "default").
		Conditions([]metav1.Condition{
			{
				Type:               string(jobset.JobSetStartupPolicyInProgress),
				Reason:             constants.InOrderStartupPolicyInProgressReason,
				Message:            constants.InOrderStartupPolicyInProgressMessage,
				Status:             metav1.ConditionTrue,
				LastTransitionTime: inProgressSince,
			},
		}).Obj()

	setInOrderStartupPolicyCompletedCondition(js, &statusUpdateOpts{})

	inProgress := apimeta.FindStatusCondition(js.Status.Conditions, string(jobset.JobSetStartupPolicyInProgress))
	completed := apimeta.FindStatusCondition(js.Status.Conditions, string(jobset.JobSetStartupPolicyCompleted))
	if inProgress == nil || completed == nil {
		t.Fatalf("expected both startup policy conditions, got %v", js.Status.Conditions)
	}
	if inProgress.Status != metav1.ConditionFalse {
		t.Errorf("expected %s to be False, got %s", inProgress.Type, inProgress.Status)
	}
	if !inProgress.LastTransitionTime.After(inProgressSince.Time) {
		t.Errorf("expected %s LastTransitionTime to move past %v when its status changed, got %v", inProgress.Type, inProgressSince, inProgress.LastTransitionTime)
	}
}

func TestCalculateReplicatedJobStatuses(t *testing.T) {
	var (
		jobSetName = "test-jobset"
		ns         = "default"
	)
	tests := []struct {
		name     string
		js       *jobset.JobSet
		jobs     childJobs
		expected []jobset.ReplicatedJobStatus
	}{
		{
			name: "partial jobs are ready, no succeeded jobs",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			jobs: childJobs{
				active: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-test-job-0",
						ns:                ns,
						replicas:          1,
						jobIdx:            0}).
						Parallelism(1).
						Completions(2).
						Ready(1).
						Succeeded(1).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0",
						ns:                ns,
						replicas:          3,
						jobIdx:            0}).
						Parallelism(5).
						Ready(2).
						Succeeded(3).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-1",
						ns:                ns,
						replicas:          3,
						jobIdx:            0}).
						Parallelism(3).
						Completions(2).
						Ready(1).
						Succeeded(1).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-2",
						ns:                ns,
						replicas:          3,
						jobIdx:            0}).
						Parallelism(2).
						Completions(3).
						Ready(2).
						Succeeded(1).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-3",
						ns:                ns,
						replicas:          3,
						jobIdx:            0}).
						Parallelism(4).
						Completions(5).
						Ready(2).
						Succeeded(1).Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:      "replicated-job-1",
					Ready:     1,
					Succeeded: 0,
				},
				{
					Name:      "replicated-job-2",
					Ready:     3,
					Succeeded: 0,
				},
			},
		},
		{
			name: "no jobs created",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:      "replicated-job-1",
					Ready:     0,
					Succeeded: 0,
				},
				{
					Name:      "replicated-job-2",
					Ready:     0,
					Succeeded: 0,
				},
			},
		},
		{
			name: "partial jobs created",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			jobs: childJobs{
				active: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0",
						ns:                ns,
						replicas:          3,
						jobIdx:            0}).
						Parallelism(5).
						Ready(2).
						Succeeded(3).Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:      "replicated-job-1",
					Ready:     0,
					Succeeded: 0,
				},
				{
					Name:      "replicated-job-2",
					Ready:     1,
					Succeeded: 0,
				},
			},
		},
		{
			name: "no ready jobs, only succeeded jobs",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			jobs: childJobs{
				successful: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0"}).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-test-job-0"}).Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:      "replicated-job-1",
					Ready:     0,
					Succeeded: 1,
				},
				{
					Name:      "replicated-job-2",
					Ready:     0,
					Succeeded: 1,
				},
			},
		},
		{
			name: "no ready jobs, only failed jobs",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			jobs: childJobs{
				failed: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0"}).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-test-job-0"}).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-test-job-1"}).Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-test-job-2"}).Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:   "replicated-job-1",
					Ready:  0,
					Failed: 3,
				},
				{
					Name:   "replicated-job-2",
					Ready:  0,
					Failed: 1,
				},
			},
		},
		{
			name: "active jobs",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			jobs: childJobs{
				active: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0"}).
						Parallelism(5).
						Active(1).
						Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0"}).
						Parallelism(5).
						Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-1"}).
						Parallelism(1).
						Active(1).
						Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:   "replicated-job-1",
					Ready:  0,
					Active: 1,
				},
				{
					Name:   "replicated-job-2",
					Ready:  0,
					Active: 1,
				},
			},
		},
		{
			name: "suspended jobs",
			js: testutils.MakeJobSet(jobSetName, ns).Suspend(true).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-2").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(3).
					Obj()).Obj(),
			jobs: childJobs{
				active: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0"}).
						Parallelism(5).
						Suspend(true).
						Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-0"}).
						Parallelism(5).
						Obj(),
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-2",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-2-test-job-1"}).
						Parallelism(1).
						Suspend(true).
						Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:      "replicated-job-1",
					Ready:     0,
					Suspended: 1,
				},
				{
					Name:      "replicated-job-2",
					Ready:     0,
					Suspended: 1,
				},
			},
		},
		{
			name: "previous restart job with active pods is counted in Active",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			jobs: childJobs{
				previous: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-0"}).
						Parallelism(1).
						Active(1).
						Ready(1).
						Succeeded(1).
						Suspend(true).
						Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:   "replicated-job-1",
					Active: 1,
				},
			},
		},
		{
			name: "previous restart job with terminating pods and Active=0 is counted in Active",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			jobs: childJobs{
				previous: []*batchv1.Job{
					func() *batchv1.Job {
						j := makeJob(&makeJobArgs{
							jobSetName:        jobSetName,
							replicatedJobName: "replicated-job-1",
							groupName:         "default",
							jobName:           "test-jobset-replicated-job-1-0"}).
							Parallelism(1).
							Active(0).
							Obj()
						j.Status.Terminating = ptr.To[int32](1)
						return j
					}(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:   "replicated-job-1",
					Active: 1,
				},
			},
		},
		{
			name: "previous restart job with Active=0 and Terminating=0 does not increment Active",
			js: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob("replicated-job-1").
					Job(testutils.MakeJobTemplate("test-job", ns).Obj()).
					Replicas(1).
					Obj()).Obj(),
			jobs: childJobs{
				previous: []*batchv1.Job{
					makeJob(&makeJobArgs{
						jobSetName:        jobSetName,
						replicatedJobName: "replicated-job-1",
						groupName:         "default",
						jobName:           "test-jobset-replicated-job-1-0"}).
						Parallelism(1).
						Active(0).
						Obj(),
				},
			},
			expected: []jobset.ReplicatedJobStatus{
				{
					Name:   "replicated-job-1",
					Active: 0,
				},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := JobSetReconciler{Client: (fake.NewClientBuilder()).Build()}
			statuses := r.calculateReplicatedJobStatuses(context.TODO(), tc.js, &tc.jobs)
			less := func(a, b jobset.ReplicatedJobStatus) bool {
				return a.Name < b.Name
			}
			if diff := cmp.Diff(tc.expected, statuses, cmpopts.SortSlices(less)); diff != "" {
				t.Errorf("calculateReplicatedJobStatuses() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// Helper function to create a job object with a failed condition
func jobWithFailedCondition(name string, failureTime time.Time) *batchv1.Job {
	return jobWithFailedConditionAndOpts(name, failureTime, nil)
}

type failJobOptions struct {
	reason                  *string
	parentReplicatedJobName *string
}

func parseFailJobOpts(opts *failJobOptions) (reason string, labels map[string]string) {
	if opts == nil {
		return "", nil
	}

	if opts.parentReplicatedJobName != nil {
		labels = make(map[string]string)
		labels[jobset.ReplicatedJobNameKey] = *opts.parentReplicatedJobName
	}

	if opts.reason != nil {
		reason = *opts.reason
	}

	return reason, labels
}

// Helper function to create a job object with a failed condition
func jobWithFailedConditionAndOpts(name string, failureTime time.Time, opts *failJobOptions) *batchv1.Job {
	reason, labels := parseFailJobOpts(opts)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{
					Type:               batchv1.JobFailed,
					Status:             corev1.ConditionTrue,
					LastTransitionTime: metav1.NewTime(failureTime),
					Reason:             reason,
				},
			},
		},
	}

	return job
}

type makeJobArgs struct {
	jobSetName            string
	jobSetUID             string
	replicatedJobName     string
	groupName             string
	jobName               string
	ns                    string
	jobLabels             map[string]string
	jobAnnotations        map[string]string
	podLabels             map[string]string
	podAnnotations        map[string]string
	replicas              int
	jobIdx                int
	restarts              int
	jobRestartAttempt     int
	executionAttempts     int
	omitJobRestartAttempt bool
	topology              string
	nodeSelectorStrategy  bool
}

// Helper function to create a Job for unit testing.
func makeJob(args *makeJobArgs) *testutils.JobWrapper {
	labels := map[string]string{
		jobset.JobSetNameKey:         args.jobSetName,
		jobset.JobSetUIDKey:          args.jobSetUID,
		jobset.ReplicatedJobNameKey:  args.replicatedJobName,
		jobset.GroupNameKey:          args.groupName,
		jobset.ReplicatedJobReplicas: strconv.Itoa(args.replicas),
		jobset.JobIndexKey:           strconv.Itoa(args.jobIdx),
		constants.RestartsKey:        strconv.Itoa(args.restarts),
		jobset.JobKey:                jobHashKey(args.ns, args.jobName),
	}
	annotations := map[string]string{
		jobset.JobSetNameKey:         args.jobSetName,
		jobset.JobSetUIDKey:          args.jobSetUID,
		jobset.ReplicatedJobNameKey:  args.replicatedJobName,
		jobset.GroupNameKey:          args.groupName,
		jobset.ReplicatedJobReplicas: strconv.Itoa(args.replicas),
		jobset.JobIndexKey:           strconv.Itoa(args.jobIdx),
		constants.RestartsKey:        strconv.Itoa(args.restarts),
		jobset.JobKey:                jobHashKey(args.ns, args.jobName),
	}
	if features.Enabled(features.ExecutionAttemptsTracking) {
		annotations[constants.ExecutionAttemptsKey] = strconv.Itoa(args.executionAttempts)
	}
	if !args.omitJobRestartAttempt {
		labels[constants.JobRestartAttemptKey] = strconv.Itoa(args.jobRestartAttempt)
		annotations[constants.JobRestartAttemptKey] = strconv.Itoa(args.jobRestartAttempt)
	}
	// Only set exclusive key if we are using exclusive placement per topology.
	if args.topology != "" {
		annotations[jobset.ExclusiveKey] = args.topology
		// Exclusive placement topology domain must be set in order to use the node selector strategy.
		if args.nodeSelectorStrategy {
			annotations[jobset.NodeSelectorStrategyKey] = "true"
		}
	}
	jobWrapper := testutils.MakeJob(args.jobName, args.ns).
		JobLabels(labels).
		JobLabels(args.jobLabels).
		JobAnnotations(annotations).
		JobAnnotations(args.jobAnnotations).
		PodLabels(labels).
		PodLabels(args.podLabels).
		PodAnnotations(args.podAnnotations).
		PodAnnotations(annotations)
	return jobWrapper
}

func TestCreateHeadlessSvcIfNecessary(t *testing.T) {
	var (
		jobSetName = "test-jobset"
		ns         = "default"
	)

	tests := []struct {
		name                           string
		jobSet                         *jobset.JobSet
		existingService                bool
		expectServiceCreate            bool
		expectServiceName              string
		expectPublishNotReadyAddresses bool
		expectErr                      bool
		expectErrStr                   string
	}{
		{
			name:            "headless service exists and should not be created",
			jobSet:          testutils.MakeJobSet(jobSetName, ns).EnableDNSHostnames(true).Obj(),
			existingService: true,
		},
		{
			name: "jobset created before webhook defaulting should not create headless service",
			jobSet: func() *jobset.JobSet {
				js := testutils.MakeJobSet(jobSetName, ns).Obj()
				js.Spec.Network = nil
				return js
			}(),
		},
		{
			name:            "headless service creation fails with unexpected error",
			jobSet:          testutils.MakeJobSet(jobSetName, ns).EnableDNSHostnames(true).Obj(),
			existingService: false,
			expectErr:       true,
			expectErrStr:    "unexpected error",
		},
		{
			name:                           "service does not exist and should be created, subdomain not set",
			jobSet:                         testutils.MakeJobSet(jobSetName, ns).EnableDNSHostnames(true).Obj(),
			expectServiceCreate:            true,
			expectServiceName:              "test-jobset",
			expectPublishNotReadyAddresses: true,
		},
		{
			name:                           "service does not exist and should be created, subdomain set",
			jobSet:                         testutils.MakeJobSet(jobSetName, ns).EnableDNSHostnames(true).NetworkSubdomain("test-subdomain").Obj(),
			expectServiceCreate:            true,
			expectServiceName:              "test-subdomain",
			expectPublishNotReadyAddresses: true,
		},
		{
			name:                           "service does not exist and should be created, publishNotReadyAddresses is false",
			jobSet:                         testutils.MakeJobSet(jobSetName, ns).EnableDNSHostnames(true).PublishNotReadyAddresses(false).Obj(),
			expectServiceCreate:            true,
			expectServiceName:              "test-jobset",
			expectPublishNotReadyAddresses: false,
		},
		{
			name:                           "service does not exist and should be created, publishNotReadyAddresses is true",
			jobSet:                         testutils.MakeJobSet(jobSetName, ns).EnableDNSHostnames(true).PublishNotReadyAddresses(true).Obj(),
			expectServiceCreate:            true,
			expectServiceName:              "test-jobset",
			expectPublishNotReadyAddresses: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var servicesCreated int
			_, ctx := ktesting.NewTestContext(t)
			scheme := runtime.NewScheme()
			utilruntime.Must(jobset.AddToScheme(scheme))
			utilruntime.Must(corev1.AddToScheme(scheme))
			fakeClientBuilder := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if tc.expectErr {
						return errors.New("unexpected error")
					}
					if !tc.expectServiceCreate {
						t.Fatal("unexpected service creation")
					}
					svc := obj.(*corev1.Service)
					if svc.Name != tc.expectServiceName {
						t.Errorf("expected service name to be %q, got %q", tc.expectServiceName, svc.Name)
					}
					if len(svc.OwnerReferences) != 1 {
						t.Error("expected service to have owner reference set")
					}
					expectedOwnerRef := metav1.OwnerReference{
						APIVersion:         "jobset.x-k8s.io/v1alpha2",
						Kind:               "JobSet",
						Name:               "test-jobset",
						Controller:         ptr.To(true),
						BlockOwnerDeletion: ptr.To(true),
					}
					if diff := cmp.Diff(expectedOwnerRef, svc.OwnerReferences[0]); diff != "" {
						t.Errorf("unexpected service owner reference value (+got/-want): %s", diff)
					}
					if svc.Spec.ClusterIP != corev1.ClusterIPNone {
						t.Errorf("expected service to have ClusterIP None, got %s", svc.Spec.ClusterIP)
					}
					selectorValue, ok := svc.Spec.Selector[jobset.JobSetNameKey]
					if !ok {
						t.Errorf("expected service selector to contain %q key", jobset.JobSetNameKey)
					}
					if selectorValue != tc.jobSet.Name {
						t.Errorf("expected service selector to be %q, got %q", tc.jobSet.Name, selectorValue)
					}
					if svc.Spec.PublishNotReadyAddresses != tc.expectPublishNotReadyAddresses {
						t.Errorf("expected PublishNotReadyAddresses to be %t, got %t", tc.expectPublishNotReadyAddresses, svc.Spec.PublishNotReadyAddresses)
					}
					servicesCreated++
					return nil
				},
			})
			if tc.existingService {
				svc := &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-jobset",
						Namespace: ns,
					},
				}
				fakeClientBuilder.WithObjects(svc)
			}
			fakeClient := fakeClientBuilder.Build()

			// Create a JobSetReconciler instance with the fake client
			r := &JobSetReconciler{
				Client: fakeClient,
				Scheme: scheme,
				Record: events.NewFakeRecorder(32),
			}

			// Execute the function under test
			gotErr := r.createHeadlessSvcIfNecessary(ctx, tc.jobSet)
			if tc.expectErr != (gotErr != nil) {
				t.Errorf("expected error is %t, got %t, error: %v", tc.expectErr, gotErr != nil, gotErr)
			}
			if tc.expectErr && len(tc.expectErrStr) == 0 {
				t.Error("invalid test setup; error message must not be empty for error cases")
			}
			if tc.expectErr && !strings.Contains(gotErr.Error(), tc.expectErrStr) {
				t.Errorf("expected error message contains %q, got %v", tc.expectErrStr, gotErr)
			}
			if !tc.expectServiceCreate && servicesCreated != 0 {
				t.Errorf("expected no service to be created, got %d created services", servicesCreated)
			}
			if tc.expectServiceCreate && servicesCreated != 1 {
				t.Errorf("expected 1 service to be created, got %d created services", servicesCreated)
			}
		})
	}
}

func TestCreateHeadlessSvcIfNecessaryUpdatesExistingPorts(t *testing.T) {
	_, ctx := ktesting.NewTestContext(t)
	scheme := runtime.NewScheme()
	utilruntime.Must(jobset.AddToScheme(scheme))
	utilruntime.Must(corev1.AddToScheme(scheme))

	js := testutils.MakeJobSet("test-jobset", "default").EnableDNSHostnames(true).Obj()
	js.Spec.ReplicatedJobs = []jobset.ReplicatedJob{{
		Name: "rjob",
		Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{
				{Name: "c", Ports: []corev1.ContainerPort{{ContainerPort: 8080}}},
			}},
		}}},
	}}

	// Existing controller-owned headless service created without ports (pre-upgrade).
	existing := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "test-jobset", Namespace: "default"},
		Spec:       corev1.ServiceSpec{ClusterIP: corev1.ClusterIPNone},
	}
	require.NoError(t, ctrl.SetControllerReference(js, existing, scheme))

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	r := &JobSetReconciler{Client: fakeClient, Scheme: scheme, Record: events.NewFakeRecorder(32)}

	require.NoError(t, r.createHeadlessSvcIfNecessary(ctx, js))

	var got corev1.Service
	require.NoError(t, fakeClient.Get(ctx, types.NamespacedName{Name: "test-jobset", Namespace: "default"}, &got))
	want := []corev1.ServicePort{
		{Name: "tcp-8080", Port: 8080, TargetPort: intstr.FromInt32(8080), Protocol: corev1.ProtocolTCP},
	}
	assert.Empty(t, cmp.Diff(want, got.Spec.Ports), "unexpected service ports")
}

func TestHeadlessSvcPorts(t *testing.T) {
	container := func(ports ...corev1.ContainerPort) corev1.Container {
		return corev1.Container{Name: "c", Ports: ports}
	}
	jsWith := func(containers ...corev1.Container) *jobset.JobSet {
		return &jobset.JobSet{
			Spec: jobset.JobSetSpec{
				ReplicatedJobs: []jobset.ReplicatedJob{
					{Template: batchv1.JobTemplateSpec{
						Spec: batchv1.JobSpec{
							Template: corev1.PodTemplateSpec{
								Spec: corev1.PodSpec{Containers: containers},
							},
						},
					}},
				},
			},
		}
	}

	tests := []struct {
		name   string
		jobSet *jobset.JobSet
		want   []corev1.ServicePort
	}{
		{
			name:   "no container ports",
			jobSet: jsWith(container()),
			want:   nil,
		},
		{
			name: "single port defaults to TCP",
			jobSet: jsWith(container(
				corev1.ContainerPort{ContainerPort: 8080},
			)),
			want: []corev1.ServicePort{
				{Name: "tcp-8080", Port: 8080, TargetPort: intstr.FromInt32(8080), Protocol: corev1.ProtocolTCP},
			},
		},
		{
			name: "duplicate port and protocol are deduplicated",
			jobSet: jsWith(
				container(corev1.ContainerPort{ContainerPort: 8080, Protocol: corev1.ProtocolTCP}),
				container(corev1.ContainerPort{ContainerPort: 8080, Protocol: corev1.ProtocolTCP}),
			),
			want: []corev1.ServicePort{
				{Name: "tcp-8080", Port: 8080, TargetPort: intstr.FromInt32(8080), Protocol: corev1.ProtocolTCP},
			},
		},
		{
			name: "same port number with different protocols are kept",
			jobSet: jsWith(container(
				corev1.ContainerPort{ContainerPort: 53, Protocol: corev1.ProtocolTCP},
				corev1.ContainerPort{ContainerPort: 53, Protocol: corev1.ProtocolUDP},
			)),
			want: []corev1.ServicePort{
				{Name: "tcp-53", Port: 53, TargetPort: intstr.FromInt32(53), Protocol: corev1.ProtocolTCP},
				{Name: "udp-53", Port: 53, TargetPort: intstr.FromInt32(53), Protocol: corev1.ProtocolUDP},
			},
		},
		{
			name: "zero container port is skipped",
			jobSet: jsWith(container(
				corev1.ContainerPort{ContainerPort: 0},
				corev1.ContainerPort{ContainerPort: 9090},
			)),
			want: []corev1.ServicePort{
				{Name: "tcp-9090", Port: 9090, TargetPort: intstr.FromInt32(9090), Protocol: corev1.ProtocolTCP},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := headlessSvcPorts(tc.jobSet)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("unexpected ports (-want/+got): %s", diff)
			}
		})
	}
}

func TestGlobalJobIndex(t *testing.T) {
	tests := []struct {
		name                   string
		jobSet                 *jobset.JobSet
		replicatedJob          string
		jobIdx                 int
		expectedJobGlobalIndex string
	}{
		{
			name: "single replicated job",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob", Replicas: 3},
					},
				},
			},
			replicatedJob:          "rjob",
			jobIdx:                 1,
			expectedJobGlobalIndex: "1",
		},
		{
			name: "multiple replicated jobs",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", Replicas: 2},
						{Name: "rjob2", Replicas: 4},
						{Name: "rjob3", Replicas: 1},
					},
				},
			},
			replicatedJob:          "rjob2",
			jobIdx:                 3,
			expectedJobGlobalIndex: "5",
		},
		{
			name: "replicated job not found",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", Replicas: 2},
					},
				},
			},
			replicatedJob:          "rjob2",
			jobIdx:                 0,
			expectedJobGlobalIndex: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actualJobGlobalIndex := globalJobIndex(tc.jobSet, tc.replicatedJob, tc.jobIdx)
			if diff := cmp.Diff(tc.expectedJobGlobalIndex, actualJobGlobalIndex); diff != "" {
				t.Errorf("unexpected global job index (-want/+got): %s", diff)
			}
		})
	}
}

func TestGlobalReplicas(t *testing.T) {
	tests := []struct {
		name                   string
		jobSet                 *jobset.JobSet
		expectedGlobalReplicas string
	}{
		{
			name: "empty jobset",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{},
			},
			expectedGlobalReplicas: "0",
		},
		{
			name: "single replicated job",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Replicas: 3,
						},
					},
				},
			},
			expectedGlobalReplicas: "3",
		},
		{
			name: "multiple replicated jobs",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Replicas: 2,
						},
						{
							Replicas: 5,
						},
					},
				},
			},
			expectedGlobalReplicas: "7",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actualGlobalReplicas := globalReplicas(tc.jobSet)
			if diff := cmp.Diff(tc.expectedGlobalReplicas, actualGlobalReplicas); diff != "" {
				t.Errorf("unexpected global replicas (-want/+got): %s", diff)
			}
		})
	}
}

func TestGroupJobIndex(t *testing.T) {
	tests := []struct {
		name                  string
		jobSet                *jobset.JobSet
		groupName             string
		replicatedJob         string
		jobIdx                int
		expectedGroupJobIndex string
	}{
		{
			name: "single replicated job in group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", GroupName: "groupA", Replicas: 3},
					},
				},
			},
			groupName:             "groupA",
			replicatedJob:         "rjob1",
			jobIdx:                1,
			expectedGroupJobIndex: "1",
		},
		{
			name: "multiple replicated jobs in group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", GroupName: "groupA", Replicas: 1},
						{Name: "rjob2", GroupName: "groupB", Replicas: 2},
						{Name: "rjob3", GroupName: "groupA", Replicas: 3},
					},
				},
			},
			groupName:             "groupA",
			replicatedJob:         "rjob3",
			jobIdx:                1,
			expectedGroupJobIndex: "2",
		},
		{
			name: "replicated job not found in group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", GroupName: "groupA", Replicas: 2},
						{Name: "rjob2", GroupName: "groupB", Replicas: 4},
					},
				},
			},
			groupName:             "groupA",
			replicatedJob:         "rjob2",
			jobIdx:                0,
			expectedGroupJobIndex: "",
		},
		{
			name: "replicated job doesn't exist",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", GroupName: "groupA", Replicas: 2},
						{Name: "rjob2", GroupName: "groupB", Replicas: 4},
					},
				},
			},
			groupName:             "groupA",
			replicatedJob:         "rjob3",
			jobIdx:                0,
			expectedGroupJobIndex: "",
		},
		{
			name: "group doesn't exit",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "rjob1", GroupName: "groupA", Replicas: 2},
						{Name: "rjob2", GroupName: "groupB", Replicas: 4},
					},
				},
			},
			groupName:             "groupC",
			replicatedJob:         "rjob1",
			jobIdx:                0,
			expectedGroupJobIndex: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actualGroupJobIndex := groupJobIndex(tc.jobSet, tc.groupName, tc.replicatedJob, tc.jobIdx)
			if diff := cmp.Diff(tc.expectedGroupJobIndex, actualGroupJobIndex); diff != "" {
				t.Errorf("unexpected group job index (-want/+got): %s", diff)
			}
		})
	}
}

func TestGroupReplicas(t *testing.T) {
	tests := []struct {
		name                  string
		jobSet                *jobset.JobSet
		groupName             string
		expectedGroupReplicas string
	}{
		{
			name: "empty jobset",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{},
			},
			groupName:             "groupA",
			expectedGroupReplicas: "0",
		},
		{
			name: "single replicated job in group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{GroupName: "groupA", Replicas: 1},
					},
				},
			},
			groupName:             "groupA",
			expectedGroupReplicas: "1",
		},
		{
			name: "multiple replicated jobs in group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{GroupName: "groupA", Replicas: 1},
						{GroupName: "groupA", Replicas: 2},
					},
				},
			},
			groupName:             "groupA",
			expectedGroupReplicas: "3",
		},
		{
			name: "multiple groups, replicas in target group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{GroupName: "groupA", Replicas: 1},
						{GroupName: "groupB", Replicas: 2},
					},
				},
			},
			groupName:             "groupB",
			expectedGroupReplicas: "2",
		},
		{
			name: "multiple groups, no replicas in target group",
			jobSet: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{GroupName: "groupA", Replicas: 1},
						{GroupName: "groupB", Replicas: 2},
					},
				},
			},
			groupName:             "groupC",
			expectedGroupReplicas: "0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actualGroupReplicas := groupReplicas(tc.jobSet, tc.groupName)
			if diff := cmp.Diff(tc.expectedGroupReplicas, actualGroupReplicas); diff != "" {
				t.Errorf("unexpected group replicas (-want/+got): %s", diff)
			}
		})
	}
}

func TestSyncJobScaling(t *testing.T) {
	var (
		jobSetName        = "test-jobset"
		replicatedJobName = "replicated-job"
		jobName           = "test-job"
		ns                = "default"
	)

	tests := []struct {
		name                string
		jobSet              *jobset.JobSet
		activeJobs          []*batchv1.Job
		expectPatch         bool
		enableElasticJobSet bool
	}{
		{
			name: "jobs in sync, no patch needed",
			jobSet: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Parallelism(2).Completions(2).Obj()).
					Replicas(1).
					Obj()).Obj(),
			activeJobs: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					jobName:           "test-job-0",
					ns:                ns,
				}).Parallelism(2).Completions(2).Obj(),
			},
			expectPatch:         false,
			enableElasticJobSet: true,
		},
		{
			name: "jobs out of sync, patch needed",
			jobSet: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Parallelism(8).Completions(8).Obj()).
					Replicas(1).
					Obj()).Obj(),
			activeJobs: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					jobName:           "test-job-0",
					ns:                ns,
				}).Parallelism(2).Completions(2).Obj(),
			},
			expectPatch:         true,
			enableElasticJobSet: true,
		},
		{
			name: "parallelism is changed, completions kept the same (invalid scaling, no patch)",
			jobSet: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Parallelism(8).Completions(2).Obj()). // Mismatched desired state
					Replicas(1).
					Obj()).Obj(),
			activeJobs: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					jobName:           "test-job-0",
					ns:                ns,
				}).Parallelism(2).Completions(2).Obj(),
			},
			expectPatch:         false,
			enableElasticJobSet: true,
		},
		{
			name: "parallelism kept the same, completions is changed (invalid scaling, no patch)",
			jobSet: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Parallelism(2).Completions(8).Obj()). // Mismatched desired state
					Replicas(1).
					Obj()).Obj(),
			activeJobs: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					jobName:           "test-job-0",
					ns:                ns,
				}).Parallelism(2).Completions(2).Obj(),
			},
			expectPatch:         false,
			enableElasticJobSet: true,
		},
		{
			name: "jobs out of sync, but feature gate disabled (no patch)",
			jobSet: testutils.MakeJobSet(jobSetName, ns).
				ReplicatedJob(testutils.MakeReplicatedJob(replicatedJobName).
					Job(testutils.MakeJobTemplate(jobName, ns).Parallelism(8).Completions(8).Obj()).
					Replicas(1).
					Obj()).Obj(),
			activeJobs: []*batchv1.Job{
				makeJob(&makeJobArgs{
					jobSetName:        jobSetName,
					replicatedJobName: replicatedJobName,
					jobName:           "test-job-0",
					ns:                ns,
				}).Parallelism(2).Completions(2).Obj(),
			},
			expectPatch:         false,
			enableElasticJobSet: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var patchesSent int
			_, ctx := ktesting.NewTestContext(t)
			scheme := runtime.NewScheme()
			utilruntime.Must(jobset.AddToScheme(scheme))
			utilruntime.Must(corev1.AddToScheme(scheme))
			utilruntime.Must(batchv1.AddToScheme(scheme))

			fakeClientBuilder := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, client client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					patchesSent++
					patchedJob := obj.(*batchv1.Job)
					if *patchedJob.Spec.Parallelism != 8 || *patchedJob.Spec.Completions != 8 {
						t.Errorf("Expected job to be patched to Parallelism/Completions 8, got %d and %d", *patchedJob.Spec.Parallelism, *patchedJob.Spec.Completions)
					}
					return nil
				},
			})

			r := &JobSetReconciler{
				Client: fakeClientBuilder.Build(),
				Scheme: scheme,
				Record: events.NewFakeRecorder(32),
			}

			features.SetFeatureGateDuringTest(t, features.ElasticJobSet, tc.enableElasticJobSet)

			err := r.syncJobScaling(ctx, tc.jobSet, tc.activeJobs)
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			if tc.expectPatch && patchesSent == 0 {
				t.Errorf("Expected patch to be sent, but none were")
			}
			if !tc.expectPatch && patchesSent > 0 {
				t.Errorf("Expected no patches to be sent, but got %d", patchesSent)
			}
		})
	}
}

func TestSyncExecutionAttempts(t *testing.T) {
	tests := []struct {
		name              string
		enableFeatureGate bool
		js                *jobset.JobSet
		activeJobs        []*batchv1.Job
		successfulJobs    []*batchv1.Job
		wantAttempts      *int32
	}{
		{
			name:              "new jobset initializes ExecutionAttempts to 0",
			enableFeatureGate: true,
			js:                testutils.MakeJobSet("test-js", "default").Obj(),
			activeJobs:        nil,
			wantAttempts:      ptr.To(int32(0)),
		},
		{
			name:              "running jobset with Restarts > 0 initializes ExecutionAttempts to Restarts",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Status.Restarts = 3
				return js
			}(),
			activeJobs:   nil,
			wantAttempts: ptr.To(int32(3)),
		},
		{
			name:              "resuming jobset after upgrade with Restarts > 0 initializes to Restarts + 1",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.Restarts = 2
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs:   nil,
			wantAttempts: ptr.To(int32(3)),
		},
		{
			name:              "resuming jobset after upgrade with Restarts == 0 initializes to 0",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.Restarts = 0
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true),
					},
				},
			},
			wantAttempts: ptr.To(int32(0)),
		},
		{
			name:              "currently suspended jobset does not initialize ExecutionAttempts yet",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(true)
				return js
			}(),
			activeJobs:   nil,
			wantAttempts: nil,
		},
		{
			name:              "standard resume increments ExecutionAttempts when all active jobs are suspended",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.ExecutionAttempts = ptr.To(int32(1))
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs: []*batchv1.Job{
				{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							constants.ExecutionAttemptsKey: "1",
						},
					},
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true),
					},
				},
			},
			wantAttempts: ptr.To(int32(2)),
		},
		{
			name:              "reconcile retry after resume status update does not double increment when child jobs still carry previous attempt",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.ExecutionAttempts = ptr.To(int32(2)) // already incremented to 2 on previous reconcile attempt
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs: []*batchv1.Job{
				{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							constants.ExecutionAttemptsKey: "1", // child job still has attempt 1
						},
					},
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true),
					},
				},
			},
			wantAttempts: ptr.To(int32(2)), // should stay 2, not increment to 3
		},
		{
			name:              "reconcile retry for initially suspended JobSet does not increment to 1 when child jobs are unannotated",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.ExecutionAttempts = ptr.To(int32(0)) // initialized to 0 on first resume reconcile
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true),
					},
				},
			},
			wantAttempts: ptr.To(int32(0)),
		},
		{
			name:              "standard resume does not increment when in-order startup is in progress (some jobs unsuspended)",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.ExecutionAttempts = ptr.To(int32(2))
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(false), // already unsuspended
					},
				},
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true), // still suspended
					},
				},
			},
			wantAttempts: ptr.To(int32(2)),
		},
		{
			name:              "reconcile retry for upgraded JobSet with Restarts > 0 does not increment beyond initialized attempt when child jobs are unannotated",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.Restarts = 2
				js.Status.ExecutionAttempts = ptr.To(int32(3)) // initialized to Restarts+1 on first resume reconcile
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			activeJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true),
					},
				},
			},
			wantAttempts: ptr.To(int32(3)),
		},
		{
			name:              "in-order startup resume does not increment when active job was created suspended (unannotated) and previous job succeeded",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.ExecutionAttempts = ptr.To(int32(2))
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			successfulJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(false), // completed in earlier stepped reconcile
					},
				},
			},
			activeJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true), // still suspended, unannotated
					},
				},
			},
			wantAttempts: ptr.To(int32(2)),
		},
		{
			name:              "standard resume increments when active job has current attempt annotation alongside completed successful jobs",
			enableFeatureGate: true,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Spec.Suspend = ptr.To(false)
				js.Status.ExecutionAttempts = ptr.To(int32(2))
				js.Status.Conditions = []metav1.Condition{
					{
						Type:   string(jobset.JobSetSuspended),
						Status: metav1.ConditionTrue,
					},
				}
				return js
			}(),
			successfulJobs: []*batchv1.Job{
				{
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(false), // completed in earlier stage
					},
				},
			},
			activeJobs: []*batchv1.Job{
				{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							constants.ExecutionAttemptsKey: "2",
						},
					},
					Spec: batchv1.JobSpec{
						Suspend: ptr.To(true), // suspended during attempt 2, now resuming for attempt 3
					},
				},
			},
			wantAttempts: ptr.To(int32(3)),
		},
		{
			name:              "feature gate disabled leaves ExecutionAttempts nil",
			enableFeatureGate: false,
			js: func() *jobset.JobSet {
				js := testutils.MakeJobSet("test-js", "default").Obj()
				js.Status.Restarts = 3
				return js
			}(),
			activeJobs:   nil,
			wantAttempts: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ExecutionAttemptsTracking, tc.enableFeatureGate)
			localScheme := runtime.NewScheme()
			utilruntime.Must(jobset.AddToScheme(localScheme))
			utilruntime.Must(batchv1.AddToScheme(localScheme))
			utilruntime.Must(corev1.AddToScheme(localScheme))

			fakeClient := fake.NewClientBuilder().WithScheme(localScheme).WithObjects(tc.js).WithStatusSubresource(tc.js).Build()
			r := &JobSetReconciler{
				Client: fakeClient,
				Scheme: localScheme,
				Record: events.NewFakeRecorder(10),
			}

			updateStatusOpts := &statusUpdateOpts{}
			childJobs := &childJobs{
				active:     tc.activeJobs,
				successful: tc.successfulJobs,
			}
			err := r.syncExecutionAttempts(context.TODO(), tc.js, childJobs, updateStatusOpts)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if diff := cmp.Diff(tc.wantAttempts, tc.js.Status.ExecutionAttempts); diff != "" {
				t.Errorf("unexpected ExecutionAttempts (-want,+got):\n%s", diff)
			}
		})
	}
}

func TestDeleteSchedulingObjectsForFinishedJobSet(t *testing.T) {
	features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, true)

	scheme := runtime.NewScheme()
	utilruntime.Must(jobset.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(schedulingv1beta1.AddToScheme(scheme))

	js := testutils.MakeJobSet("finished-js", "default").
		SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll}).
		ReplicatedJob(testutils.MakeReplicatedJob("workers").
			Replicas(1).
			Job(testutils.MakeJobTemplate("", "").
				Parallelism(1).
				PodSpec(testutils.TestPodSpec).
				Obj()).
			Obj()).
		Obj()
	js.UID = "finished-uid"
	js.Spec.Scheduling = &jobset.JobSetScheduling{}

	workload, err := buildWorkload(js)
	if err != nil {
		t.Fatalf("building workload: %v", err)
	}
	workload.OwnerReferences = nil
	if err := ctrl.SetControllerReference(js, workload, scheme); err != nil {
		t.Fatalf("setting workload owner reference: %v", err)
	}

	pg := &schedulingv1beta1.PodGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      js.Name,
			Namespace: js.Namespace,
			// reconcileSchedulingObjects labels every PodGroup it creates with the owning
			// JobSet, which is how deleteSchedulingObjects selects them.
			Labels: map[string]string{jobset.JobSetNameKey: js.Name},
		},
	}
	if err := ctrl.SetControllerReference(js, pg, scheme); err != nil {
		t.Fatalf("setting podgroup owner reference: %v", err)
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(js, workload, pg).Build()
	r := &JobSetReconciler{
		Client: fakeClient,
		Scheme: scheme,
		Record: events.NewFakeRecorder(32),
	}

	// Verify scheduling objects exist before deletion.
	if err := fakeClient.Get(context.Background(), client.ObjectKeyFromObject(workload), &schedulingv1beta1.Workload{}); err != nil {
		t.Fatalf("expected workload to exist before deletion, got err=%v", err)
	}
	if err := fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pg), &schedulingv1beta1.PodGroup{}); err != nil {
		t.Fatalf("expected podgroup to exist before deletion, got err=%v", err)
	}

	// Delete scheduling objects (this is what reconcile now calls for finished JobSets).
	if err := r.deleteSchedulingObjects(context.Background(), js); err != nil {
		t.Fatalf("deleteSchedulingObjects returned unexpected error: %v", err)
	}

	// Verify scheduling objects are deleted.
	if err := fakeClient.Get(context.Background(), client.ObjectKeyFromObject(workload), &schedulingv1beta1.Workload{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected workload to be deleted, got err=%v", err)
	}
	if err := fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pg), &schedulingv1beta1.PodGroup{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected podgroup to be deleted, got err=%v", err)
	}
}

func TestMergeContainerResourcesDeepCopy(t *testing.T) {
	template := []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
		Claims:   []corev1.ResourceClaim{{Name: "claim"}},
	}}}
	original := template[0].DeepCopy()
	job := []corev1.Container{{Name: "main"}}
	merged, changed := mergeContainerResources(job, template)
	require.True(t, changed)
	replica, _ := mergeContainerResources(job, template)
	merged[0].Resources.Requests[corev1.ResourceCPU] = resource.MustParse("3")
	merged[0].Resources.Limits[corev1.ResourceCPU] = resource.MustParse("4")
	merged[0].Resources.Claims[0].Name = "other"
	assert.Equal(t, *original, template[0], "template resources must not alias the result")
	assert.Equal(t, *original, replica[0], "replicas must not share resource maps or claim slices")
	assert.Empty(t, job[0].Resources, "the input Job must remain unchanged")
}

func TestResumeJobResourcePropagationEvents(t *testing.T) {
	invalidErr := apierrors.NewInvalid(
		schema.GroupKind{Group: batchv1.GroupName, Kind: "Job"},
		"test-job",
		field.ErrorList{field.Invalid(field.NewPath("spec", "template", "spec", "containers"), nil, "resources are immutable")},
	)
	nonInvalidErr := apierrors.NewConflict(
		schema.GroupResource{Group: batchv1.GroupName, Resource: "jobs"},
		"test-job",
		errors.New("the object has been modified"),
	)
	tests := []struct {
		name       string
		enableGate bool
		change     string
		updateErr  error
		wantEvent  bool
	}{
		{name: "changed container requests", enableGate: true, change: "requests", updateErr: invalidErr, wantEvent: true},
		{name: "changed container limits", enableGate: true, change: "limits", updateErr: invalidErr, wantEvent: true},
		{name: "changed container claim references", enableGate: true, change: "claims", updateErr: invalidErr, wantEvent: true},
		{name: "changed init container resources", enableGate: true, change: "init", updateErr: invalidErr, wantEvent: true},
		{name: "unchanged resources", enableGate: true, updateErr: invalidErr},
		{name: "gate disabled", change: "requests", updateErr: invalidErr},
		{name: "successful propagation", enableGate: true, change: "requests"},
		{name: "non-invalid update error", enableGate: true, change: "requests", updateErr: nonInvalidErr},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			features.SetFeatureGateDuringTest(t, features.MutablePodResourcesForSuspendedJobSets, tc.enableGate)
			localScheme := runtime.NewScheme()
			utilruntime.Must(batchv1.AddToScheme(localScheme))
			js := testutils.MakeJobSet("test-jobset", "default").Obj()
			job := testutils.MakeJob("test-job", "default").Suspend(true).
				JobLabels(map[string]string{jobset.ReplicatedJobNameKey: "rjob"}).Obj()
			job.Spec.Template.Spec.Containers = []corev1.Container{{Name: "main"}}
			job.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "init"}}
			template := job.Spec.Template.DeepCopy()
			switch tc.change {
			case "requests":
				template.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
			case "limits":
				template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
			case "claims":
				template.Spec.Containers[0].Resources.Claims = []corev1.ResourceClaim{{Name: "claim"}}
			case "init":
				template.Spec.InitContainers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
			}
			wantTemplate := job.Spec.Template.DeepCopy()
			if tc.enableGate {
				wantTemplate = template
			}
			updateCalled := false
			fakeClient := fake.NewClientBuilder().WithScheme(localScheme).WithObjects(job).
				WithInterceptorFuncs(interceptor.Funcs{
					Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
						updateCalled = true
						updated := obj.(*batchv1.Job)
						assert.False(t, ptr.Deref(updated.Spec.Suspend, true))
						assert.Equal(t, wantTemplate.Spec.Containers, updated.Spec.Template.Spec.Containers)
						assert.Equal(t, wantTemplate.Spec.InitContainers, updated.Spec.Template.Spec.InitContainers)
						if tc.updateErr != nil {
							return tc.updateErr
						}
						return c.Update(ctx, obj, opts...)
					},
				}).Build()
			recorder := events.NewFakeRecorder(10)
			r := &JobSetReconciler{Client: fakeClient, Scheme: localScheme, Record: recorder}
			err := r.resumeJob(context.Background(), js, job, map[string]corev1.PodTemplateSpec{"rjob": *template})
			assert.ErrorIs(t, err, tc.updateErr)
			assert.True(t, updateCalled)
			select {
			case event := <-recorder.Events:
				require.True(t, tc.wantEvent, "unexpected event: %s", event)
				assert.Contains(t, event, corev1.EventTypeWarning+" "+constants.FailedResourcePropagationReason)
				assert.Contains(t, event, job.Name)
				assert.Contains(t, event, tc.updateErr.Error())
			default:
				assert.False(t, tc.wantEvent, "expected resource propagation warning")
			}
		})
	}
}

func TestMergeContainerResources(t *testing.T) {
	cpu1 := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}
	cpu2 := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
	claims := []corev1.ResourceClaim{{Name: "original-claim"}}
	updatedClaims := []corev1.ResourceClaim{{Name: "updated-claim"}}

	tests := []struct {
		name               string
		jobContainers      []corev1.Container
		templateContainers []corev1.Container
		want               []corev1.Container
		wantChanged        bool
	}{
		{
			name:               "no job containers is a no-op",
			jobContainers:      nil,
			templateContainers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu2}}},
			want:               nil,
			wantChanged:        false,
		},
		{
			name: "no change when job and template resources are equal",
			jobContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			templateContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			want: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			wantChanged: false,
		},
		{
			name: "resources updated for container matched by name",
			jobContainers: []corev1.Container{
				{Name: "c", Image: "image:v1", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			templateContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu2}},
			},
			want: []corev1.Container{
				{Name: "c", Image: "image:v1", Resources: corev1.ResourceRequirements{Requests: cpu2}},
			},
			wantChanged: true,
		},
		{
			name: "resource claim references are updated even when requests are unchanged",
			jobContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1, Claims: claims}},
			},
			templateContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1, Claims: updatedClaims}},
			},
			want: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1, Claims: updatedClaims}},
			},
			wantChanged: true,
		},
		{
			name:          "nil and empty resource maps and claim references are equivalent",
			jobContainers: []corev1.Container{{Name: "c"}},
			templateContainers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}, Claims: []corev1.ResourceClaim{},
			}}},
			want: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}, Claims: []corev1.ResourceClaim{},
			}}},
			wantChanged: false,
		},
		{
			name:          "equivalent resource quantities are unchanged",
			jobContainers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}}},
			templateContainers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1000m")},
			}}},
			want: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1000m")},
			}}},
			wantChanged: false,
		},
		{
			name: "container with no match in template is left unchanged",
			jobContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			templateContainers: []corev1.Container{
				{Name: "other", Resources: corev1.ResourceRequirements{Requests: cpu2}},
			},
			want: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			wantChanged: false,
		},
		{
			name: "only containers matched by name are updated, others are left as-is",
			jobContainers: []corev1.Container{
				{Name: "init", Resources: corev1.ResourceRequirements{Requests: cpu1}},
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu1}},
			},
			templateContainers: []corev1.Container{
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu2}},
			},
			want: []corev1.Container{
				{Name: "init", Resources: corev1.ResourceRequirements{Requests: cpu1}},
				{Name: "c", Resources: corev1.ResourceRequirements{Requests: cpu2}},
			},
			wantChanged: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := mergeContainerResources(tc.jobContainers, tc.templateContainers)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("mergeContainerResources() mismatch (-want +got):\n%s", diff)
			}
			if changed != tc.wantChanged {
				t.Errorf("mergeContainerResources() changed = %v, want %v", changed, tc.wantChanged)
			}
		})
	}
}

func TestReconcilePreviousJobsActiveAndSuspended(t *testing.T) {
	const (
		ns     = "default"
		jsName = "prev-jobs-reconcile"
		jsUID  = types.UID("prev-jobs-reconcile-uid")
	)

	js := testutils.MakeJobSet(jsName, ns).
		SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll}).
		FailurePolicy(&jobset.FailurePolicy{MaxRestarts: 2}).
		EnableDNSHostnames(false).
		Suspend(false).
		ReplicatedJob(testutils.MakeReplicatedJob("leader").
			Replicas(1).
			Job(testutils.MakeJobTemplate("leader", ns).Parallelism(1).Obj()).
			Obj()).
		ReplicatedJob(testutils.MakeReplicatedJob("follower").
			Replicas(1).
			Job(testutils.MakeJobTemplate("follower", ns).Parallelism(1).Obj()).
			Obj()).
		Obj()
	js.UID = jsUID

	ownerRef := metav1.OwnerReference{
		APIVersion: jobset.GroupVersion.String(),
		Kind:       "JobSet",
		Name:       js.Name,
		UID:        js.UID,
		Controller: ptr.To(true),
	}

	leaderJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "prev-jobs-reconcile-leader-0",
			Namespace: ns,
			Labels: map[string]string{
				constants.RestartsKey:       "0",
				jobset.ReplicatedJobNameKey: "leader",
				jobset.JobIndexKey:          "0",
			},
			OwnerReferences: []metav1.OwnerReference{ownerRef},
		},
		Spec: batchv1.JobSpec{
			Parallelism: ptr.To[int32](1),
			Suspend:     ptr.To(false),
		},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{{
				Type:               batchv1.JobFailed,
				Status:             corev1.ConditionTrue,
				LastTransitionTime: metav1.Now(),
			}},
		},
	}

	followerJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "prev-jobs-reconcile-follower-0",
			Namespace:  ns,
			Finalizers: []string{"batch.kubernetes.io/job-tracking"},
			Labels: map[string]string{
				constants.RestartsKey:       "0",
				jobset.ReplicatedJobNameKey: "follower",
				jobset.JobIndexKey:          "0",
			},
			OwnerReferences: []metav1.OwnerReference{ownerRef},
		},
		Spec: batchv1.JobSpec{
			Parallelism: ptr.To[int32](1),
			Suspend:     ptr.To(false),
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	scheme := adlsScheme()
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(js, leaderJob, followerJob).
		WithStatusSubresource(&jobset.JobSet{}, &batchv1.Job{}).
		WithIndex(&batchv1.Job{}, constants.JobsIndexByJobSetKey, adlsJobIndex).
		Build()

	r := NewJobSetReconciler(c, scheme, events.NewFakeRecorder(32))
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: jsName}}
	ctx := context.Background()

	// 1. Trigger RestartJobSet (Restarts = 1).
	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, js))
	require.Equal(t, int32(1), js.Status.Restarts)

	// 2. Suspend the JobSet while followerJob is foreground-deleting with Active=1.
	js.Spec.Suspend = ptr.To(true)
	require.NoError(t, c.Update(ctx, js))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, js))

	followerStatus := findReplicatedJobStatus(js.Status.ReplicatedJobsStatus, "follower")
	require.NotNil(t, followerStatus)
	assert.Equal(t, int32(1), followerStatus.Active)
	assert.False(t, apimeta.IsStatusConditionTrue(js.Status.Conditions, string(jobset.JobSetSuspended)))

	// 3. Transition followerJob to Active=0, Terminating=1 (grace-period drain).
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(followerJob), followerJob))
	followerJob.Status.Active = 0
	followerJob.Status.Terminating = ptr.To[int32](1)
	require.NoError(t, c.Status().Update(ctx, followerJob))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, js))

	followerStatus = findReplicatedJobStatus(js.Status.ReplicatedJobsStatus, "follower")
	require.NotNil(t, followerStatus)
	assert.Equal(t, int32(1), followerStatus.Active)
	assert.False(t, apimeta.IsStatusConditionTrue(js.Status.Conditions, string(jobset.JobSetSuspended)))

	// 4. Remove finalizer and finish deletion of previous followerJob; reconcile marks JobSet Suspended=True with Active=0.
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(followerJob), followerJob))
	followerJob.Finalizers = nil
	require.NoError(t, c.Update(ctx, followerJob))
	require.True(t, apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(followerJob), followerJob)))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, js))

	followerStatus = findReplicatedJobStatus(js.Status.ReplicatedJobsStatus, "follower")
	require.NotNil(t, followerStatus)
	assert.Equal(t, int32(0), followerStatus.Active)
	assert.True(t, apimeta.IsStatusConditionTrue(js.Status.Conditions, string(jobset.JobSetSuspended)))
}
