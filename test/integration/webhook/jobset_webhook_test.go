// /*
// Copyright The Kubernetes Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at

// 	http://www.apache.org/licenses/LICENSE-2.0

// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
// */

package webhooktest

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/features"
	"sigs.k8s.io/jobset/pkg/util/testing"
	"sigs.k8s.io/jobset/test/util"
)

const (
	timeout  = 10 * time.Second
	interval = time.Millisecond * 250
)

var _ = ginkgo.Describe("jobset webhook defaulting", func() {

	// Each test runs in a separate namespace.
	var ns *corev1.Namespace

	ginkgo.BeforeEach(func() {

		// Ensure feature gate is off by default for all standard tests
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, false)
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, false)

		// Create test namespace before each test.
		ns = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "test-ns-",
			},
		}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())

		// Wait for namespace to exist before proceeding with test.
		gomega.Eventually(func() error {
			err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns.Namespace, Name: ns.Name}, ns)
			if err != nil {
				return err
			}
			return nil
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.AfterEach(func() {
		gomega.Expect(util.DeleteNamespace(ctx, k8sClient, ns)).Should(gomega.Succeed())
	})

	type testCase struct {
		makeJobSet               func(ns *corev1.Namespace) *testing.JobSetWrapper
		jobSetCreationShouldFail bool
		expectedCreateError      string
		defaultsApplied          func(*jobset.JobSet) bool
		updateJobSet             func(set *jobset.JobSet)
		updateShouldFail         bool
		expectedUpdateError      string
	}

	ginkgo.DescribeTable("jobset webhook tests",
		func(tc *testCase) {
			ctx := context.Background()

			// Create JobSet.
			ginkgo.By("creating jobset")
			js := tc.makeJobSet(ns).Obj()

			// Verify jobset created successfully.
			ginkgo.By("checking that jobset creation succeeds")
			if tc.jobSetCreationShouldFail {
				err := k8sClient.Create(ctx, js)
				gomega.Expect(err).Should(gomega.HaveOccurred())
				if tc.expectedCreateError != "" {
					gomega.Expect(err.Error()).Should(gomega.ContainSubstring(tc.expectedCreateError))
				}
				return
			}
			gomega.Expect(k8sClient.Create(ctx, js)).Should(gomega.Succeed())

			// We'll need to retry getting this newly created jobset, given that creation may not immediately happen.
			var fetchedJS jobset.JobSet
			gomega.Eventually(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &fetchedJS), timeout, interval).Should(gomega.Succeed())

			if tc.defaultsApplied != nil {
				gomega.Expect(tc.defaultsApplied(&fetchedJS)).Should(gomega.Equal(true))
			}

			if tc.updateJobSet != nil {
				tc.updateJobSet(&fetchedJS)
				err := k8sClient.Update(ctx, &fetchedJS)
				// Verify jobset created successfully.
				if tc.updateShouldFail {
					gomega.Expect(err).Should(gomega.HaveOccurred())
					if tc.expectedUpdateError != "" {
						gomega.Expect(err.Error()).Should(gomega.ContainSubstring(tc.expectedUpdateError))
					}
				} else {
					gomega.Expect(err).Should(gomega.Succeed())
				}
			}
		},
		ginkgo.Entry("job.spec.completionMode defaults to indexed if unset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("completionmode-unset", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				completionMode := js.Spec.ReplicatedJobs[0].Template.Spec.CompletionMode
				return completionMode != nil && *completionMode == batchv1.IndexedCompletion
			},
		}),
		ginkgo.Entry("job.spec.completionMode unchanged if already set", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("completionmode-nonindexed", ns.Name).
					EnableDNSHostnames(false).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.NonIndexedCompletion).
							PodSpec(testing.TestPodSpec).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				completionMode := js.Spec.ReplicatedJobs[0].Template.Spec.CompletionMode
				return completionMode != nil && *completionMode == batchv1.NonIndexedCompletion
			},
		}),
		ginkgo.Entry("enableDNSHostnames defaults to true if unset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("enablednshostnames-unset", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(testing.TestPodSpec).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return js.Spec.Network != nil && *js.Spec.Network.EnableDNSHostnames
			},
		}),
		ginkgo.Entry("publishNotReadyAddresses defaults to true if unset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("publishnotready-unset", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(testing.TestPodSpec).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return js.Spec.Network != nil && *js.Spec.Network.PublishNotReadyAddresses
			},
		}),
		ginkgo.Entry("pod restart policy defaults to OnFailure if unset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("enablednshostnames-unset", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(corev1.PodSpec{
								Containers: []corev1.Container{
									{
										Name:  "test-container",
										Image: "busybox:latest",
									},
								},
							}).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.RestartPolicy == corev1.RestartPolicyOnFailure
			},
		}),
		ginkgo.Entry("validate jobSet should not fail on NodeSelectors Update when jobset is suspended", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					Suspend(true).
					EnableDNSHostnames(false).
					PublishNotReadyAddresses(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.NodeSelector = map[string]string{"test": "test"}
			},
			updateShouldFail: false,
		}),
		ginkgo.Entry("validate jobSet should fail on NodeSelectors Update", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.NodeSelector = map[string]string{"test": "test"}
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("validate jobSet immutable for fields over than NodeSelector when jobSet is not suspended", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					PublishNotReadyAddresses(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.Hostname = "test"
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.Subdomain = "test"
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("success policy defaults to all", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("success-policy", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				operatorDefaulted := js.Spec.SuccessPolicy != nil && js.Spec.SuccessPolicy.Operator == jobset.OperatorAll
				selectorDefaulted := len(js.Spec.SuccessPolicy.TargetReplicatedJobs) == 0
				return operatorDefaulted && selectorDefaulted
			},
		}),
		ginkgo.Entry("success policy with invalid replicatedJob name is rejected", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("success-policy", ns.Name).
					EnableDNSHostnames(true).
					SuccessPolicy(&jobset.SuccessPolicy{
						Operator:             jobset.OperatorAll,
						TargetReplicatedJobs: []string{"does-not-exist"},
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("negative replicated job replicas are rejected", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("negative-replicas", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("negative-replicas").
						Replicas(-1).
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("zero replicated job replicas are accepted", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("zero-replicas", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("zero-replicas").
						Replicas(0).
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
		}),
		ginkgo.Entry("suspend jobset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					PublishNotReadyAddresses(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.Suspend = ptr.To(true)
			},
			updateShouldFail: false,
		}),
		ginkgo.Entry("resume jobset", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					PublishNotReadyAddresses(true).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.Suspend = ptr.To(false)
			},
			updateShouldFail: false,
		}),
		ginkgo.Entry("SuccessPolicy should be immutable", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				newSuccessPolicy := js.Spec.SuccessPolicy.DeepCopy()
				newSuccessPolicy.TargetReplicatedJobs = []string{"test", "test2"}
				js.Spec.SuccessPolicy = newSuccessPolicy
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("FailurePolicy should be immutable", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					FailurePolicy(&jobset.FailurePolicy{MaxRestarts: 3}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.FailurePolicy = &jobset.FailurePolicy{MaxRestarts: 21}
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("FailurePolicy defaults are applied when empty", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					EnableDNSHostnames(true).
					FailurePolicy(&jobset.FailurePolicy{}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				restartStrategy := js.Spec.FailurePolicy.RestartStrategy
				return restartStrategy == jobset.Recreate
			},
		}),
		ginkgo.Entry("validate jobSet immutable for managedBy field", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("js-hostnames-non-indexed", ns.Name).
					Suspend(true).
					EnableDNSHostnames(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ManagedBy = ptr.To("new-manager")
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("updating pod template in suspended jobset is allowed", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("suspended", ns.Name).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodTemplateSpec(corev1.PodTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{
									Annotations: map[string]string{"old": "annotation"},
								},
								Spec: testing.TestPodSpec,
							}).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Annotations["new"] = "annotation"
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.SchedulingGates = []corev1.PodSchedulingGate{
					{
						Name: "example.com/gate",
					},
				}
			},
		}),
		ginkgo.Entry("updating container resources in suspended jobset is allowed", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("suspended-resources", ns.Name).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				// Container resource mutation for suspended JobSets is gated behind the
				// MutablePodResourcesForSuspendedJobSets feature gate.
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, true)

				containers := js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.Containers
				for i := range containers {
					containers[i].Resources = corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("2"),
						},
					}
				}
			},
		}),
		ginkgo.Entry("updating container and initContainer claim references in suspended jobset is allowed", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				pod := testing.TestPodSpec.DeepCopy()
				pod.ResourceClaims = []corev1.PodResourceClaim{
					{Name: "first", ResourceClaimName: ptr.To("first-claim")},
					{Name: "second", ResourceClaimName: ptr.To("second-claim")},
				}
				pod.Containers[0].Resources.Claims = []corev1.ResourceClaim{{Name: "first"}}
				pod.InitContainers = []corev1.Container{{
					Name: "init", Image: "busybox:latest",
					Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "first"}}},
				}}
				return testing.MakeJobSet("suspended-claim-references", ns.Name).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(*pod).Obj()).Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool { return true },
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, true)
				pod := &js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec
				pod.Containers[0].Resources.Claims = []corev1.ResourceClaim{{Name: "second"}}
				pod.InitContainers[0].Resources.Claims = []corev1.ResourceClaim{{Name: "second"}}
			},
		}),
		ginkgo.Entry("updating container resources in suspended jobset fails when feature gate is disabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("suspended-resources-disabled", ns.Name).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				// Ensure the feature gate is OFF (testing the default behavior).
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, false)

				containers := js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.Containers
				for i := range containers {
					containers[i].Resources = corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("2"),
						},
					}
				}
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("updating initContainer resources in suspended jobset is allowed", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("suspended-initcontainer-resources", ns.Name).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(corev1.PodSpec{
								RestartPolicy: "Never",
								InitContainers: []corev1.Container{
									{
										Name:  "test-init-container",
										Image: "busybox:latest",
									},
								},
								Containers: testing.TestPodSpec.Containers,
							}).
							Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				// InitContainer resource mutation for suspended JobSets is gated behind the
				// MutablePodResourcesForSuspendedJobSets feature gate.
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, true)

				initContainers := js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.InitContainers
				for i := range initContainers {
					initContainers[i].Resources = corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("2"),
						},
					}
				}
			},
		}),
		ginkgo.Entry("updating initContainer image in suspended jobset is not allowed even with feature gate enabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("suspended-initcontainer-image", ns.Name).
					Suspend(true).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(corev1.PodSpec{
								RestartPolicy: "Never",
								InitContainers: []corev1.Container{
									{
										Name:  "test-init-container",
										Image: "busybox:latest",
									},
								},
								Containers: testing.TestPodSpec.Containers,
							}).
							Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				// Only resources are mutable for initContainers; other fields must remain immutable.
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, true)

				initContainers := js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.InitContainers
				for i := range initContainers {
					initContainers[i].Image = "alpine:latest"
				}
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("updating container resources in running jobset is not allowed", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("running-resources", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				// Even with the feature gate enabled, mutation is only allowed while suspended.
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.MutablePodResourcesForSuspendedJobSets, true)

				containers := js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.Containers
				for i := range containers {
					containers[i].Resources = corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("2"),
						},
					}
				}
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("updating pod template in running jobset is not allowed", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("suspended", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							CompletionMode(batchv1.IndexedCompletion).
							PodTemplateSpec(corev1.PodTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{
									Annotations: map[string]string{"old": "annotation"},
								},
								Spec: testing.TestPodSpec,
							}).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				return true
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ReplicatedJobs[0].Template.Spec.Template.Annotations["new"] = "annotation"
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("DependsOn and StartupPolicy: AnyOrder can be set together", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.AnyOrder,
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-1").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-2").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-1",
								Status: jobset.DependencyReady,
							},
						}).
						Obj())
			},
			jobSetCreationShouldFail: false,
		}),
		ginkgo.Entry("DependsOn and StartupPolicy: InOrder can't be set together", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					StartupPolicy(&jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-1").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-2").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-1",
								Status: jobset.DependencyReady,
							},
						}).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("DependsOn can't be set for the first ReplicatedJob", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-1").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-1",
								Status: jobset.DependencyReady,
							},
						}).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("DependsOn list must contain valid ReplicatedJob status", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-1").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-2").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-1",
								Status: "Failed",
							},
						}).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("DependsOn must be immutable", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-1").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj()).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-2").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						DependsOn([]jobset.DependsOn{
							{
								Name:   "rjob-1",
								Status: jobset.DependencyReady,
							},
						}).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.ReplicatedJobs[1].DependsOn[0] = jobset.DependsOn{Name: "rjob-1", Status: jobset.DependencyComplete}
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("JobSet can create with no replicated jobs", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("depends-on", ns.Name)
			},
			jobSetCreationShouldFail: false,
		}),
		ginkgo.Entry("spec that will lead to invalid coordinator label value (in this case too long due to long JobSet name) should be rejected", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet(strings.Repeat("a", 60), ns.Name).
					Coordinator(&jobset.Coordinator{
						ReplicatedJob: "rjob-a",
						JobIndex:      0,
						PodIndex:      0,
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							Obj()).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("VolumeClaimPolicies defaults are applied when empty", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("volume-claim-policies", ns.Name).
					EnableDNSHostnames(true).
					VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
								},
							},
						},
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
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
												MountPath: "/test",
											},
										},
									},
								},
							}).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			defaultsApplied: func(js *jobset.JobSet) bool {
				retainPolicy := js.Spec.VolumeClaimPolicies[0].RetentionPolicy.WhenDeleted
				return *retainPolicy == jobset.RetentionPolicyDelete
			},
		}),
		ginkgo.Entry("VolumeClaimPolicies must be immutable", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("volume-claim-policies", ns.Name).
					EnableDNSHostnames(true).
					VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
								},
							},
						},
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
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
												MountPath: "/test",
											},
										},
									},
								},
							}).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				js.Spec.VolumeClaimPolicies[0].RetentionPolicy.WhenDeleted = ptr.To(jobset.RetentionPolicyRetain)
			},
			updateShouldFail: true,
		}),
		ginkgo.Entry("VolumeClaimPolicies template with namespace should be rejected", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("volume-claim-namespace", ns.Name).
					EnableDNSHostnames(true).
					VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name:      "test-volume",
										Namespace: "invalid-namespace",
									},
								},
							},
						},
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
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
												MountPath: "/test",
											},
										},
									},
								},
							}).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("VolumeClaimPolicies exceeding MaxItems=50 should be rejected", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				// Create 51 volume claim policies to exceed the limit
				policies := make([]jobset.VolumeClaimPolicy, 51)
				volumeMounts := make([]corev1.VolumeMount, 51)
				for i := 0; i < 51; i++ {
					policies[i] = jobset.VolumeClaimPolicy{
						Templates: []corev1.PersistentVolumeClaim{
							{
								ObjectMeta: metav1.ObjectMeta{
									Name: fmt.Sprintf("test-volume-%d", i),
								},
							},
						},
					}
					volumeMounts[i] = corev1.VolumeMount{
						Name:      fmt.Sprintf("test-volume-%d", i),
						MountPath: fmt.Sprintf("/test%d", i),
					}
				}
				return testing.MakeJobSet("volume-claim-max-items", ns.Name).
					EnableDNSHostnames(true).
					VolumeClaimPolicies(policies).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(corev1.PodSpec{
								RestartPolicy: "Never",
								Containers: []corev1.Container{
									{
										Name:         "test-container",
										Image:        "busybox:latest",
										VolumeMounts: volumeMounts,
									},
								},
							}).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("VolumeClaimPolicies templates exceeding MaxItems=50 should be rejected", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				// Create 51 templates in a single policy to exceed the limit
				templates := make([]corev1.PersistentVolumeClaim, 51)
				volumeMounts := make([]corev1.VolumeMount, 51)
				for i := 0; i < 51; i++ {
					templates[i] = corev1.PersistentVolumeClaim{
						ObjectMeta: metav1.ObjectMeta{
							Name: fmt.Sprintf("test-volume-%d", i),
						},
					}
					volumeMounts[i] = corev1.VolumeMount{
						Name:      fmt.Sprintf("test-volume-%d", i),
						MountPath: fmt.Sprintf("/test%d", i),
					}
				}
				return testing.MakeJobSet("volume-claim-templates-max-items", ns.Name).
					EnableDNSHostnames(true).
					VolumeClaimPolicies([]jobset.VolumeClaimPolicy{
						{
							Templates: templates,
						},
					}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(corev1.PodSpec{
								RestartPolicy: "Never",
								Containers: []corev1.Container{
									{
										Name:         "test-container",
										Image:        "busybox:latest",
										VolumeMounts: volumeMounts,
									},
								},
							}).
							CompletionMode(batchv1.IndexedCompletion).Obj()).
						Obj())
			},
			jobSetCreationShouldFail: true,
		}),
		ginkgo.Entry("validate updating parallelism and completions is ALLOWED when ElasticJobSet is enabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("elastic-js-webhook-enabled", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).
							Parallelism(2).
							Completions(2).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				// Turn the feature gate ON just before we hit the update webhook
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](4)
			},
			updateShouldFail: false,
		}),
		ginkgo.Entry("validate updating parallelism and completions FAILS when values are not equal", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("elastic-js-webhook-unequal", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).
							Parallelism(2).
							Completions(2).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](5) // Mismatched values
			},
			updateShouldFail:    true,
			expectedUpdateError: "completions must be equal to parallelism for Elastic Indexed Jobs",
		}),
		ginkgo.Entry("validate updating parallelism and completions FAILS for NonIndexed jobs", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("elastic-js-webhook-nonindexed", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.NonIndexedCompletion).
							Parallelism(2).
							Completions(2).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](4)
			},
			updateShouldFail:    true,
			expectedUpdateError: "field is immutable", // Webhook should reject
		}),
		ginkgo.Entry("validate updating parallelism and completions FAILS when scaling to < 1", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("elastic-js-webhook-zero", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).
							Parallelism(2).
							Completions(2).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](0) // Invalid scale
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](0)
			},
			updateShouldFail:    true,
			expectedUpdateError: "parallelism must be >= 1",
		}),
		ginkgo.Entry("validate updating parallelism and completions FAILS when ElasticJobSet is disabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return testing.MakeJobSet("elastic-js-webhook-disabled", ns.Name).
					ReplicatedJob(testing.MakeReplicatedJob("rjob").
						Job(testing.MakeJobTemplate("job", ns.Name).
							PodSpec(testing.TestPodSpec).
							CompletionMode(batchv1.IndexedCompletion).
							Parallelism(2).
							Completions(2).Obj()).
						Obj())
			},
			updateJobSet: func(js *jobset.JobSet) {
				// Ensure the feature gate is OFF (testing the default behavior)
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, false)

				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](4)
			},
			updateShouldFail:    true,
			expectedUpdateError: "field is immutable",
		}),
		ginkgo.Entry("validate scaling the coordinator replicatedJob down to the coordinator pod index FAILS", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return makeElasticCoordinatorJobSet("coord-removed", ns)
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				// Completions of 2 leaves pod indexes 0 and 1, so the coordinator pod index 2 no longer exists.
				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](2)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](2)
			},
			updateShouldFail:    true,
			expectedUpdateError: "coordinator pod index 2 is invalid for replicatedJob rjob-a job index 0",
		}),
		ginkgo.Entry("validate scaling the coordinator replicatedJob down while keeping the coordinator pod is ALLOWED", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return makeElasticCoordinatorJobSet("coord-kept", ns)
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				// Completions of 3 still includes the coordinator pod index 2.
				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](3)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](3)
			},
			updateShouldFail: false,
		}),
		ginkgo.Entry("validate scaling a replicatedJob other than the coordinator's below the coordinator pod index is ALLOWED", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return makeElasticCoordinatorJobSet("coord-other-rjob", ns)
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.ReplicatedJobs[1].Template.Spec.Parallelism = ptr.To[int32](1)
				js.Spec.ReplicatedJobs[1].Template.Spec.Completions = ptr.To[int32](1)
			},
			updateShouldFail: false,
		}),
		ginkgo.Entry("InPlaceRestart rejects dependsOn on create", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				base := makeInPlaceRestartJobSet("inplace-dependson", ns)
				template := *base.Obj().Spec.ReplicatedJobs[0].Template.DeepCopy()
				return base.ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
					Job(template).
					Replicas(1).
					DependsOn([]jobset.DependsOn{{Name: "rjob-a", Status: jobset.DependencyReady}}).
					Obj())
			},
			jobSetCreationShouldFail: true,
			expectedCreateError:      "dependsOn cannot be set when in-place restart is enabled",
		}),
		ginkgo.Entry("InPlaceRestart rejects startupPolicyOrder InOrder on create", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				base := makeInPlaceRestartJobSet("inplace-inorder", ns)
				template := *base.Obj().Spec.ReplicatedJobs[0].Template.DeepCopy()
				return base.StartupPolicy(&jobset.StartupPolicy{StartupPolicyOrder: jobset.InOrder}).
					ReplicatedJob(testing.MakeReplicatedJob("rjob-b").
						Job(template).
						Replicas(1).
						Obj())
			},
			jobSetCreationShouldFail: true,
			expectedCreateError:      "startupPolicyOrder cannot be InOrder when in-place restart is enabled",
		}),
		ginkgo.Entry("InPlaceRestart rejects ElasticJobSet scaling on update", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return makeInPlaceRestartJobSet("inplace-elastic", ns)
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.ReplicatedJobs[0].Template.Spec.Parallelism = ptr.To[int32](4)
				js.Spec.ReplicatedJobs[0].Template.Spec.Completions = ptr.To[int32](4)
			},
			updateShouldFail:    true,
			expectedUpdateError: "Cannot mutate parallelism or completions when in-place restart is enabled",
		}),
		ginkgo.Entry("InPlaceRestart allows non-scaling suspend update when ElasticJobSet is enabled", &testCase{
			makeJobSet: func(ns *corev1.Namespace) *testing.JobSetWrapper {
				return makeInPlaceRestartJobSet("inplace-suspend", ns)
			},
			updateJobSet: func(js *jobset.JobSet) {
				features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)

				js.Spec.Suspend = ptr.To(true)
			},
			updateShouldFail: false,
		}),
	) // end of DescribeTable
}) // end of Describe

// makeInPlaceRestartJobSet enables the InPlaceRestart feature gate and returns a valid 2-Pod Indexed JobSet.
func makeInPlaceRestartJobSet(name string, ns *corev1.Namespace) *testing.JobSetWrapper {
	features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.InPlaceRestart, true)

	jobTemplate := testing.MakeJobTemplate("job", ns.Name).
		PodSpec(testing.TestPodSpec).
		CompletionMode(batchv1.IndexedCompletion).
		Parallelism(2).
		Completions(2).
		Obj()
	jobTemplate.Spec.BackoffLimit = ptr.To[int32](math.MaxInt32)
	jobTemplate.Spec.PodReplacementPolicy = ptr.To(batchv1.Failed)

	return testing.MakeJobSet(name, ns.Name).
		FailurePolicy(&jobset.FailurePolicy{
			MaxRestarts:     3,
			RestartStrategy: jobset.InPlaceRestart,
		}).
		ReplicatedJob(testing.MakeReplicatedJob("rjob-a").
			Job(jobTemplate).
			Replicas(1).
			Obj())
}

// makeElasticCoordinatorJobSet returns a JobSet with two Indexed ReplicatedJobs of 4 pods each.
// Its coordinator is pod index 2 of the first ReplicatedJob, rjob-a.
func makeElasticCoordinatorJobSet(name string, ns *corev1.Namespace) *testing.JobSetWrapper {
	makeReplicatedJob := func(rjobName string) jobset.ReplicatedJob {
		return testing.MakeReplicatedJob(rjobName).
			Job(testing.MakeJobTemplate("job", ns.Name).
				PodSpec(testing.TestPodSpec).
				CompletionMode(batchv1.IndexedCompletion).
				Parallelism(4).
				Completions(4).Obj()).
			Obj()
	}
	return testing.MakeJobSet(name, ns.Name).
		Coordinator(&jobset.Coordinator{
			ReplicatedJob: "rjob-a",
			JobIndex:      0,
			PodIndex:      2,
		}).
		ReplicatedJob(makeReplicatedJob("rjob-a")).
		ReplicatedJob(makeReplicatedJob("rjob-b"))
}

var _ = ginkgo.Describe("jobset webhook top-level gang elastic scaling", ginkgo.Serial, func() {
	podCountLimitErr := fmt.Sprintf("the total represented pod count across all replicatedJobs must not exceed %d when top-level gang scheduling is used", math.MaxInt32)

	var ns *corev1.Namespace

	ginkgo.BeforeEach(func() {
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.ElasticJobSet, true)
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.JobSetWorkloadAwareSchedulingAPI, true)

		ns = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "test-gang-ns-",
			},
		}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
		gomega.Eventually(func() error {
			return k8sClient.Get(ctx, types.NamespacedName{Name: ns.Name}, ns)
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.AfterEach(func() {
		gomega.Expect(util.DeleteNamespace(ctx, k8sClient, ns)).Should(gomega.Succeed())
	})

	rjob := func(name string, replicas, parallelism int32) jobset.ReplicatedJob {
		return testing.MakeReplicatedJob(name).
			Replicas(replicas).
			Job(testing.MakeJobTemplate("job", ns.Name).
				PodSpec(testing.TestPodSpec).
				CompletionMode(batchv1.IndexedCompletion).
				Parallelism(parallelism).
				Completions(parallelism).Obj()).
			Obj()
	}

	gangJobSet := func(name string, rjobs ...jobset.ReplicatedJob) *jobset.JobSet {
		w := testing.MakeJobSet(name, ns.Name)
		for _, rj := range rjobs {
			w = w.ReplicatedJob(rj)
		}
		js := w.Obj()
		// Empty spec.scheduling defaults to a single top-level gang PodGroup.
		js.Spec.Scheduling = &jobset.JobSetScheduling{}
		return js
	}

	// overLimitJobSet returns a top-level gang JobSet with 3 ReplicatedJobs of
	// MaxInt32 replicas each, totaling (3 * MaxInt32 * parallelism) pods plus
	// any extra ReplicatedJobs.
	overLimitJobSet := func(name string, parallelism int32, extra ...jobset.ReplicatedJob) *jobset.JobSet {
		rjobs := []jobset.ReplicatedJob{
			rjob("rj-0", math.MaxInt32, parallelism),
			rjob("rj-1", math.MaxInt32, parallelism),
			rjob("rj-2", math.MaxInt32, parallelism),
		}
		return gangJobSet(name, append(rjobs, extra...)...)
	}

	// seedOverLimitJobSet persists an over-limit JobSet by temporarily excluding
	// only this test's namespace from vjobset.kb.io on create, then restores the
	// webhook and confirms it is active before returning.
	seedOverLimitJobSet := func(js *jobset.JobSet) *jobset.JobSet {
		var vwc admissionregistrationv1.ValidatingWebhookConfiguration
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "validating-webhook-configuration"}, &vwc)).To(gomega.Succeed())
		idx := -1
		for i, wh := range vwc.Webhooks {
			if wh.Name == "vjobset.kb.io" {
				idx = i
				break
			}
		}
		gomega.Expect(idx).To(gomega.BeNumerically(">=", 0), "expected vjobset.kb.io webhook")
		origSelector := vwc.Webhooks[idx].NamespaceSelector.DeepCopy()

		setSelector := func(sel *metav1.LabelSelector) error {
			var cur admissionregistrationv1.ValidatingWebhookConfiguration
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: vwc.Name}, &cur); err != nil {
				return err
			}
			cur.Webhooks[idx].NamespaceSelector = sel.DeepCopy()
			return k8sClient.Update(ctx, &cur)
		}
		ginkgo.DeferCleanup(func() {
			gomega.Eventually(func() error { return setSelector(origSelector) }, timeout, interval).Should(gomega.Succeed())
		})

		excludeNS := &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      corev1.LabelMetadataName,
				Operator: metav1.LabelSelectorOpNotIn,
				Values:   []string{ns.Name},
			}},
		}
		gomega.Eventually(func() error { return setSelector(excludeNS) }, timeout, interval).Should(gomega.Succeed())
		gomega.Eventually(func() error { return k8sClient.Create(ctx, js.DeepCopy()) }, timeout, interval).Should(gomega.Succeed())
		gomega.Eventually(func() error { return setSelector(origSelector) }, timeout, interval).Should(gomega.Succeed())

		probe := gangJobSet("probe-active", rjob("rj-0", math.MaxInt32, 2))
		gomega.Eventually(func() error {
			return k8sClient.Create(ctx, probe.DeepCopy(), client.DryRunAll)
		}, timeout, interval).Should(gomega.MatchError(gomega.ContainSubstring("the product of replicas and parallelism must not exceed")))

		var fetched jobset.JobSet
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &fetched)).To(gomega.Succeed())
		return &fetched
	}

	ginkgo.It("allows partially scaling down an over-limit JobSet", func() {
		js := seedOverLimitJobSet(overLimitJobSet("scale-down", math.MaxInt32))
		// Lowering parallelism to 1 reduces the total from (3 * MaxInt32 * MaxInt32)
		// to (3 * MaxInt32), which still exceeds MaxInt32.
		for i := range js.Spec.ReplicatedJobs {
			js.Spec.ReplicatedJobs[i].Template.Spec.Parallelism = ptr.To[int32](1)
			js.Spec.ReplicatedJobs[i].Template.Spec.Completions = ptr.To[int32](1)
		}
		gomega.Expect(k8sClient.Update(ctx, js)).To(gomega.Succeed())
	})

	ginkgo.It("rejects scaling up an over-limit JobSet", func() {
		js := seedOverLimitJobSet(overLimitJobSet("scale-up", math.MaxInt32, rjob("small", 1, 1)))
		last := len(js.Spec.ReplicatedJobs) - 1
		js.Spec.ReplicatedJobs[last].Template.Spec.Parallelism = ptr.To[int32](2)
		js.Spec.ReplicatedJobs[last].Template.Spec.Completions = ptr.To[int32](2)
		gomega.Expect(k8sClient.Update(ctx, js)).To(gomega.MatchError(gomega.ContainSubstring(podCountLimitErr)))
	})

	ginkgo.It("rejects scaling up over the limit", func() {
		js := gangJobSet("grow-over-max", rjob("rj-0", 20000, 2), rjob("rj-1", 20000, 2))
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, js)).To(gomega.Succeed())

		for i := range js.Spec.ReplicatedJobs {
			js.Spec.ReplicatedJobs[i].Template.Spec.Parallelism = ptr.To[int32](60000)
			js.Spec.ReplicatedJobs[i].Template.Spec.Completions = ptr.To[int32](60000)
		}
		gomega.Expect(k8sClient.Update(ctx, js)).To(gomega.MatchError(gomega.ContainSubstring(podCountLimitErr)))
	})
})
