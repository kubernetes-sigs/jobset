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

package webhooktest

import (
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	schedulingv1alpha3 "k8s.io/api/scheduling/v1alpha3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/features"
	"sigs.k8s.io/jobset/pkg/util/testing"
	"sigs.k8s.io/jobset/test/util"
)

// Admission of gang-of-gangs JobSets with sequenced startup (KEP-969). A
// full-quorum Gang root over a DependsOn-deferred child can never reach quorum,
// so the webhook rejects it; a Basic root, or a Gang root with an explicit
// minGroupCount, is accepted. Admission does not need the CompositePodGroup
// API, so this runs against the standard envtest apiserver.
var _ = ginkgo.Describe("jobset webhook gang of gangs with sequenced startup", func() {
	var ns *corev1.Namespace

	ginkgo.BeforeEach(func() {
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.JobSetWorkloadAwareSchedulingAPI, true)
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.JobSetGangOfGangs, true)

		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "test-ns-gog-"}}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
	})

	ginkgo.AfterEach(func() {
		gomega.Expect(util.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
	})

	gangPolicy := func(minGroupCount *int32) *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy {
		return &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
			Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: minGroupCount},
		}
	}
	basicPolicy := func() *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy {
		return &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
			Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
		}
	}

	// makeJobSet builds a driver + workers JobSet where workers DependsOn the
	// driver being Ready, each targeted by its own Gang entry under rootPolicy.
	makeJobSet := func(rootPolicy *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy) *jobset.JobSet {
		rjob := func(name string, dependsOn []jobset.DependsOn) jobset.ReplicatedJob {
			return testing.MakeReplicatedJob(name).
				Job(testing.MakeJobTemplate(name, ns.Name).PodSpec(testing.TestPodSpec).Obj()).
				Replicas(1).
				DependsOn(dependsOn).
				Obj()
		}
		js := testing.MakeJobSet("gog-sequenced", ns.Name).
			ReplicatedJob(rjob("driver", nil)).
			ReplicatedJob(rjob("workers", []jobset.DependsOn{{Name: "driver", Status: jobset.DependencyReady}})).
			Obj()
		js.Spec.Scheduling = &jobset.JobSetScheduling{
			SchedulingPolicy: rootPolicy,
			ReplicatedJobs: []jobset.ReplicatedJobScheduling{
				{TargetReplicatedJobs: []string{"driver"}, SchedulingPolicy: gangPolicy(nil)},
				{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: gangPolicy(nil)},
			},
		}
		return js
	}

	ginkgo.DescribeTable("admission",
		func(rootPolicy *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy, wantErr string) {
			err := k8sClient.Create(ctx, makeJobSet(rootPolicy))
			if wantErr == "" {
				gomega.Expect(err).To(gomega.Succeed())
				return
			}
			gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(wantErr)))
		},
		ginkgo.Entry("rejects a full-quorum Gang root", gangPolicy(nil), "cannot be combined with sequenced startup"),
		ginkgo.Entry("accepts a Basic root", basicPolicy(), ""),
		ginkgo.Entry("accepts a Gang root with an explicit minGroupCount", gangPolicy(ptr.To[int32](1)), ""),
	)
})
