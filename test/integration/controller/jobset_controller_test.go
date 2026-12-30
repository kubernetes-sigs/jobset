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

package controllertest

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
	"sigs.k8s.io/jobset/pkg/controllers"
	"sigs.k8s.io/jobset/pkg/features"
	"sigs.k8s.io/jobset/pkg/util/testing"
	testutil "sigs.k8s.io/jobset/test/util"
)

const (
	timeout      = 10 * time.Second
	shortTimeout = 2 * time.Second
	interval     = time.Millisecond * 250
)

var _ = ginkgo.Describe("JobSet validation", func() {
	// jobSetUpdate contains the mutations to perform on the jobset and the
	// checks to perform afterwards.
	type jobSetUpdate struct {
		fn func(*jobset.JobSet)
	}

	type testCase struct {
		makeJobSet func(*corev1.Namespace) *testing.JobSetWrapper
		updates    []*jobSetUpdate
	}

	ginkgo.DescribeTable("JobSet validation during creation and updates",
		func(tc *testCase) {
			ctx := context.Background()

			// Create test namespace for each entry.
			ns := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "jobset-ns-",
				},
			}

			gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

			defer func() {
				gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
			}()

			// Create JobSet.
			ginkgo.By("creating jobset")
			js := tc.makeJobSet(ns).Obj()

			// Verify jobset created successfully.
			ginkgo.By("checking that jobset creation succeeds")
			gomega.Eventually(func() error {
				return k8sClient.Create(ctx, js)
			}, timeout, interval).Should(gomega.Succeed())

			// Perform updates to the jobset and verify the validation is working correctly.
			for _, update := range tc.updates {

				// Update jobset if specified.
				if update.fn != nil {
					// Verify a valid jobset update succeeded.
					gomega.Eventually(func() error {
						var jsGet jobset.JobSet
						if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &jsGet); err != nil {
							return err
						}
						update.fn(&jsGet)
						return k8sClient.Update(ctx, &jsGet)
					}, timeout, interval).Should(gomega.Succeed())
				}
			}
		},
		ginkgo.Entry("setting suspend is allowed", &testCase{
			makeJobSet: testJobSet,
			updates: []*jobSetUpdate{
				{
					fn: func(js *jobset.JobSet) {
						js.Spec.Suspend = ptr.To(true)
					},
				},
			},
		}),
	) // end of DescribeTable
}) // end of Describe

var _ = ginkgo.Describe("JobSet controller", func() {
	// step contains the mutations to perform on the jobs/jobset and the
	// checks to perform afterwards.
	type step struct {
		jobSetUpdateFn       func(*jobset.JobSet)
		jobUpdateFn          func(*batchv1.JobList)
		checkJobCreation     func(*jobset.JobSet)
		checkJobSetState     func(*jobset.JobSet)
		checkJobSetCondition func(context.Context, client.Client, *jobset.JobSet, time.Duration)
	}

	type testCase struct {
		makeJobSet        func(*corev1.Namespace) *testing.JobSetWrapper
		skipCreationCheck bool
		steps             []*step
	}

	var podTemplateUpdates = &updatePodTemplateOpts{
		labels:       map[string]string{"label": "value"},
		annotations:  map[string]string{"annotation": "value"},
		nodeSelector: map[string]string{"node-selector-test-a": "node-selector-test-a"},
		tolerations: []corev1.Toleration{
			{
				Key:      "key",
				Operator: corev1.TolerationOpExists,
			},
		},
		schedulingGates: []corev1.PodSchedulingGate{
			{Name: "example.com/gate-a"},
		},
	}

	// Second set of scheduling directives, disjoint from podTemplateUpdates,
	// simulating re-admission by Kueue on a different ResourceFlavor.
	var podTemplateUpdatesFlavorB = &updatePodTemplateOpts{
		labels:       map[string]string{"label": "value-b"},
		annotations:  map[string]string{"annotation": "value-b"},
		nodeSelector: map[string]string{"node-selector-test-b": "node-selector-test-b"},
		tolerations: []corev1.Toleration{
			{
				Key:      "key-b",
				Operator: corev1.TolerationOpExists,
			},
		},
		schedulingGates: []corev1.PodSchedulingGate{
			{Name: "example.com/gate-b"},
		},
	}

	// podTemplateResourceUpdates mutates container resources, which is gated behind the
	// MutablePodResourcesForSuspendedJobSets feature gate. It is kept separate from
	// podTemplateUpdates so that propagation of the other mutable pod template fields is
	// still exercised with the feature gate disabled.
	var podTemplateResourceUpdates = &updatePodTemplateOpts{
		containerResources: &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("2"),
			},
		},
	}

	ginkgo.DescribeTable("jobset is created and its jobs go through a series of updates",
		func(tc *testCase) {
			ctx := context.Background()
			// Create test namespace for each entry.
			ns := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "jobset-ns-",
				},
			}
			gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

			defer func() {
				gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
			}()

			// Create JobSet.
			js := tc.makeJobSet(ns).Obj()

			// Verify jobset created successfully.
			ginkgo.By(fmt.Sprintf("creating jobSet %s/%s", js.Name, js.Namespace))
			gomega.Eventually(func() error {
				return k8sClient.Create(ctx, js)
			}, timeout, interval).Should(gomega.Succeed())

			if !tc.skipCreationCheck {
				ginkgo.By("checking all jobs were created successfully")
				gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
			}

			// Perform a series of updates to jobset resources and check resulting jobset state after each update.
			for _, up := range tc.steps {
				var jobSet jobset.JobSet
				gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &jobSet)).To(gomega.Succeed())

				if up.jobSetUpdateFn != nil {
					up.jobSetUpdateFn(&jobSet)
				} else if up.jobUpdateFn != nil {
					if up.checkJobCreation == nil {
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
					} else {
						up.checkJobCreation(&jobSet)
					}
					// Fetch updated job objects so we always have the latest resource versions to perform mutations on.
					// Ensure we have all expected jobs in our jobList before continuing.
					var jobList batchv1.JobList
					gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).Should(gomega.Succeed())
					// Perform update on jobs.
					up.jobUpdateFn(&jobList)
				}

				// Check jobset state if specified.
				if up.checkJobSetState != nil {
					up.checkJobSetState(&jobSet)
				}

				// Check jobset status if specified.
				if up.checkJobSetCondition != nil {
					up.checkJobSetCondition(ctx, k8sClient, &jobSet, timeout)
				}
			}
		},
		ginkgo.Entry("jobset should successfully create jobs", &testCase{
			makeJobSet: testJobSet,
		}),
		ginkgo.Entry("jobset should succeed after all jobs succeed", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Succeeded: 3,
							},
							{
								Name:      "replicated-job-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("jobset should ignore jobs with same owner name but different owner UID", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						if len(jobList.Items) == 0 {
							return
						}

						// Create a dummy job with the same owner name but different UID
						ctx := context.Background()
						jsName := jobList.Items[0].OwnerReferences[0].Name
						jsNamespace := jobList.Items[0].Namespace
						dummyJob := &batchv1.Job{
							ObjectMeta: metav1.ObjectMeta{
								Name:      "dummy-job",
								Namespace: jsNamespace,
								OwnerReferences: []metav1.OwnerReference{
									{
										APIVersion: jobset.GroupVersion.String(),
										Kind:       "JobSet",
										Name:       jsName,
										UID:        "12345678-1234-1234-1234-123456789abc",
										Controller: ptr.To(true),
									},
								},
								Labels: map[string]string{
									jobset.JobSetNameKey:        jsName,
									jobset.ReplicatedJobNameKey: "non-existent-replicated-job",
								},
							},
							Spec: batchv1.JobSpec{
								Template: corev1.PodTemplateSpec{
									Spec: corev1.PodSpec{
										RestartPolicy: corev1.RestartPolicyNever,
										Containers: []corev1.Container{
											{
												Name:  "test",
												Image: "bash:latest",
											},
										},
									},
								},
							},
						}
						gomega.Expect(k8sClient.Create(ctx, dummyJob)).To(gomega.Succeed())

						// Complete all valid jobs
						for i := range jobList.Items {
							completeJob(&jobList.Items[i])
						}
					},
					checkJobSetCondition: testutil.JobSetCompleted,
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Succeeded: 3,
							},
							{
								Name:      "replicated-job-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("jobset should not succeed if any job is not completed", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing all but 1 job")
						for i := 0; i < len(jobList.Items)-1; i++ {
							completeJob(&jobList.Items[i])
						}
						readyJob(&jobList.Items[len(jobList.Items)-1])
					},
					checkJobSetCondition: testutil.JobSetActive,
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Succeeded: 2,
								Ready:     1,
								Active:    1,
							},
							{
								Name:      "replicated-job-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("success policy 'all' with empty replicated jobs list", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					SuccessPolicy(&jobset.SuccessPolicy{
						Operator:             jobset.OperatorAll,
						TargetReplicatedJobs: []string{},
					})
			},
			steps: []*step{
				{
					// Complete all the jobs in one replicated job, then ensure the JobSet is still active.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing all jobs from replicated-job-a")
						for _, job := range testutil.JobsFromReplicatedJob(jobList, "replicated-job-a") {
							completeJob(job)
						}
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					// Now complete the job in the other replicated job selected by the success policy
					// and ensure the jobset completes.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing all jobs from replicated-job-b")
						for _, job := range testutil.JobsFromReplicatedJob(jobList, "replicated-job-b") {
							completeJob(job)
						}
					},
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("success policy 'all' with replicated jobs specified", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					SuccessPolicy(&jobset.SuccessPolicy{
						Operator:             jobset.OperatorAll,
						TargetReplicatedJobs: []string{"replicated-job-b"},
					})
			},
			steps: []*step{
				{
					// JobSet has 2 replicated jobs, but only 1 is selected in the success policy.
					// Complete all the jobs in the other replicated job and ensure the jobset is still active.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing all jobs from different replicated job")
						for _, job := range testutil.JobsFromReplicatedJob(jobList, "replicated-job-a") {
							completeJob(job)
						}
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					// Complete 1 job from the target replicated job and ensure the jobset is still active.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing 1st job in replicated job selected by success policy")
						jobs := testutil.JobsFromReplicatedJob(jobList, "replicated-job-b")
						completeJob(jobs[0])
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					// Now complete the remaining jobs in the replicated job selected by the success policy
					// and ensure the jobset completes.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing remaining jobs in replicated job selected by success policy")
						jobs := testutil.JobsFromReplicatedJob(jobList, "replicated-job-b")
						for i := 1; i < len(jobs); i++ {
							completeJob(jobs[i])
						}
					},
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("success policy 'any' with replicated job specified", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					// If any of the 3 jobs in replicated-job-b succeeds, the jobset is marked completed.
					SuccessPolicy(&jobset.SuccessPolicy{
						Operator:             jobset.OperatorAny,
						TargetReplicatedJobs: []string{"replicated-job-b"},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing 1 of 3 jobs in replicated-job-b")
						for _, job := range testutil.JobsFromReplicatedJob(jobList, "replicated-job-b") {
							completeJob(job)
							break
						}
					},
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("success policy 'any' without replicated job specified", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					SuccessPolicy(&jobset.SuccessPolicy{
						Operator:             jobset.OperatorAny,
						TargetReplicatedJobs: []string{}, // applies to all replicatedJobs
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						ginkgo.By("completing a job")
						completeJob(&jobList.Items[1])
					},
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset with no failure policy should fail if any jobs fail", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJob(&jobList.Items[0])
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
			},
		}),
		ginkgo.Entry("jobset with DNS hostnames enabled should created 1 headless service per job and succeed when all jobs succeed", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					checkJobSetState: checkExpectedServices,
				},
				{
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("succeeds from first run", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					checkJobSetState: checkExpectedServices,
				},
				{
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("fails from first run, no restarts", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					checkJobSetState: checkExpectedServices,
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJob(&jobList.Items[0])
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
			},
		}),
		ginkgo.Entry("jobset fails after reaching max restarts", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJob(&jobList.Items[0])
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJob(&jobList.Items[1])
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset fails immediately with FailJobSet failure policy action.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset does not fail immediately with FailJobSet failure policy action as the failure reason is not matched.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{batchv1.JobReasonBackoffLimitExceeded},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset does not fail immediately with FailJobSet failure policy action as the failure message is not matched.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:                      jobset.FailJobSet,
								OnJobFailureReasons:         []string{},
								OnJobFailureMessagePatterns: []string{"some message"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy), message: "some critical error with a message"})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset does not fail immediately with FailJobSet failure policy action as the failure message is not matched, even if reason is matched.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:                      jobset.FailJobSet,
								OnJobFailureReasons:         []string{batchv1.JobReasonPodFailurePolicy},
								OnJobFailureMessagePatterns: []string{"some message"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy), message: "some critical error with a message"})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset fails immediately with FailJobSet failure policy action as the failure reason and message are matched.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:                      jobset.FailJobSet,
								OnJobFailureReasons:         []string{batchv1.JobReasonPodFailurePolicy},
								OnJobFailureMessagePatterns: []string{"some message"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy), message: "some message"})
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset fails immediately with FailJobSet failure policy action as the failure reason and message are matched, even if message string is not exactly equal to pattern string.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:                      jobset.FailJobSet,
								OnJobFailureReasons:         []string{batchv1.JobReasonPodFailurePolicy},
								OnJobFailureMessagePatterns: []string{"some message"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy), message: "this is some message with critical error"})
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset restarts with RestartJobSet failure policy action (without RestartJob feature gate).", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.RestartJobSet,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
						matchJobRestarts(js, nil)
						matchJobRestartsCountTowardsMax(js, nil)
					},
				},
			},
		}),
		ginkgo.Entry("jobset keeps Active and withholds Suspended=True while previous-restart jobs are foreground-deleting", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).FailurePolicy(&jobset.FailurePolicy{MaxRestarts: 1})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						activeReplicatedJob(jobList, "replicated-job-b")
						failFirstMatchingJob(jobList, "replicated-job-a")
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						testutil.ExpectJobsDeletionTimestamp(ctx, k8sClient, js, testutil.NumExpectedJobs(js), timeout)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking Active >= 1 and Suspended != True while previous jobs have Active > 0")
						gomega.Consistently(func(g gomega.Gomega) {
							var cur jobset.JobSet
							g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &cur)).To(gomega.Succeed())
							g.Expect(apimeta.IsStatusConditionTrue(cur.Status.Conditions, string(jobset.JobSetSuspended))).To(gomega.BeFalse())
							var found *jobset.ReplicatedJobStatus
							for i := range cur.Status.ReplicatedJobsStatus {
								if cur.Status.ReplicatedJobsStatus[i].Name == "replicated-job-b" {
									found = &cur.Status.ReplicatedJobsStatus[i]
									break
								}
							}
							g.Expect(found).NotTo(gomega.BeNil())
							g.Expect(found.Active).To(gomega.BeNumerically(">=", 1))
						}, shortTimeout, interval).Should(gomega.Succeed())
					},
				},
				{
					checkJobCreation: func(js *jobset.JobSet) {
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
					},
					jobUpdateFn: func(jobList *batchv1.JobList) {
						for i := range jobList.Items {
							if jobList.Items[i].Labels[jobset.ReplicatedJobNameKey] == "replicated-job-b" {
								updateJobStatus(&jobList.Items[i], batchv1.JobStatus{
									Active:      0,
									Terminating: ptr.To[int32](1),
								})
							}
						}
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking Active >= 1 and Suspended != True while previous jobs have Terminating > 0")
						gomega.Consistently(func(g gomega.Gomega) {
							var cur jobset.JobSet
							g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &cur)).To(gomega.Succeed())
							g.Expect(apimeta.IsStatusConditionTrue(cur.Status.Conditions, string(jobset.JobSetSuspended))).To(gomega.BeFalse())
							var found *jobset.ReplicatedJobStatus
							for i := range cur.Status.ReplicatedJobsStatus {
								if cur.Status.ReplicatedJobsStatus[i].Name == "replicated-job-b" {
									found = &cur.Status.ReplicatedJobsStatus[i]
									break
								}
							}
							g.Expect(found).NotTo(gomega.BeNil())
							g.Expect(found.Active).To(gomega.BeNumerically(">=", 1))
						}, shortTimeout, interval).Should(gomega.Succeed())
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Active:    0,
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Active:    0,
								Suspended: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("jobset restarting condition transitions", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Name:                "Rule1",
								Action:              jobset.RestartJobSet,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: func(ctx context.Context, c client.Client, js *jobset.JobSet, timeout time.Duration) {
						testutil.JobSetActive(ctx, c, js, timeout)
						testutil.JobSetRestarting(ctx, c, js, metav1.ConditionTrue, "FailurePolicy_Rule1", timeout)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyAllJobs(jobList)
					},
					checkJobSetCondition: func(ctx context.Context, c client.Client, js *jobset.JobSet, timeout time.Duration) {
						testutil.JobSetRestarting(ctx, c, js, metav1.ConditionFalse, "JobsReady", timeout)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset restarts with RestartJobSet failure policy action (with RestartJob feature gate).", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.RestartJob, true)
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.RestartJobSet,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
						matchJobRestarts(js, nil)
						matchJobRestartsCountTowardsMax(js, nil)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset restarts with RestartJob failure policy action.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.RestartJob, true)

				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.RestartJob,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
						matchJobRestarts(js, []int32{1})
						matchJobRestartsCountTowardsMax(js, []int32{1})
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset restarts with RestartJobAndIgnoreMaxRestarts failure policy action.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.RestartJob, true)
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.RestartJobAndIgnoreMaxRestarts,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
						matchJobRestarts(js, []int32{1})
						matchJobRestartsCountTowardsMax(js, nil)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobs are restarted individually with Recreate strategy.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts:     1,
						RestartStrategy: jobset.Recreate,
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js)-1)
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking 3/4 jobs were recreated")
						gomega.Eventually(testutil.NumJobsByRestartAttempt, timeout, interval).
							WithArguments(ctx, k8sClient, js).
							Should(gomega.Equal(map[int]int{
								0: 1,
								1: testutil.NumExpectedJobs(js) - 1,
							}))
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						removeForegroundDeletionFinalizers(js, 1)
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking that all jobs were recreated")
						gomega.Eventually(testutil.NumJobsByRestartAttempt, timeout, interval).
							WithArguments(ctx, k8sClient, js).
							Should(gomega.Equal(map[int]int{
								// All 4 Jobs should exist on attempt index 1.
								1: 4,
							}))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobs are recreated after all Jobs are deleted with BlockingRecreate strategy.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts:     1,
						RestartStrategy: jobset.BlockingRecreate,
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js)-1)
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking 0/4 jobs were recreated since one job still needs to be finalized")
						gomega.Eventually(testutil.NumJobsByRestartAttempt, timeout, interval).
							WithArguments(ctx, k8sClient, js).
							Should(gomega.Equal(map[int]int{
								// One Job should should still exist on attempt index 0.
								0: 1,
							}))
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						ginkgo.By("removing foreground deletion finalizer from the last job")
						removeForegroundDeletionFinalizers(js, 1)
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking that all jobs were recreated")
						gomega.Eventually(testutil.NumJobsByRestartAttempt, timeout, interval).
							WithArguments(ctx, k8sClient, js).
							Should(gomega.Equal(map[int]int{
								// All 4 Jobs should exist on attempt index 1.
								1: 4,
							}))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset restarts with RestartJobSetAndIgnoreMaxRestarts failure policy action (without RestartJob feature gate).", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.RestartJobSetAndIgnoreMaxRestarts,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 2)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 3)
						matchJobSetRestartsCountTowardsMax(js, 0)
						matchJobRestarts(js, nil)
						matchJobRestartsCountTowardsMax(js, nil)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] jobset restarts with RestartJobSetAndIgnoreMaxRestarts failure policy action (with RestartJob feature gate).", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.RestartJob, true)
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.RestartJobSetAndIgnoreMaxRestarts,
								OnJobFailureReasons: []string{batchv1.JobReasonPodFailurePolicy},
							},
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 2)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJobWithOptions(&jobList.Items[0], &failJobOptions{reason: ptr.To(batchv1.JobReasonPodFailurePolicy)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 3)
						matchJobSetRestartsCountTowardsMax(js, 0)
						matchJobRestarts(js, nil)
						matchJobRestartsCountTowardsMax(js, nil)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] job fails and the parent replicated job is contained in TargetReplicatedJobs.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:               jobset.FailJobSet,
								OnJobFailureReasons:  []string{batchv1.JobReasonFailedIndexes},
								TargetReplicatedJobs: []string{"replicated-job-b"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-b", &failJobOptions{reason: ptr.To(batchv1.JobReasonFailedIndexes)})
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] job fails and the parent replicated job is not contained in TargetReplicatedJobs.", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:               jobset.FailJobSet,
								OnJobFailureReasons:  []string{batchv1.JobReasonBackoffLimitExceeded},
								TargetReplicatedJobs: []string{"replicated-job-a"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-b", &failJobOptions{reason: ptr.To(batchv1.JobReasonBackoffLimitExceeded)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] failure policy rules order verification test 1", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:               jobset.FailJobSet,
								OnJobFailureReasons:  []string{batchv1.JobReasonMaxFailedIndexesExceeded},
								TargetReplicatedJobs: []string{"replicated-job-a"},
							},
							{
								Action:               jobset.RestartJobSet,
								OnJobFailureReasons:  []string{batchv1.JobReasonMaxFailedIndexesExceeded},
								TargetReplicatedJobs: []string{"replicated-job-a"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-a", &failJobOptions{reason: ptr.To(batchv1.JobReasonMaxFailedIndexesExceeded)})
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 0)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] failure policy rules order verification test 2", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:               jobset.RestartJobSet,
								OnJobFailureReasons:  []string{batchv1.JobReasonMaxFailedIndexesExceeded},
								TargetReplicatedJobs: []string{"replicated-job-a"},
							},
							{
								Action:               jobset.FailJobSet,
								OnJobFailureReasons:  []string{batchv1.JobReasonMaxFailedIndexesExceeded},
								TargetReplicatedJobs: []string{"replicated-job-a"},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-a", &failJobOptions{reason: ptr.To(batchv1.JobReasonMaxFailedIndexesExceeded)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
			},
		}),
		ginkgo.Entry("[failure policy] failure policy rules order verification test 3", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:               jobset.RestartJobSetAndIgnoreMaxRestarts,
								OnJobFailureReasons:  []string{batchv1.JobReasonMaxFailedIndexesExceeded},
								TargetReplicatedJobs: []string{"replicated-job-a"},
							},
							{
								Action:               jobset.FailJobSet,
								OnJobFailureReasons:  []string{},
								TargetReplicatedJobs: []string{},
							},
						},
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-a", &failJobOptions{reason: ptr.To(batchv1.JobReasonMaxFailedIndexesExceeded)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 1)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-a", &failJobOptions{reason: ptr.To(batchv1.JobReasonMaxFailedIndexesExceeded)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 2)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJobWithOptions(jobList, "replicated-job-a", &failJobOptions{reason: ptr.To(batchv1.JobReasonMaxFailedIndexesExceeded)})
					},
					checkJobSetCondition: testutil.JobSetActive,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 3)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failFirstMatchingJob(jobList, "replicated-job-b")
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetRestarts(js, 3)
						matchJobSetRestartsCountTowardsMax(js, 0)
					},
				},
			},
		}),
		ginkgo.Entry("job succeeds after one failure", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{
						MaxRestarts: 1,
					})
			},
			steps: []*step{
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						completeJob(&jobList.Items[0])
						failJob(&jobList.Items[1])
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("jobset created in suspended state", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					Suspend(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("Check ReplicatedJobStatus for suspend")
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("resume a suspended jobset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					// K8s 1.36+ requires the Suspended condition to be set on Jobs
					// before pod template fields can be modified (MutableSchedulingDirectivesForSuspendedJobs).
					// Simulate kube-controller-manager Job controller behavior since envtest doesn't run it.
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						updatePodTemplates(js, podTemplateUpdates)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("Check ReplicatedJobStatus for suspend")
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking jobs have expected node selectors")
						gomega.Eventually(checkPodTemplateUpdates, timeout, interval).WithArguments(js, podTemplateUpdates).Should(gomega.Equal(true))
					},
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Succeeded: 3,
							},
							{
								Name:      "replicated-job-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("resuming twice with different scheduling directives does not leave stale directives on child jobs", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					// First admission: inject flavor A scheduling directives while suspended.
					jobSetUpdateFn: func(js *jobset.JobSet) {
						updatePodTemplates(js, podTemplateUpdates)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						ginkgo.By("checking jobs carry flavor A directives")
						gomega.Eventually(checkPodTemplateUpdates, timeout, interval).WithArguments(js, podTemplateUpdates).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
				{
					// Eviction: suspend the jobset again.
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended again")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					// Second admission: the JobSet template now carries only flavor B
					// directives (Kueue restores the template on eviction, then injects
					// the directives of the newly assigned flavor).
					jobSetUpdateFn: func(js *jobset.JobSet) {
						updatePodTemplates(js, podTemplateUpdatesFlavorB)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						ginkgo.By("checking jobs carry flavor B directives")
						gomega.Eventually(checkPodTemplateUpdates, timeout, interval).WithArguments(js, podTemplateUpdatesFlavorB).Should(gomega.Equal(true))
						ginkgo.By("checking flavor A directives were removed from child jobs")
						gomega.Eventually(checkStaleDirectivesRemoved, timeout, interval).WithArguments(js, podTemplateUpdates).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
			},
		}),
		ginkgo.Entry("resume a suspended jobset with mutated container resources", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				// Container resource mutation for suspended JobSets is gated behind the
				// MutablePodResourcesForSuspendedJobSets feature gate.
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, true)
				return testJobSet(ns).Suspend(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					// K8s 1.36+ requires the Suspended condition to be set on Jobs
					// before pod template fields can be modified (MutableSchedulingDirectivesForSuspendedJobs).
					// Simulate kube-controller-manager Job controller behavior since envtest doesn't run it.
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						updatePodTemplates(js, podTemplateResourceUpdates)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking jobs have the mutated container resources")
						gomega.Eventually(checkPodTemplateUpdates, timeout, interval).WithArguments(js, podTemplateResourceUpdates).Should(gomega.Equal(true))
					},
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
			},
		}),
		ginkgo.Entry("resume a suspended jobset with ExecutionAttemptsTracking disabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ExecutionAttemptsTracking, false)
				return testJobSet(ns).Suspend(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					// K8s 1.36+ requires the Suspended condition to be set on Jobs
					// before pod template fields can be modified (MutableSchedulingDirectivesForSuspendedJobs).
					// Simulate kube-controller-manager Job controller behavior since envtest doesn't run it.
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						updatePodTemplates(js, podTemplateUpdates)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("Check ReplicatedJobStatus for suspend")
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchNoExecutionAttempts(js)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking jobs have the updated pod template fields")
						gomega.Eventually(checkPodTemplateUpdates, timeout, interval).WithArguments(js, podTemplateUpdates).Should(gomega.Equal(true))
					},
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Succeeded: 3,
							},
							{
								Name:      "replicated-job-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("suspend and resume a running jobset with ExecutionAttemptsTracking enabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ExecutionAttemptsTracking, true)
				return testJobSet(ns).Suspend(false)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
				},
				{
					jobUpdateFn: startAllJobs,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					// Simulate kube-controller-manager Job controller behavior
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchJobSetExecutionAttempts(js, 1)
						matchChildJobsExecutionAttempts(js, 1)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
			},
		}),
		ginkgo.Entry("multiple suspend and resume cycles with ExecutionAttemptsTracking enabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ExecutionAttemptsTracking, true)
				return testJobSet(ns).Suspend(false)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
				},
				{
					jobUpdateFn: startAllJobs,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					// Simulate kube-controller-manager Job controller behavior
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchJobSetExecutionAttempts(js, 1)
						matchChildJobsExecutionAttempts(js, 1)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
				{
					// Second cycle
					jobUpdateFn: startAllJobs,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchJobSetExecutionAttempts(js, 2)
						matchChildJobsExecutionAttempts(js, 2)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
			},
		}),
		ginkgo.Entry("upgrade migration: running jobset with nil ExecutionAttempts and Restarts > 0 initializes ExecutionAttempts to Restarts", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ExecutionAttemptsTracking, true)
				return testJobSet(ns).Suspend(false)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						for i := range jobList.Items {
							jobList.Items[i].Labels[constants.RestartsKey] = "1"
							gomega.Expect(k8sClient.Update(ctx, &jobList.Items[i])).To(gomega.Succeed())
						}
					},
					jobSetUpdateFn: func(js *jobset.JobSet) {
						gomega.Eventually(func(g gomega.Gomega) {
							g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), js)).To(gomega.Succeed())
							js.Status.Restarts = 1
							js.Status.ExecutionAttempts = nil
							g.Expect(k8sClient.Status().Update(ctx, js)).To(gomega.Succeed())
						}, timeout, interval).Should(gomega.Succeed())
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetExecutionAttempts(js, 1)
					},
				},
			},
		}),
		ginkgo.Entry("child job deleted while suspended is recreated on resume with correct ExecutionAttempts", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ExecutionAttemptsTracking, true)
				return testJobSet(ns).Suspend(false)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
				},
				{
					jobUpdateFn: startAllJobs,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					// Delete one child job while suspended
					jobUpdateFn: func(jobList *batchv1.JobList) {
						if len(jobList.Items) > 0 {
							foregroundPolicy := metav1.DeletePropagationForeground
							gomega.Expect(k8sClient.Delete(ctx, &jobList.Items[0], &client.DeleteOptions{PropagationPolicy: &foregroundPolicy})).To(gomega.Succeed())
						}
					},
					checkJobSetState: func(js *jobset.JobSet) {
						removeForegroundDeletionFinalizers(js, 1)
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchJobSetExecutionAttempts(js, 1)
						matchChildJobsExecutionAttempts(js, 1)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
			},
		}),
		ginkgo.Entry("initially suspended jobset: execution attempts nil while suspended, 0 on first resume, 1 on second resume", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ExecutionAttemptsTracking, true)
				return testJobSet(ns).Suspend(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended and ExecutionAttempts is nil")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
						matchNoExecutionAttempts(js)
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					// Simulate kube-controller-manager Job controller behavior
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended and ExecutionAttempts is 0 on first execution")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchJobSetExecutionAttempts(js, 0)
						matchChildJobsExecutionAttempts(js, 0)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
				{
					jobUpdateFn: startAllJobs,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, true)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, true).Should(gomega.Equal(true))
					},
					checkJobSetCondition: testutil.JobSetSuspended,
				},
				{
					jobUpdateFn: setJobsSuspendedCondition,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended and ExecutionAttempts is incremented to 1")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
						matchJobSetExecutionAttempts(js, 1)
						matchChildJobsExecutionAttempts(js, 1)
					},
					checkJobSetCondition: testutil.JobSetResumed,
				},
			},
		}),
		ginkgo.Entry("service deleted", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns)
			},
			steps: []*step{
				{
					checkJobSetState: checkExpectedServices,
				},
				{
					// Fetch headless service created for replicated job and delete it.
					jobSetUpdateFn: func(js *jobset.JobSet) {
						var svc corev1.Service
						gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: controllers.GetSubdomain(js), Namespace: js.Namespace}, &svc)).To(gomega.Succeed())
						gomega.Expect(k8sClient.Delete(ctx, &svc)).To(gomega.Succeed())
					},
					// Service should be recreated during reconciliation.
					checkJobSetState: checkExpectedServices,
				},
			},
		}),
		ginkgo.Entry("jobset with VolumeClaimPolicies should create two PVC with Delete and Retain policies", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("volume-test", ns.Name).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll}).
					EnableDNSHostnames(true).
					VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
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
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume-retain",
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
					}).
					ReplicatedJob(testing.MakeReplicatedJob("worker").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(corev1.PodSpec{
								RestartPolicy: "Never",
								Containers: []corev1.Container{
									{
										Name:  "test-container",
										Image: "busybox:latest",
										VolumeMounts: []corev1.VolumeMount{
											{
												Name:      "test-volume",
												MountPath: "/data",
											},
											{
												Name:      "test-volume-retain",
												MountPath: "/data-retain",
											},
										},
									},
								},
							}).
							Obj()).
						Replicas(1).
						Obj())
			},
			steps: []*step{
				{
					checkJobSetState: checkExpectedPVCs,
				},
				{
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						ginkgo.By("deleting the JobSet")
						namespace := js.Namespace
						gomega.Expect(k8sClient.Delete(ctx, js)).To(gomega.Succeed())

						ginkgo.By("manually deleting PVCs with JobSet OwnerReference")
						var pvcList corev1.PersistentVolumeClaimList
						gomega.Expect(k8sClient.List(ctx, &pvcList, client.InNamespace(namespace))).To(gomega.Succeed())
						for i := range pvcList.Items {
							pvc := &pvcList.Items[i]
							// Envtest doesn't support garage collection.
							if len(pvc.OwnerReferences) > 0 {
								// Remove finalizers to allow deletion in envtest.
								pvc.Finalizers = []string{}
								gomega.Expect(k8sClient.Update(ctx, pvc)).To(gomega.Succeed())
								gomega.Expect(k8sClient.Delete(ctx, pvc)).To(gomega.Succeed())
							}
						}

						ginkgo.By("checking that only the PVC with Retain policy still exists")
						gomega.Eventually(func() ([]string, error) {
							var pvcList corev1.PersistentVolumeClaimList
							if err := k8sClient.List(ctx, &pvcList, client.InNamespace(namespace)); err != nil {
								return nil, err
							}
							var pvcNames []string
							for _, pvc := range pvcList.Items {
								pvcNames = append(pvcNames, pvc.Name)
							}
							return pvcNames, nil
						}, timeout, interval).Should(gomega.ConsistOf(gomega.ContainSubstring("test-volume-retain")))

						ginkgo.By("creating a new JobSet that mounts the retained PVC")
						newJobSetName := "volume-test-2"
						newJS := testing.MakeJobSet(newJobSetName, namespace).
							SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll}).
							VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
								{
									Templates: []corev1.PersistentVolumeClaim{
										{
											ObjectMeta: metav1.ObjectMeta{
												Name: "test-volume-retain",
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
							}).
							ReplicatedJob(testing.MakeReplicatedJob("worker").
								Job(testing.MakeJobTemplate("job", namespace).
									PodSpec(corev1.PodSpec{
										RestartPolicy: "Never",
										Containers: []corev1.Container{
											{
												Name:  "test-container",
												Image: "busybox:latest",
												VolumeMounts: []corev1.VolumeMount{
													{
														Name:      "test-volume-retain",
														MountPath: "/data-retain",
													},
												},
											},
										},
									}).
									Obj()).
								Replicas(1).
								Obj()).
							Obj()

						gomega.Expect(k8sClient.Create(ctx, newJS)).To(gomega.Succeed())

						ginkgo.By("verifying the new JobSet jobs are created successfully")
						gomega.Eventually(testutil.NumJobs, timeout, interval).
							WithArguments(ctx, k8sClient, newJS).
							Should(gomega.Equal(testutil.NumExpectedJobs(newJS)))

						ginkgo.By("completing jobs in the second JobSet")
						gomega.Eventually(func() error {
							var jobList batchv1.JobList
							if err := k8sClient.List(ctx, &jobList, client.InNamespace(namespace)); err != nil {
								return err
							}
							for i := range jobList.Items {
								completeJob(&jobList.Items[i])
							}
							return nil
						}, timeout, interval).Should(gomega.Succeed())

						ginkgo.By("verifying the second JobSet completes successfully")
						var js2 jobset.JobSet
						gomega.Eventually(func() error {
							return k8sClient.Get(ctx, types.NamespacedName{
								Name:      newJobSetName,
								Namespace: namespace,
							}, &js2)
						}, timeout, interval).Should(gomega.Succeed())

						testutil.JobSetCompleted(ctx, k8sClient, &js2, timeout)
					},
				},
			},
		}),
		ginkgo.Entry("suspended jobset with VolumeClaimPolicies should create PVCs", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("volume-test", ns.Name).
					Suspend(true).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll}).
					EnableDNSHostnames(true).
					VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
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
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					}).
					ReplicatedJob(testing.MakeReplicatedJob("worker").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(corev1.PodSpec{
								RestartPolicy: "Never",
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
						Replicas(1).
						Obj())
			},
			steps: []*step{
				{
					checkJobSetState: checkExpectedPVCs,
				},
			},
		}),
		ginkgo.Entry("update replicatedJobsStatuses after all jobs succeed", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				{
					jobUpdateFn:          completeAllJobs,
					checkJobSetCondition: testutil.JobSetCompleted,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(func() bool {
							gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, js)).To(gomega.Succeed())
							return checkJobSetReplicatedJobsStatus(js)
						}, timeout, interval).Should(gomega.Equal(true))
					},
				},
			},
		}),
		ginkgo.Entry("jobset replicatedJobsStatuses should create and update", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(false)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
				},
				{
					jobUpdateFn: makeAllJobsReady,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(func() bool {
							gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, js)).To(gomega.Succeed())
							return checkJobSetReplicatedJobsStatus(js)
						}, timeout, interval).Should(gomega.Equal(true))
					},
				},
			},
		}),
		ginkgo.Entry("active jobs are deleted after jobset succeeds", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					SuccessPolicy(&jobset.SuccessPolicy{
						Operator:             jobset.OperatorAny,
						TargetReplicatedJobs: []string{}, // applies to all replicatedJobs
					})
			},
			steps: []*step{
				// Complete a job, and ensure JobSet completes based on 'any' success policy.
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						completeJob(&jobList.Items[1])
					},
					checkJobSetCondition: testutil.JobSetCompleted,
				},
				// Remove foreground deletion finalizers.
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// Completed jobs are not marked for deletion if the JobSet is completed,
						// so we expect the number of foreground deletion finalizers to equal
						// total jobs - 1.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js)-1)
					},
				},
				// Ensure remaining active jobs are deleted.
				{
					checkJobSetState: func(js *jobset.JobSet) {
						checkNoActiveJobs(js, 1)
					},
				},
			},
		}),
		ginkgo.Entry("active jobs are deleted after jobset fails", &testCase{
			makeJobSet: testJobSet,
			steps: []*step{
				// Fail a job to trigger jobset failure.
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						failJob(&jobList.Items[0])
					},
					checkJobSetCondition: testutil.JobSetFailed,
				},
				// Remove foreground deletion finalizers.
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js)-1)
					},
				},
				// Ensure remaining active jobs are deleted.
				{
					checkJobSetState: func(js *jobset.JobSet) {
						checkNoActiveJobs(js, 1)
					},
				},
			},
		}),
		ginkgo.Entry("jobset using generateName with enableDNSHostnames should have headless service name set to the jobset name", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).SetGenerateName("name-prefix").EnableDNSHostnames(true)
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(func() error {
							return k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &corev1.Service{})
						}, timeout, interval).Should(gomega.Succeed())
					},
				},
			},
		}),
		ginkgo.Entry("startupPolicy with InOrder; suspend should keep jobs suspended", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(true).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					})
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("startupPolicy with AnyOrder; suspend should keep jobs suspended", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(true).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.AnyOrder,
					})
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("startupPolicy with AnyOrder; resume suspended JobSet", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(true).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.AnyOrder,
					})
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are not suspended")
						gomega.Eventually(matchJobsSuspendState, timeout, interval).WithArguments(js, false).Should(gomega.Equal(true))
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 0,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 0,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("startupPolicy with InOrder; resume suspended JobSet", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Suspend(true).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					})
			},
			steps: []*step{
				// Ensure replicated job statuses report all child jobs are suspended.
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 1,
							},
						})
					},
				},
				// Resume jobset. Only first replicated job should be unsuspended due to in-order
				// startup policy.
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Suspended: 3,
							},
							{
								Name:      "replicated-job-a",
								Suspended: 0,
							},
						})
					},
				},
				// Update first replicatedJob so all its child jobs are ready. This will allow
				// the next replicatedJob to proceed.
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-a")
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "replicated-job-b",
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyNotFinished,
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-b")
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "replicated-job-b",
								Ready:     3,
								Active:    3,
								Suspended: 0,
							},
							{
								Name:      "replicated-job-a",
								Ready:     1,
								Active:    1,
								Suspended: 0,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyComplete,
				},
			},
		}),
		ginkgo.Entry("startupPolicy InOrder; replicated-job-a not ready then replicated-job-b should not run", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					})
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					// First update
					// Replicated-Job-A should be created.
					// Startup Policy Condition is set
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyNotFinished,
				},
				{
					// Second update
					// Set Replicated-Job-A to ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-a")
					},
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "replicated-job-b",
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
				},
				{
					// Set replicated-job-b to all active but not ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						activeReplicatedJob(jobList, "replicated-job-b")
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:   "replicated-job-b",
								Active: 3,
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyNotFinished,
				},
				{
					// Set replicated-job-b to all ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-b")
					},
				},
				{
					// Final state
					// all jobs are ready
					// startup policy condition is set to true
					// and number of jobs equals total
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:   "replicated-job-b",
								Ready:  3,
								Active: 3,
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyComplete,
				},
			},
		}),
		ginkgo.Entry("startupPolicy with InOrder; success policy restart; replicated-job-a ready than replicated-job-b should run", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).
					FailurePolicy(&jobset.FailurePolicy{MaxRestarts: 1}).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					})
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "replicated-job-b",
							},
							{
								Name: "replicated-job-a",
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyNotFinished,
				},
				{
					// Second update
					// Set Replicated-Job-A to ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-a")
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "replicated-job-b",
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
				},
				{
					// Set replicated-job-b to all ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-b")
					},
				},
				{
					// Final state
					// all jobs are ready
					// startup policy condition is set to true
					// and number of jobs equals total
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:   "replicated-job-b",
								Ready:  3,
								Active: 3,
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyComplete,
				},
				{
					jobUpdateFn: func(jobList *batchv1.JobList) {
						completeJob(&jobList.Items[0])
						failJob(&jobList.Items[1])
					},
				},
				{
					jobSetUpdateFn: func(js *jobset.JobSet) {
						// For a restart, all jobs will be deleted and recreated, so we expect a
						// foreground deletion finalizer for every job.
						removeForegroundDeletionFinalizers(js, testutil.NumExpectedJobs(js))
					},
				},
				{
					// recreate and redo startup policy
					// Set Replicated-Job-A to ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-a")
					},
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "replicated-job-b",
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyNotFinished,
				},
				{
					// Set replicated-job-b to ready
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "replicated-job-b")
					},
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:   "replicated-job-b",
								Ready:  3,
								Active: 3,
							},
							{
								Name:   "replicated-job-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
					checkJobSetCondition: testutil.JobSetStartupPolicyComplete,
				},
				{
					checkJobSetState: func(js *jobset.JobSet) {
						ginkgo.By("checking all jobs are recreated")
						gomega.Eventually(checkJobsRecreated, timeout, interval).WithArguments(js, 1).Should(gomega.Equal(true))
					},
				},
			},
		}),
		ginkgo.Entry("jobset with coordinator set should have annotation and label set on all jobs", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testJobSet(ns).Coordinator(&jobset.Coordinator{
					ReplicatedJob: "replicated-job-a",
					JobIndex:      0,
					PodIndex:      0,
				})
			},
			steps: []*step{
				{
					checkJobSetState: func(js *jobset.JobSet) {
						gomega.Eventually(func() (bool, error) {
							expectedCoordinator := fmt.Sprintf("%s-%s-%d-%d.%s", "test-js", "replicated-job-a", 0, 0, "test-js")
							return checkCoordinator(js, expectedCoordinator)
						}, timeout, interval).Should(gomega.BeTrue())
					},
				},
			},
		}),
		ginkgo.Entry("DependsOn: rjob-b depends on ready status of rjob-a", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(3).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-a",
								Status: jobset.DependencyReady,
							},
						}).
						Obj())
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					// First check.
					// Replicated-Job-A must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Set the Replicated-Job-A status to ready.
					// Replicated-Job-B depends on ready status of Replicated-Job-A
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "rjob-a")
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-b",
							},
							{
								Name:   "rjob-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
				},
				{
					// Second check.
					// Number of Jobs created must be 4.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 4
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
				},
				{
					// Final check.
					// Update the Replicated-Job-B status to ready.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "rjob-b")
					},
					// All Jobs must be in the ready status.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:   "rjob-b",
								Ready:  3,
								Active: 3,
							},
							{
								Name:   "rjob-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("DependsOn: rjob-b depends on complete status of rjob-a, and rjob-c depends on ready status of rjob-b", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-a",
								Status: jobset.DependencyComplete,
							},
						}).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-c").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(3).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-b",
								Status: jobset.DependencyReady,
							},
						}).
						Obj())
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					// First check.
					// Replicated-Job-A must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Set the Replicated-Job-A status to complete.
					// Replicated-Job-B depends on complete status of Replicated-Job-A
					jobUpdateFn: func(jobList *batchv1.JobList) {
						completeJob(&jobList.Items[0])
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-c",
							},
							{
								Name: "rjob-b",
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
				{
					// Second check.
					// Replicated-Job-A and Replicated-Job-B must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 2
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Set the Replicated-Job-B status to ready.
					// Replicated-Job-C depends on ready status of Replicated-Job-B
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "rjob-b")
					},
				},
				{
					// Third check.
					// Replicated-Job-A, Replicated-Job-B, and Replicated-Job-C must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 5
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-c",
							},
							{
								Name:   "rjob-b",
								Ready:  1,
								Active: 1,
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
				{
					// Final check.
					// Complete all Jobs.
					jobUpdateFn: completeAllJobs,
					// All Jobs must be in the succeeded status.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "rjob-c",
								Succeeded: 3,
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("DependsOn: rjob-c depends on complete status of rjob-a and rjob-b", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-c").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(3).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-a",
								Status: jobset.DependencyComplete,
							},
							{
								Name:   "rjob-b",
								Status: jobset.DependencyComplete,
							},
						}).
						Obj())
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					// First check.
					// Replicated-Job-A and Replicated-Job-B must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 2
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Set the Replicated-Job-A and Replicated-Job-B status to complete.
					// Replicated-Job-C depends on complete status of Replicated-Job-A and Replicated-Job-B
					jobUpdateFn: func(jobList *batchv1.JobList) {
						completeJob(&jobList.Items[0])
						completeJob(&jobList.Items[1])
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-c",
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
				{
					// Second check.
					// Replicated-Job-A, Replicated-Job-B, and Replicated-Job-C must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 5
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-c",
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
				{
					// Final check.
					// Complete all Jobs.
					jobUpdateFn: completeAllJobs,
					// All Jobs must be in the succeeded status.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "rjob-c",
								Succeeded: 3,
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("DependsOn: rjob-c depends on ready status of rjob-a and complete status of rjob-b", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-c").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(3).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-a",
								Status: jobset.DependencyReady,
							},
							{
								Name:   "rjob-b",
								Status: jobset.DependencyComplete,
							},
						}).
						Obj())
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					// First check.
					// Replicated-Job-A and Replicated-Job-B must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 2
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Set the Replicated-Job-A status to ready and Replicated-Job-B status to complete.
					// Replicated-Job-C depends on ready status of Replicated-Job-A and complete status of Replicated-Job-B
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "rjob-a")
						completeJob(&jobList.Items[1])
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-c",
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:   "rjob-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
				},
				{
					// Second check.
					// Replicated-Job-A, Replicated-Job-B, and Replicated-Job-C must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 5
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-c",
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:   "rjob-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
				},
				{
					// Final check.
					// Complete all Jobs.
					jobUpdateFn: completeAllJobs,
					// All Jobs must be in the succeeded status.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "rjob-c",
								Succeeded: 3,
							},
							{
								Name:      "rjob-b",
								Succeeded: 1,
							},
							{
								Name:      "rjob-a",
								Succeeded: 1,
							},
						})
					},
				},
			},
		}),
		ginkgo.Entry("DependsOn: resume suspended JobSet when rjob-b depends on ready status of rjob-a", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(1).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
						Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
						Replicas(3).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-a",
								Status: jobset.DependencyReady,
							},
						}).
						Obj()).
					Suspend(true)
			},
			skipCreationCheck: true,
			steps: []*step{
				{
					// Ensure that Replicated-Job-A is suspended.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-b",
							},
							{
								Name:      "rjob-a",
								Suspended: 1,
							},
						})
					},
				},
				{
					// Resume the JobSet.
					jobSetUpdateFn: func(js *jobset.JobSet) {
						suspendJobSet(js, false)
					},
					// Only the Replicated-Job-A should be unsuspended due to DependsOn order.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name: "rjob-b",
							},
							{
								Name:      "rjob-a",
								Suspended: 0,
							},
						})
					},
				},
				{
					// The Replicated-Job-A must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 1
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Update the Replicated-Job-A to the ready status.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "rjob-a")
					},
				},
				{
					// The Replicated-Job-A and Replicated-Job-B must be created.
					checkJobCreation: func(js *jobset.JobSet) {
						expectedStarts := 4
						gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(expectedStarts))
					},
					// Replicated-Job-B must be unsuspended.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "rjob-b",
								Suspended: 0,
							},
							{
								Name:   "rjob-a",
								Ready:  1,
								Active: 1,
							},
						})
					},
				},
				{
					// Update the Replicated-Job-B to the ready status.
					jobUpdateFn: func(jobList *batchv1.JobList) {
						readyReplicatedJob(jobList, "rjob-b")
					},
					// Replicated-Job-A and Replicated-Job-B must have the correct statuses.
					checkJobSetState: func(js *jobset.JobSet) {
						matchJobSetReplicatedStatus(js, []jobset.ReplicatedJobStatus{
							{
								Name:      "rjob-b",
								Ready:     3,
								Active:    3,
								Suspended: 0,
							},
							{
								Name:      "rjob-a",
								Ready:     1,
								Active:    1,
								Suspended: 0,
							},
						})
					},
				},
			},
		}),
	)

	ginkgo.It("preserves an existing PVC and creates the remaining claims and Jobs", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "jobset-ns-"}}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
		ginkgo.DeferCleanup(func() error { return testutil.DeleteNamespace(ctx, k8sClient, ns) })

		template := corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "existing"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		missing := template.DeepCopy()
		missing.Name = "missing"
		js := testJobSet(ns).VolumeClaimPolicies([]jobset.VolumeClaimPolicy{{
			Templates: []corev1.PersistentVolumeClaim{template, *missing},
		}}).Obj()

		existing := template.DeepCopy()
		existing.Name = controllers.GeneratePVCName(js.Name, template.Name)
		existing.Namespace = ns.Name
		gomega.Expect(k8sClient.Create(ctx, existing)).To(gomega.Succeed())
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())

		gomega.Eventually(testutil.NumJobs, timeout, interval).
			WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
		key := types.NamespacedName{Namespace: ns.Name, Name: controllers.GeneratePVCName(js.Name, missing.Name)}
		gomega.Expect(k8sClient.Get(ctx, key, &corev1.PersistentVolumeClaim{})).To(gomega.Succeed())

		var current corev1.PersistentVolumeClaim
		gomega.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(existing), &current)).To(gomega.Succeed())
		gomega.Expect(current.UID).To(gomega.Equal(existing.UID))
		gomega.Expect(current.ResourceVersion).To(gomega.Equal(existing.ResourceVersion))
	})

	ginkgo.When("A JobSet is managed by another controller", ginkgo.Ordered, func() {
		var (
			ctx context.Context
			ns  *corev1.Namespace
			js  *jobset.JobSet
		)
		ginkgo.BeforeAll(func() {
			ctx = context.Background()
			// Create test namespace for each entry.
			ns = &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "jobset-ns-",
				},
			}
			gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

			js = testJobSet(ns).SetGenerateName("name-prefix").ManagedBy("other-controller").Obj()

			ginkgo.By(fmt.Sprintf("creating jobSet %s/%s", js.Name, js.Namespace))
			gomega.Eventually(func() error {
				return k8sClient.Create(ctx, js)
			}, timeout, interval).Should(gomega.Succeed())
		})

		ginkgo.AfterAll(func() {
			gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
		})

		ginkgo.It("Should not create any jobs for it, while suspended", func() {
			var jobList batchv1.JobList
			gomega.Consistently(func(g gomega.Gomega) {
				g.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).To(gomega.Succeed())
				g.Expect(len(jobList.Items)).To(gomega.BeZero())
			}, timeout, interval).Should(gomega.Succeed())
		})

		ginkgo.It("Should not create any jobs for it, when unsuspended", func() {
			var jobList batchv1.JobList
			ginkgo.By("Unsuspending the JobSet", func() {
				updatedJs := &jobset.JobSet{}

				gomega.Eventually(func(g gomega.Gomega) {
					g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), updatedJs)).To(gomega.Succeed())
					updatedJs.Spec.Suspend = ptr.To(false)
					g.Expect(k8sClient.Update(ctx, updatedJs)).To(gomega.Succeed())

				}).Should(gomega.Succeed())
			})

			gomega.Consistently(func(g gomega.Gomega) {
				g.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).To(gomega.Succeed())
				g.Expect(len(jobList.Items)).To(gomega.BeZero())
			}, timeout, interval).Should(gomega.Succeed())
		})

		ginkgo.It("Updates to its status are preserved", func() {
			updatedJs := &jobset.JobSet{}
			wantStatus := jobset.JobSetStatus{
				Conditions: []metav1.Condition{
					{
						Type:               string(jobset.JobSetFailed),
						Status:             metav1.ConditionFalse,
						Reason:             "ByTest",
						LastTransitionTime: metav1.Now(),
					},
				},
				Restarts: 1,
				ReplicatedJobsStatus: []jobset.ReplicatedJobStatus{
					{
						Name:      "replicated-job-a",
						Ready:     2,
						Succeeded: 3,
						Failed:    4,
						Active:    5,
						Suspended: 6,
					},
				},
			}

			ginkgo.By("Updating the JobSet status", func() {
				gomega.Eventually(func(g gomega.Gomega) {
					g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), updatedJs)).To(gomega.Succeed())
					updatedJs.Status = wantStatus
					g.Expect(k8sClient.Status().Update(ctx, updatedJs)).To(gomega.Succeed())

				}).Should(gomega.Succeed())
			})

			gomega.Consistently(func(g gomega.Gomega) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), updatedJs)).To(gomega.Succeed())
				g.Expect(updatedJs.Status).To(gomega.BeComparableTo(wantStatus, cmpopts.IgnoreFields(metav1.Condition{}, "LastTransitionTime")))
			}, timeout, interval).Should(gomega.Succeed())
		})
	})

	ginkgo.When("A JobSet managed by another controller has TTLSecondsAfterFinished configured", func() {
		var ns *corev1.Namespace

		ginkgo.BeforeEach(func() {
			ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "jobset-ns-"}}
			gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
		})
		ginkgo.AfterEach(func() {
			gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
		})

		// markExternallyCompleted simulates the external controller writing a terminal
		// condition, since the built-in controller does not manage status for these JobSets.
		markExternallyCompleted := func(js *jobset.JobSet) {
			gomega.Eventually(func(g gomega.Gomega) {
				fresh := &jobset.JobSet{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), fresh)).To(gomega.Succeed())
				fresh.Status.Conditions = []metav1.Condition{{
					Type:               string(jobset.JobSetCompleted),
					Status:             metav1.ConditionTrue,
					Reason:             "ByTest",
					Message:            "completed by external controller",
					LastTransitionTime: metav1.Now(),
				}}
				g.Expect(k8sClient.Status().Update(ctx, fresh)).To(gomega.Succeed())
			}, timeout, interval).Should(gomega.Succeed())
		}

		ginkgo.It("should delete the JobSet after the ttl expires once the external controller marks it terminal", func() {
			js := testJobSet(ns).ManagedBy("other-controller").TTLSecondsAfterFinished(2).Obj()
			gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())

			ginkgo.By("verifying the built-in controller creates no child jobs for it")
			gomega.Consistently(func(g gomega.Gomega) {
				var jobList batchv1.JobList
				g.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(ns.Name))).To(gomega.Succeed())
				g.Expect(jobList.Items).To(gomega.BeEmpty())
			}, shortTimeout, interval).Should(gomega.Succeed())

			markExternallyCompleted(js)

			ginkgo.By("expecting the JobSet to be deleted after the ttl passes")
			gomega.Eventually(func() bool {
				var fresh jobset.JobSet
				err := k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &fresh)
				return apierrors.IsNotFound(err) || (err == nil && !fresh.DeletionTimestamp.IsZero())
			}, timeout, interval).Should(gomega.BeTrue())
		})

		ginkgo.It("should retain a terminal JobSet that has no ttl configured", func() {
			js := testJobSet(ns).ManagedBy("other-controller").Obj()
			gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())

			markExternallyCompleted(js)

			ginkgo.By("verifying the JobSet is retained")
			gomega.Consistently(func(g gomega.Gomega) {
				var fresh jobset.JobSet
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &fresh)).To(gomega.Succeed())
				g.Expect(fresh.DeletionTimestamp.IsZero()).To(gomega.BeTrue())
			}, shortTimeout, interval).Should(gomega.Succeed())
		})
	})

	ginkgo.When("A JobSet is created with TTLSecondsAfterFinished configured and reaches terminal state", func() {
		ginkgo.It("JobSet controller should delete it after configured ttl duration passes", func() {
			// Create test namespace for each entry.
			ns1 := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "jobset-ns-",
				},
			}
			ns2 := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "jobset-ns-",
				},
			}

			gomega.Expect(k8sClient.Create(ctx, ns1)).To(gomega.Succeed())
			gomega.Expect(k8sClient.Create(ctx, ns2)).To(gomega.Succeed())

			defer func() {
				gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns1)).To(gomega.Succeed())
				gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns2)).To(gomega.Succeed())
			}()
			// Create JobSet.
			js1 := testJobSet(ns1).TTLSecondsAfterFinished(2).Obj()
			js2 := testJobSet(ns2).Obj()

			// Verify jobsets created successfully.
			ginkgo.By(fmt.Sprintf("creating jobSet %s/%s", js1.Name, js1.Namespace))
			gomega.Expect(k8sClient.Create(ctx, js1)).Should(gomega.Succeed())
			ginkgo.By(fmt.Sprintf("creating jobSet %s/%s", js2.Name, js2.Namespace))
			gomega.Expect(k8sClient.Create(ctx, js2)).Should(gomega.Succeed())

			ginkgo.By("checking all jobs were created successfully")
			gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js1).Should(gomega.Equal(testutil.NumExpectedJobs(js1)))
			gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js2).Should(gomega.Equal(testutil.NumExpectedJobs(js2)))

			// Fetch updated job objects, so we always have the latest resource versions to perform mutations on.
			var jobList batchv1.JobList
			gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js1.Namespace))).Should(gomega.Succeed())
			gomega.Expect(len(jobList.Items)).To(gomega.Equal(testutil.NumExpectedJobs(js1)))
			failJob(&jobList.Items[0])
			gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js2.Namespace))).Should(gomega.Succeed())
			gomega.Expect(len(jobList.Items)).To(gomega.Equal(testutil.NumExpectedJobs(js2)))
			completeAllJobs(&jobList)

			// Verify jobset is marked as completed.
			testutil.JobSetFailed(ctx, k8sClient, js1, timeout)
			testutil.JobSetCompleted(ctx, k8sClient, js2, timeout)

			// Verify active jobs have been deleted after ttl has passed.
			testutil.ExpectJobsDeletionTimestamp(ctx, k8sClient, js1, testutil.NumExpectedJobs(js1)-1, timeout)

			// Verify jobset has been deleted after ttl has passed.
			var fresh1, fresh2 jobset.JobSet
			ginkgo.By("checking that ttl after finished controller deletes only the jobset with ttl set after configured seconds pass")
			gomega.Eventually(func() bool {
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(js1), &fresh1); err != nil {
					return false
				}
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(js2), &fresh2); err != nil {
					return false
				}
				return !fresh1.DeletionTimestamp.IsZero() && fresh2.DeletionTimestamp.IsZero()
			}, timeout, interval).Should(gomega.BeTrue())
		})
	})

	ginkgo.When("A JobSet with container ports and DNS hostnames is created", func() {
		var ns *corev1.Namespace
		wantPorts := []corev1.ServicePort{
			{Name: "tcp-8080", Port: 8080, TargetPort: intstr.FromInt32(8080), Protocol: corev1.ProtocolTCP},
		}

		makeJS := func() *jobset.JobSet {
			podSpec := *testing.TestPodSpec.DeepCopy()
			podSpec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
			return testing.MakeJobSet("test-js", ns.Name).
				SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
				EnableDNSHostnames(true).
				ReplicatedJob(testing.MakeReplicatedJob("replicated-job-a").
					Job(testing.MakeJobTemplate("test-job-A", ns.Name).PodSpec(podSpec).Obj()).
					Replicas(1).
					Obj()).
				Obj()
		}

		ginkgo.BeforeEach(func() {
			ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "jobset-ns-"}}
			gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
		})
		ginkgo.AfterEach(func() {
			gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
		})

		ginkgo.It("creates the headless service with ports derived from container ports", func() {
			js := makeJS()
			gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
			gomega.Eventually(func(g gomega.Gomega) {
				var svc corev1.Service
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: controllers.GetSubdomain(js), Namespace: ns.Name}, &svc)).To(gomega.Succeed())
				g.Expect(svc.Spec.Ports).To(gomega.BeComparableTo(wantPorts))
			}, timeout, interval).Should(gomega.Succeed())
		})

		ginkgo.It("reconciles ports on an existing owned headless service that lost them", func() {
			js := makeJS()
			gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
			subdomain := controllers.GetSubdomain(js)
			key := types.NamespacedName{Name: subdomain, Namespace: ns.Name}

			ginkgo.By("waiting for the headless service to be created with ports")
			gomega.Eventually(func(g gomega.Gomega) {
				var svc corev1.Service
				g.Expect(k8sClient.Get(ctx, key, &svc)).To(gomega.Succeed())
				g.Expect(svc.Spec.Ports).To(gomega.BeComparableTo(wantPorts))
			}, timeout, interval).Should(gomega.Succeed())

			ginkgo.By("clearing the ports to simulate a service created before port propagation")
			gomega.Eventually(func(g gomega.Gomega) {
				var svc corev1.Service
				g.Expect(k8sClient.Get(ctx, key, &svc)).To(gomega.Succeed())
				svc.Spec.Ports = nil
				g.Expect(k8sClient.Update(ctx, &svc)).To(gomega.Succeed())
			}, timeout, interval).Should(gomega.Succeed())

			ginkgo.By("expecting the controller to re-add the ports")
			gomega.Eventually(func(g gomega.Gomega) {
				var svc corev1.Service
				g.Expect(k8sClient.Get(ctx, key, &svc)).To(gomega.Succeed())
				g.Expect(svc.Spec.Ports).To(gomega.BeComparableTo(wantPorts))
			}, timeout, interval).Should(gomega.Succeed())
		})
	})

	ginkgo.When("a JobSet is created with an invalid Job template", func() {
		ginkgo.It("should emit a warning event", func() {
			ns := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "jobset-ns-",
				},
			}

			ginkgo.By("creating namespace")
			gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

			defer func() {
				gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
			}()

			ginkgo.By("creating jobset with an invalid job template")
			podSpec := *testing.TestPodSpec.DeepCopy()
			podSpec.Containers[0].Image = ""

			js := testing.MakeJobSet("invalid-jobset", ns.Name).
				ReplicatedJob(testing.MakeReplicatedJob("replicated-job-a").
					Job(testing.MakeJobTemplate("test-job-A", ns.Name).PodSpec(podSpec).Obj()).
					Replicas(1).
					Obj()).
				Obj()

			gomega.Expect(k8sClient.Create(ctx, js)).Should(gomega.Succeed())

			ginkgo.By("checking that a warning event is emitted")
			gomega.Eventually(func() (bool, error) {
				var eventList eventsv1.EventList
				if err := k8sClient.List(ctx, &eventList, client.InNamespace(ns.Name), client.MatchingFieldsSelector{
					Selector: fields.AndSelectors(
						fields.OneTermEqualSelector("regarding.kind", "JobSet"),
						fields.OneTermEqualSelector("regarding.name", js.Name),
						fields.OneTermEqualSelector("reason", "JobCreationFailed"),
					),
				}); err != nil {
					return false, err
				}

				if len(eventList.Items) < 1 {
					return false, nil
				}

				event := eventList.Items[0]
				gomega.Expect(event.Type).To(gomega.Equal(corev1.EventTypeWarning))
				return true, nil
			}, timeout, interval).Should(gomega.BeTrue())

			ginkgo.By("checking that the events are accumulated")
			gomega.Eventually(func() (bool, error) {
				var eventList eventsv1.EventList
				if err := k8sClient.List(ctx, &eventList, client.InNamespace(ns.Name), client.MatchingFieldsSelector{
					Selector: fields.AndSelectors(
						fields.OneTermEqualSelector("regarding.kind", "JobSet"),
						fields.OneTermEqualSelector("regarding.name", js.Name),
						fields.OneTermEqualSelector("reason", "JobCreationFailed"),
					),
				}); err != nil {
					return false, err
				}

				return len(eventList.Items) == 1 && eventList.Items[0].Series != nil && eventList.Items[0].Series.Count > 1, nil
			}, timeout, interval).Should(gomega.BeTrue())
		})
	})

	ginkgo.When("the ElasticJobSet feature gate is enabled", func() {

		ginkgo.DescribeTable("Elastic scaling behavior",
			func(tc *testCase) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)
				ctx := context.Background()
				// Create test namespace for each entry.
				ns := &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						GenerateName: "jobset-ns-",
					},
				}
				gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

				defer func() {
					gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
				}()

				// Create JobSet.
				js := tc.makeJobSet(ns).Obj()

				// Verify jobset created successfully.
				ginkgo.By(fmt.Sprintf("creating jobSet %s/%s", js.Name, js.Namespace))
				gomega.Eventually(func() error {
					return k8sClient.Create(ctx, js)
				}, timeout, interval).Should(gomega.Succeed())

				if !tc.skipCreationCheck {
					ginkgo.By("checking all jobs were created successfully")
					gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
				}

				// Perform a series of updates to jobset resources and check resulting jobset state after each update.
				for _, up := range tc.steps {
					var jobSet jobset.JobSet
					gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &jobSet)).To(gomega.Succeed())

					if up.jobSetUpdateFn != nil {
						up.jobSetUpdateFn(&jobSet)
					} else if up.jobUpdateFn != nil {
						if up.checkJobCreation == nil {
							gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
						} else {
							up.checkJobCreation(&jobSet)
						}
						// Fetch updated job objects so we always have the latest resource versions to perform mutations on.
						var jobList batchv1.JobList
						gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).Should(gomega.Succeed())
						up.jobUpdateFn(&jobList)
					}

					if up.checkJobSetState != nil {
						up.checkJobSetState(&jobSet)
					}

					if up.checkJobSetCondition != nil {
						up.checkJobSetCondition(ctx, k8sClient, &jobSet, timeout)
					}
				}
			},
			ginkgo.Entry("dynamic horizontal pod scaling propagates parallelism and completions to child jobs", &testCase{
				makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
					return testing.MakeJobSet("elastic-js", ns.Name).
						SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
						ReplicatedJob(testing.MakeReplicatedJob("workers").
							Job(testing.MakeJobTemplate("job", ns.Name).
								PodSpec(corev1.PodSpec{
									RestartPolicy: "Never",
									Containers: []corev1.Container{
										{
											Name:    "test-container",
											Image:   "busybox:latest",
											Command: []string{"sleep", "10"},
										},
									},
								}).
								CompletionMode(batchv1.IndexedCompletion).
								Parallelism(2).
								Completions(2).
								Obj()).
							Replicas(1).
							Obj())
				},
				steps: []*step{
					{
						// Step 1: Wait for the initial job to be created and verify its parallelism/completions.
						checkJobSetState: func(js *jobset.JobSet) {
							gomega.Eventually(func() (bool, error) {
								var jobList batchv1.JobList
								if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
									return false, err
								}
								if len(jobList.Items) != 1 {
									return false, nil
								}
								p := ptr.Deref(jobList.Items[0].Spec.Parallelism, 0)
								c := ptr.Deref(jobList.Items[0].Spec.Completions, 0)
								return p == 2 && c == 2, nil
							}, timeout, interval).Should(gomega.BeTrue())
						},
					},
					{
						// Step 2: Simulate an external scaling operation.
						jobSetUpdateFn: func(js *jobset.JobSet) {
							err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
								var latestJS jobset.JobSet
								if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &latestJS); err != nil {
									return err
								}
								latestJS.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
								latestJS.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](4)
								err := k8sClient.Update(ctx, &latestJS)
								if err == nil {
									*js = latestJS
								}
								return err
							})
							gomega.Expect(err).NotTo(gomega.HaveOccurred(), "API Server rejected the JobSet update")

						},
						// Step 3: Verify the controller caught the update and patched the child job in-place.
						checkJobSetState: func(js *jobset.JobSet) {
							ginkgo.By("checking child jobs are patched with new parallelism and completions")
							gomega.Eventually(func() (bool, error) {
								var jobList batchv1.JobList
								if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
									return false, err
								}
								if len(jobList.Items) != 1 {
									return false, nil
								}
								p := ptr.Deref(jobList.Items[0].Spec.Parallelism, 0)
								c := ptr.Deref(jobList.Items[0].Spec.Completions, 0)
								return p == 4 && c == 4, nil
							}, timeout, interval).Should(gomega.BeTrue())
						},
					},
				},
			}),
		)
	})

	ginkgo.When("the ElasticJobSet feature gate is disabled", func() {

		ginkgo.DescribeTable("Elastic scaling behavior is blocked",
			func(tc *testCase) {
				ctx := context.Background()
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, false)

				ns := &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						GenerateName: "jobset-ns-",
					},
				}
				gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

				defer func() {
					gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
				}()

				js := tc.makeJobSet(ns).Obj()

				ginkgo.By(fmt.Sprintf("creating jobSet %s/%s", js.Name, js.Namespace))
				gomega.Eventually(func() error {
					return k8sClient.Create(ctx, js)
				}, timeout, interval).Should(gomega.Succeed())

				if !tc.skipCreationCheck {
					gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
				}

				for _, up := range tc.steps {
					var jobSet jobset.JobSet
					gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &jobSet)).To(gomega.Succeed())

					if up.jobSetUpdateFn != nil {
						up.jobSetUpdateFn(&jobSet)
					}
				}
			},
			ginkgo.Entry("rejects updates to parallelism and completions", &testCase{
				makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
					return testing.MakeJobSet("elastic-js-disabled", ns.Name).
						SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
						ReplicatedJob(testing.MakeReplicatedJob("workers").
							Job(testing.MakeJobTemplate("job", ns.Name).
								PodSpec(corev1.PodSpec{
									RestartPolicy: "Never",
									Containers: []corev1.Container{
										{
											Name:    "test-container",
											Image:   "busybox:latest",
											Command: []string{"sleep", "10"},
										},
									},
								}).
								CompletionMode(batchv1.IndexedCompletion).
								Parallelism(2).
								Completions(2).
								Obj()).
							Replicas(1).
							Obj())
				},
				steps: []*step{
					{
						// Attempt an external scaling operation.
						jobSetUpdateFn: func(js *jobset.JobSet) {
							var latestJS jobset.JobSet
							err := k8sClient.Get(ctx, client.ObjectKeyFromObject(js), &latestJS)
							gomega.Expect(err).NotTo(gomega.HaveOccurred(), "failed to fetch latest JobSet")

							// Try to mutate Parallelism and Completions
							latestJS.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
							latestJS.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](4)

							_ = k8sClient.Update(ctx, &latestJS)
						},
						checkJobSetState: func(js *jobset.JobSet) {
							ginkgo.By("checking child jobs are NOT patched with new parallelism and completions when ElasticJobSet is disabled")
							gomega.Eventually(func() (bool, error) {
								var jobList batchv1.JobList
								if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
									return false, err
								}
								if len(jobList.Items) != 1 {
									return false, nil
								}
								p := ptr.Deref(jobList.Items[0].Spec.Parallelism, 0)
								c := ptr.Deref(jobList.Items[0].Spec.Completions, 0)
								return p == 2 && c == 2, nil
							}, timeout, interval).Should(gomega.BeTrue())
						},
					},
				},
			}),
		)
	})

}) // end of Describe

func makeAllJobsReady(jl *batchv1.JobList) {
	for _, job := range jl.Items {
		job.Status.Active = *job.Spec.Parallelism
		job.Status.Ready = job.Spec.Parallelism
		gomega.Eventually(k8sClient.Status().Update(ctx, &job), timeout, interval).Should(gomega.Succeed())
	}
}

func checkJobSetReplicatedJobsStatus(js *jobset.JobSet) bool {
	var jobList batchv1.JobList
	gomega.Eventually(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).Should(gomega.Succeed())
	jobsStatuses := map[string]map[string]int32{}
	for _, job := range jobList.Items {
		jobsStatuses[job.Labels[jobset.ReplicatedJobNameKey]] = map[string]int32{
			"ready":     0,
			"succeeded": 0,
			"failed":    0,
			"suspended": 0,
		}
	}
	for _, job := range jobList.Items {
		ready := ptr.Deref(job.Status.Ready, 0)
		// parallelism is always set as it is otherwise defaulted by k8s to 1
		podsCount := *(job.Spec.Parallelism)
		if job.Spec.Completions != nil && *job.Spec.Completions < podsCount {
			podsCount = *job.Spec.Completions
		}

		if isFinished, conditionType := controllers.JobFinished(&job); isFinished && conditionType == batchv1.JobComplete {
			jobsStatuses[job.Labels[jobset.ReplicatedJobNameKey]]["succeeded"]++
			continue
		}

		if isFinished, conditionType := controllers.JobFinished(&job); isFinished && conditionType == batchv1.JobFailed {
			jobsStatuses[job.Labels[jobset.ReplicatedJobNameKey]]["failed"]++
			continue
		}

		if job.Status.Succeeded+ready >= podsCount {
			if job.Labels != nil && job.Labels[jobset.ReplicatedJobNameKey] != "" {
				jobsStatuses[job.Labels[jobset.ReplicatedJobNameKey]]["ready"]++
			}
		}
		if job.Spec.Suspend != nil && *job.Spec.Suspend {
			jobsStatuses[job.Labels[jobset.ReplicatedJobNameKey]]["suspended"]++
		}
	}
	replicatedJobsStatuses := map[string]map[string]int32{}
	for _, replicatedJobStatus := range js.Status.ReplicatedJobsStatus {
		replicatedJobsStatuses[replicatedJobStatus.Name] = map[string]int32{
			"ready":     replicatedJobStatus.Ready,
			"succeeded": replicatedJobStatus.Succeeded,
			"failed":    replicatedJobStatus.Failed,
			"suspended": replicatedJobStatus.Suspended,
		}
	}
	return apiequality.Semantic.DeepEqual(jobsStatuses, replicatedJobsStatuses)
}

func numExpectedServices(js *jobset.JobSet) int {
	// Expect 1 headless service per jobset, if network and hostnames enabled
	expected := 0
	if js.Spec.Network != nil && *js.Spec.Network.EnableDNSHostnames {
		expected = 1
	}
	return expected
}

func setJobsSuspendedCondition(jobList *batchv1.JobList) {
	ginkgo.By("setting Suspended condition on all jobs")
	for _, job := range jobList.Items {
		updateJobStatus(&job, batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobSuspended,
					Status: corev1.ConditionTrue,
				},
			},
		})
	}
}

func startAllJobs(jobList *batchv1.JobList) {
	ginkgo.By("starting all jobs")
	now := metav1.Now()
	for _, job := range jobList.Items {
		updateJobStatus(&job, batchv1.JobStatus{
			StartTime: &now,
		})
	}
}

func completeAllJobs(jobList *batchv1.JobList) {
	ginkgo.By("completing all jobs")
	for _, job := range jobList.Items {
		completeJob(&job)
	}
}

func completeJob(job *batchv1.Job) {
	now := metav1.Now()
	status := batchv1.JobStatus{
		StartTime: job.Status.StartTime,
		Conditions: append(job.Status.Conditions, []batchv1.JobCondition{
			{
				Type:   batchv1.JobSuccessCriteriaMet,
				Status: corev1.ConditionTrue,
			},
			{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			},
		}...),
		Succeeded:      ptr.Deref(job.Spec.Parallelism, 0),
		CompletionTime: job.Status.CompletionTime,
	}
	// Emulate kube-controller-manager job-controller
	// since finished Job has constraints for non-empty startTime.
	if status.StartTime == nil {
		status.StartTime = &now
	}
	if status.CompletionTime == nil {
		status.CompletionTime = &now
	}
	updateJobStatus(job, status)
}

// mark all jobs that match replicatedJobName as ready
func readyReplicatedJob(jobList *batchv1.JobList, replicatedJobName string) {
	for _, job := range jobList.Items {
		replicatedJobNameFromLabel := job.Labels[jobset.ReplicatedJobNameKey]
		if replicatedJobNameFromLabel == replicatedJobName {
			readyJob(&job)
		}
	}
}

func readyJob(job *batchv1.Job) {
	updateJobStatus(job, batchv1.JobStatus{
		Active: *job.Spec.Parallelism,
		Ready:  job.Spec.Parallelism,
	})
}

func readyAllJobs(jobList *batchv1.JobList) {
	for i := range jobList.Items {
		readyJob(&jobList.Items[i])
	}
}

// removeForegroundDeletionFinalizers will continually fetch the child jobs for a
// given JobSet until it has deleted all of the expected foreground deletion
// finalizers from the jobs.
func removeForegroundDeletionFinalizers(js *jobset.JobSet, expectedFinalizers int) {
	gomega.Eventually(func() (bool, error) {
		// Get fresh job list.
		var jobList batchv1.JobList
		gomega.Eventually(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).Should(gomega.Succeed())

		for _, job := range jobList.Items {
			idx := slices.Index(job.Finalizers, metav1.FinalizerDeleteDependents)
			if idx != -1 {
				job.Finalizers = append(job.Finalizers[:idx], job.Finalizers[idx+1:]...)
				if err := k8sClient.Update(ctx, &job); err != nil {
					return false, err
				}
				expectedFinalizers -= 1
				if expectedFinalizers == 0 {
					return true, nil
				}
			}
		}
		return false, nil
	}, timeout, interval).Should(gomega.Equal(true))
}

// mark all jobs that match replicatedJobName as active
func activeReplicatedJob(jobList *batchv1.JobList, replicatedJobName string) {
	for _, job := range jobList.Items {
		replicatedJobNameFromLabel := job.Labels[jobset.ReplicatedJobNameKey]
		if replicatedJobNameFromLabel == replicatedJobName {
			activeJob(&job)
		}
	}
}

func activeJob(job *batchv1.Job) {
	updateJobStatus(job, batchv1.JobStatus{Active: *job.Spec.Parallelism})
}

func updateJobStatus(job *batchv1.Job, status batchv1.JobStatus) {
	gomega.Eventually(func() error {
		var jobGet batchv1.Job
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: job.Name, Namespace: job.Namespace}, &jobGet); err != nil {
			return err
		}
		jobGet.Status = status
		return k8sClient.Status().Update(ctx, &jobGet)
	}, timeout, interval).Should(gomega.Succeed())
}

type failJobOptions struct {
	reason  *string
	message string
}

func failJobWithOptions(job *batchv1.Job, failJobOpts *failJobOptions) {
	if failJobOpts == nil {
		failJobOpts = &failJobOptions{}
	}
	status := batchv1.JobStatus{
		StartTime: job.Status.StartTime,
		Conditions: append(job.Status.Conditions, []batchv1.JobCondition{
			{
				Type:   batchv1.JobFailureTarget,
				Status: corev1.ConditionTrue,
			},
			{
				Type:    batchv1.JobFailed,
				Status:  corev1.ConditionTrue,
				Reason:  ptr.Deref(failJobOpts.reason, ""),
				Message: failJobOpts.message,
			},
		}...),
	}
	// Emulate kube-controller-manager job-controller
	// since finished Job has constraints for non-empty startTime.
	if status.StartTime == nil {
		status.StartTime = ptr.To(metav1.Now())
	}
	updateJobStatus(job, status)
}

func failJob(job *batchv1.Job) {
	failJobWithOptions(job, nil)
}

// failFirstMatchingJobWithOptions fails the first matching job (in terms of index in jobList) that is a child of
// replicatedJobName with extra options. No job is failed if a matching job does not exist.
func failFirstMatchingJobWithOptions(jobList *batchv1.JobList, replicatedJobName string, failJobOpts *failJobOptions) {
	if jobList == nil {
		return
	}
	if failJobOpts == nil {
		failJobOpts = &failJobOptions{}
	}

	for _, job := range jobList.Items {
		parentReplicatedJob := job.Labels[jobset.ReplicatedJobNameKey]
		if parentReplicatedJob == replicatedJobName {
			failJobWithOptions(&job, failJobOpts)
			return
		}
	}
}

// failFirstMatchingJob fails the first matching job (in terms of index in jobList) that is a child of
// replicatedJobName. No job is failed if a matching job does not exist.
func failFirstMatchingJob(jobList *batchv1.JobList, replicatedJobName string) {
	failFirstMatchingJobWithOptions(jobList, replicatedJobName, nil)
}

func suspendJobSet(js *jobset.JobSet, suspend bool) {
	gomega.Eventually(func() error {
		var jsGet jobset.JobSet
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &jsGet); err != nil {
			return err
		}
		jsGet.Spec.Suspend = ptr.To(suspend)
		return k8sClient.Update(ctx, &jsGet)
	}, timeout, interval).Should(gomega.Succeed())
}

// updatePodTemplateOpts contains pod template values
// which can be mutated on a ReplicatedJob template
// while a JobSet is suspended.
type updatePodTemplateOpts struct {
	labels          map[string]string
	annotations     map[string]string
	nodeSelector    map[string]string
	tolerations     []corev1.Toleration
	schedulingGates []corev1.PodSchedulingGate
	// containerResources, if set, is applied to the resources of the container named
	// "test-container" in each ReplicatedJob's pod template.
	containerResources *corev1.ResourceRequirements
}

func updatePodTemplates(js *jobset.JobSet, opts *updatePodTemplateOpts) {
	gomega.Eventually(func() error {
		var jsGet jobset.JobSet
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &jsGet); err != nil {
			return err
		}
		for index := range jsGet.Spec.ReplicatedJobs {
			podTemplate := &jsGet.Spec.ReplicatedJobs[index].Template.Spec.Template
			// Update labels.
			podTemplate.Labels = opts.labels

			// Update annotations.
			podTemplate.Annotations = opts.annotations

			// Update node selector.
			podTemplate.Spec.NodeSelector = opts.nodeSelector

			// Update tolerations.
			podTemplate.Spec.Tolerations = opts.tolerations

			podTemplate.Spec.SchedulingGates = opts.schedulingGates

			// Update container resource requests/limits.
			if opts.containerResources != nil {
				for cIdx := range podTemplate.Spec.Containers {
					if podTemplate.Spec.Containers[cIdx].Name == "test-container" {
						podTemplate.Spec.Containers[cIdx].Resources = *opts.containerResources
					}
				}
			}
		}
		return k8sClient.Update(ctx, &jsGet)
	}, timeout, interval).Should(gomega.Succeed())
}

func matchJobsSuspendState(js *jobset.JobSet, suspend bool) (bool, error) {
	var jobList batchv1.JobList
	if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
		return false, err
	}
	// Check we have the right number of jobs.
	if len(jobList.Items) != testutil.NumExpectedJobs(js) {
		return false, nil
	}

	for _, job := range jobList.Items {
		if *job.Spec.Suspend != suspend {
			return false, nil
		}
	}
	return true, nil
}

func checkPodTemplateUpdates(js *jobset.JobSet, podTemplateUpdates *updatePodTemplateOpts) (bool, error) {
	var jobList batchv1.JobList
	if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
		return false, err
	}
	// Count number of updated jobs
	jobsUpdated := 0
	for _, job := range jobList.Items {
		// Check label was added.
		for label, value := range podTemplateUpdates.labels {
			if job.Spec.Template.Labels[label] != value {
				return false, fmt.Errorf("%s != %s", job.Spec.Template.Labels[label], value)
			}
		}

		// Check annotation was added.
		for annotation, value := range podTemplateUpdates.annotations {
			if job.Spec.Template.Annotations[annotation] != value {
				return false, fmt.Errorf("%s != %s", job.Spec.Template.Labels[annotation], value)
			}
		}

		// Check nodeSelector was updated.
		for label, value := range podTemplateUpdates.nodeSelector {
			if job.Spec.Template.Spec.NodeSelector[label] != value {
				return false, fmt.Errorf("%s != %s", job.Spec.Template.Spec.NodeSelector[label], value)
			}
		}

		// Check tolerations were updated.
		for _, toleration := range podTemplateUpdates.tolerations {
			if !slices.Contains(job.Spec.Template.Spec.Tolerations, toleration) {
				return false, fmt.Errorf("missing toleration %v", toleration)
			}
		}

		// Check scheduling gates were updated.
		for _, gate := range podTemplateUpdates.schedulingGates {
			if !slices.Contains(job.Spec.Template.Spec.SchedulingGates, gate) {
				return false, fmt.Errorf("missing scheduling gate %v", gate)
			}
		}

		// Check container resources were updated.
		if podTemplateUpdates.containerResources != nil {
			found := false
			for _, container := range job.Spec.Template.Spec.Containers {
				if container.Name == "test-container" {
					found = true
					if !apiequality.Semantic.DeepEqual(container.Resources, *podTemplateUpdates.containerResources) {
						return false, fmt.Errorf("container resources %v != %v", container.Resources, *podTemplateUpdates.containerResources)
					}
				}
			}
			if !found {
				return false, fmt.Errorf("container test-container not found")
			}
		}

		jobsUpdated++
	}
	// Calculate expected number of updated jobs
	wantJobsUpdated := 0
	for _, rjob := range js.Spec.ReplicatedJobs {
		wantJobsUpdated += int(rjob.Replicas)
	}
	return wantJobsUpdated == jobsUpdated, nil
}

// checkStaleDirectivesRemoved verifies that no child job still carries scheduling
// directives (nodeSelector keys, tolerations, scheduling gates) from a previous resume cycle.
func checkStaleDirectivesRemoved(js *jobset.JobSet, stale *updatePodTemplateOpts) (bool, error) {
	var jobList batchv1.JobList
	if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
		return false, err
	}
	if len(jobList.Items) != testutil.NumExpectedJobs(js) {
		return false, nil
	}
	for _, job := range jobList.Items {
		for label := range stale.nodeSelector {
			if _, ok := job.Spec.Template.Spec.NodeSelector[label]; ok {
				return false, fmt.Errorf("job %s still carries stale node selector key %q", job.Name, label)
			}
		}
		for _, toleration := range stale.tolerations {
			if slices.Contains(job.Spec.Template.Spec.Tolerations, toleration) {
				return false, fmt.Errorf("job %s still carries stale toleration %v", job.Name, toleration)
			}
		}
		for _, gate := range stale.schedulingGates {
			if slices.Contains(job.Spec.Template.Spec.SchedulingGates, gate) {
				return false, fmt.Errorf("job %s still carries stale scheduling gate %v", job.Name, gate)
			}
		}
	}
	return true, nil
}

func checkJobsRecreated(js *jobset.JobSet, expectedRestarts int) (bool, error) {
	var jobList batchv1.JobList
	if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
		return false, err
	}
	// Check we have the right number of jobs.
	if len(jobList.Items) != testutil.NumExpectedJobs(js) {
		return false, nil
	}
	// Check all the jobs restart counter has been incremented.
	for _, job := range jobList.Items {
		if job.Labels[constants.RestartsKey] != strconv.Itoa(expectedRestarts) {
			return false, nil
		}
	}
	return true, nil
}

// Check one headless service per job was created successfully.
func checkExpectedServices(js *jobset.JobSet) {
	gomega.Eventually(func() (int, error) {
		var svcList corev1.ServiceList
		if err := k8sClient.List(ctx, &svcList, client.InNamespace(js.Namespace)); err != nil {
			return -1, err
		}
		return len(svcList.Items), nil
	}).Should(gomega.Equal(numExpectedServices(js)))
}

func numExpectedPVCs(js *jobset.JobSet) int {
	expected := 0
	for _, policy := range js.Spec.VolumeClaimPolicies {
		expected += len(policy.Templates)
	}
	return expected
}

// Check that expected PVCs were created successfully.
func checkExpectedPVCs(js *jobset.JobSet) {
	gomega.Eventually(func() (int, error) {
		var pvcList corev1.PersistentVolumeClaimList
		if err := k8sClient.List(ctx, &pvcList, client.InNamespace(js.Namespace)); err != nil {
			return -1, err
		}
		return len(pvcList.Items), nil
	}, timeout, interval).Should(gomega.Equal(numExpectedPVCs(js)))
}

// Check that there are no active jobs owned by jobset, and the
// only remaining jobs are the finished ones.
func checkNoActiveJobs(js *jobset.JobSet, numFinishedJobs int) {
	ginkgo.By("checking there are no active jobs")
	gomega.Eventually(func() (bool, error) {
		var jobList batchv1.JobList
		if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
			return false, err
		}
		for _, job := range jobList.Items {
			if jobActive(&job) {
				return false, nil
			}
		}
		return len(jobList.Items) == numFinishedJobs, nil
	}, timeout, interval).Should(gomega.Equal(true))
}

func jobActive(job *batchv1.Job) bool {
	// Jobs marked for deletion using foreground cascading deletion will have deletion timestamp set,
	// but will still exist until dependent objects with ownerReference.blockOwnerDeletion=true set are deleted.
	if job.DeletionTimestamp != nil {
		return false
	}
	if len(job.Status.Conditions) == 0 {
		return true
	}
	active := true
	for _, c := range job.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			active = false
			break
		}
	}
	return active
}

// matchJobSetRestarts checks that the supplied jobset js has expectedCount
// as the value of js.Status.Restarts.
func matchJobSetRestarts(js *jobset.JobSet, expectedCount int32) {
	gomega.Eventually(func() (int32, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return 0, err
		}

		return newJs.Status.Restarts, nil
	}, timeout, interval).Should(gomega.BeComparableTo(expectedCount))
}

// matchJobSetExecutionAttempts checks that the supplied jobset js has expectedCount
// as the value of js.Status.ExecutionAttempts.
func matchJobSetExecutionAttempts(js *jobset.JobSet, expectedCount int32) {
	gomega.Eventually(func() (int32, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return 0, err
		}

		return ptr.Deref(newJs.Status.ExecutionAttempts, 0), nil
	}, timeout, interval).Should(gomega.BeComparableTo(expectedCount))
}

// matchChildJobsExecutionAttempts checks that all child Jobs of a JobSet have expectedCount
// as the value of their execution-attempt annotation.
func matchChildJobsExecutionAttempts(js *jobset.JobSet, expectedCount int32) {
	gomega.Eventually(func() (bool, error) {
		var jobList batchv1.JobList
		if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
			return false, err
		}
		expectedStr := strconv.Itoa(int(expectedCount))
		matchedCount := 0
		for _, job := range jobList.Items {
			// check if job belongs to jobset
			if job.Labels[jobset.JobSetNameKey] != js.Name {
				continue
			}
			if job.DeletionTimestamp != nil {
				continue
			}
			if job.Annotations[constants.ExecutionAttemptsKey] != expectedStr {
				return false, nil
			}
			if job.Spec.Template.Annotations[constants.ExecutionAttemptsKey] != expectedStr {
				return false, nil
			}
			matchedCount++
		}
		return matchedCount == testutil.NumExpectedJobs(js), nil
	}, timeout, interval).Should(gomega.Equal(true))
}

// matchNoExecutionAttempts checks that js.Status.ExecutionAttempts is nil and that no child Jobs
// of a JobSet have the execution-attempt annotation.
func matchNoExecutionAttempts(js *jobset.JobSet) {
	gomega.Eventually(func() (bool, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return false, err
		}
		if newJs.Status.ExecutionAttempts != nil {
			return false, nil
		}
		var jobList batchv1.JobList
		if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
			return false, err
		}
		matchedCount := 0
		for _, job := range jobList.Items {
			// check if job belongs to jobset
			if job.Labels[jobset.JobSetNameKey] != js.Name {
				continue
			}
			if job.DeletionTimestamp != nil {
				continue
			}
			if _, exists := job.Annotations[constants.ExecutionAttemptsKey]; exists {
				return false, nil
			}
			if _, exists := job.Spec.Template.Annotations[constants.ExecutionAttemptsKey]; exists {
				return false, nil
			}
			matchedCount++
		}
		return matchedCount == testutil.NumExpectedJobs(js), nil
	}, timeout, interval).Should(gomega.Equal(true))
}

func matchJobSetRestartsCountTowardsMax(js *jobset.JobSet, expectedCount int32) {
	gomega.Eventually(func() (int32, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return 0, err
		}

		return newJs.Status.RestartsCountTowardsMax, nil
	}, timeout, interval).Should(gomega.Equal(expectedCount))
}

// matchJobRestarts checks that the supplied jobset js has expectedCount
// as the value of js.Status.ReplicatedJobsStatus[<where Name == replicatedJobName>].JobRestarts.
func matchJobRestarts(js *jobset.JobSet, expectedCount []int32) {
	gomega.Eventually(func() ([]int32, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return nil, err
		}
		for _, rjs := range newJs.Status.ReplicatedJobsStatus {
			if rjs.Name == "replicated-job-a" {
				return rjs.JobRestarts, nil
			}
		}
		return nil, nil
	}, timeout, interval).Should(gomega.Equal(expectedCount))
}

// matchJobRestartsCountTowardsMax checks that the supplied jobset js has expectedCount
// as the value of js.Status.ReplicatedJobsStatus[<where Name == replicatedJobName>].JobRestartsCountTowardsMax.
func matchJobRestartsCountTowardsMax(js *jobset.JobSet, expectedCount []int32) {
	gomega.Eventually(func() ([]int32, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return nil, err
		}
		for _, rjs := range newJs.Status.ReplicatedJobsStatus {
			if rjs.Name == "replicated-job-a" {
				return rjs.JobRestartsCountTowardsMax, nil
			}
		}
		return nil, nil
	}, timeout, interval).Should(gomega.Equal(expectedCount))
}

func matchJobSetReplicatedStatus(js *jobset.JobSet, expectedStatus []jobset.ReplicatedJobStatus) {
	gomega.Eventually(func() ([]jobset.ReplicatedJobStatus, error) {
		newJs := jobset.JobSet{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &newJs); err != nil {
			return nil, err
		}
		// ReplicatedStatus is a map and we are not guaranteed to have same order from run to run.
		// This sort allows us to compare statuses consistently.
		compareNames := func(i, j int) bool {
			return newJs.Status.ReplicatedJobsStatus[i].Name > newJs.Status.ReplicatedJobsStatus[j].Name
		}
		sort.Slice(newJs.Status.ReplicatedJobsStatus, compareNames)
		return newJs.Status.ReplicatedJobsStatus, nil
	}, timeout, interval).Should(gomega.Equal(expectedStatus))
}

// checkCoordinator verifies that all child Jobs of a JobSet have the label and annotation:
// jobset.sigs.k8s.io/coordinator=<expectedCoordinator>
// Returns boolean value indicating if the check passed or not.
func checkCoordinator(js *jobset.JobSet, expectedCoordinator string) (bool, error) {
	var jobList batchv1.JobList
	if err := k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace)); err != nil {
		return false, err
	}
	// Check we have the right number of jobs.
	if len(jobList.Items) != testutil.NumExpectedJobs(js) {
		return false, nil
	}
	// Check all the jobs have the coordinator label and annotation.
	for _, job := range jobList.Items {
		if job.Labels[jobset.CoordinatorKey] != expectedCoordinator {
			return false, nil
		}
		if job.Annotations[jobset.CoordinatorKey] != expectedCoordinator {
			return false, nil
		}
	}
	return true, nil
}

// 2 replicated jobs:
// - one with 1 replica
// - one with 3 replicas and DNS hostnames enabled
func testJobSet(ns *corev1.Namespace) *testing.JobSetWrapper {
	jobSetName := "test-js"
	return testing.MakeJobSet(jobSetName, ns.Name).
		SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll, TargetReplicatedJobs: []string{}}).
		EnableDNSHostnames(true).
		ReplicatedJob(testing.MakeReplicatedJob("replicated-job-a").
			Job(testing.MakeJobTemplate("test-job-A", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
			Replicas(1).
			Obj()).
		ReplicatedJob(testing.MakeReplicatedJob("replicated-job-b").
			Job(testing.MakeJobTemplate("test-job-B", ns.Name).PodSpec(testing.TestPodSpec).CompletionMode(batchv1.IndexedCompletion).Obj()).
			Replicas(3).
			Obj())
}
