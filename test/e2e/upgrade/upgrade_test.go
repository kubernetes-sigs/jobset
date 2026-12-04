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

package upgrade

import (
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobsetv1 "sigs.k8s.io/jobset/api/jobset/v1"
	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/util/testing"
	"sigs.k8s.io/jobset/test/util"
)

// These names match test/e2e/upgrade/testdata/pre-upgrade.yaml, which
// hack/e2e-test.sh applies with the old release before upgrading.
const (
	upgradeNamespace = "jobset-upgrade-test"
	completedJobSet  = "upgrade-completed"
	suspendedJobSet  = "upgrade-suspended"
	jobSetCRDName    = "jobsets.jobset.x-k8s.io"
)

var _ = ginkgo.Describe("JobSet upgrade", ginkgo.Ordered, func() {
	ginkgo.It("should inject a CA bundle into the CRD conversion webhook", func() {
		gomega.Eventually(func(g gomega.Gomega) {
			crd := &apiextensionsv1.CustomResourceDefinition{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: jobSetCRDName}, crd)).To(gomega.Succeed())
			g.Expect(crd.Spec.Conversion).NotTo(gomega.BeNil())
			g.Expect(crd.Spec.Conversion.Strategy).To(gomega.Equal(apiextensionsv1.WebhookConverter))
			g.Expect(crd.Spec.Conversion.Webhook).NotTo(gomega.BeNil())
			g.Expect(crd.Spec.Conversion.Webhook.ClientConfig).NotTo(gomega.BeNil())
			g.Expect(string(crd.Spec.Conversion.Webhook.ClientConfig.CABundle)).To(gomega.ContainSubstring("-----BEGIN CERTIFICATE-----"))
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.It("should serve v1 and keep v1alpha2 as the storage version", func() {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: jobSetCRDName}, crd)).To(gomega.Succeed())
		served := map[string]bool{}
		storage := ""
		for _, v := range crd.Spec.Versions {
			served[v.Name] = v.Served
			if v.Storage {
				storage = v.Name
			}
		}
		gomega.Expect(served).To(gomega.HaveKeyWithValue(jobsetv1.GroupVersion.Version, true))
		gomega.Expect(served).To(gomega.HaveKeyWithValue(jobset.GroupVersion.Version, true))
		gomega.Expect(storage).To(gomega.Equal(jobset.GroupVersion.Version))
	})

	ginkgo.It("should list JobSets created before the upgrade through both versions", func() {
		gomega.Eventually(func(g gomega.Gomega) {
			v1alpha2List := &jobset.JobSetList{}
			g.Expect(k8sClient.List(ctx, v1alpha2List, client.InNamespace(upgradeNamespace))).To(gomega.Succeed())
			g.Expect(v1alpha2List.Items).To(gomega.HaveLen(2))

			v1List := &jobsetv1.JobSetList{}
			g.Expect(k8sClient.List(ctx, v1List, client.InNamespace(upgradeNamespace))).To(gomega.Succeed())
			g.Expect(v1List.Items).To(gomega.HaveLen(2))
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.It("should convert the status of a JobSet completed before the upgrade", func() {
		key := types.NamespacedName{Namespace: upgradeNamespace, Name: completedJobSet}

		ginkgo.By("reading it as v1alpha2")
		oldJS := &jobset.JobSet{}
		gomega.Expect(k8sClient.Get(ctx, key, oldJS)).To(gomega.Succeed())
		gomega.Expect(oldJS.Status.TerminalState).To(gomega.Equal(string(jobset.JobSetCompleted)))
		gomega.Expect(apimeta.IsStatusConditionTrue(oldJS.Status.Conditions, string(jobset.JobSetCompleted))).To(gomega.BeTrue())

		ginkgo.By("reading it as v1")
		newJS := &jobsetv1.JobSet{}
		gomega.Expect(k8sClient.Get(ctx, key, newJS)).To(gomega.Succeed())
		gomega.Expect(newJS.Status.TerminalState).To(gomega.Equal(string(jobsetv1.JobSetComplete)))
		gomega.Expect(apimeta.IsStatusConditionTrue(newJS.Status.Conditions, string(jobsetv1.JobSetComplete))).To(gomega.BeTrue())
	})

	ginkgo.It("should run a JobSet suspended before the upgrade after resuming it through v1", func() {
		key := types.NamespacedName{Namespace: upgradeNamespace, Name: suspendedJobSet}

		ginkgo.By("resuming it through the v1 API")
		gomega.Eventually(func(g gomega.Gomega) {
			js := &jobsetv1.JobSet{}
			g.Expect(k8sClient.Get(ctx, key, js)).To(gomega.Succeed())
			js.Spec.Suspend = ptr.To(false)
			g.Expect(k8sClient.Update(ctx, js)).To(gomega.Succeed())
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("waiting for it to complete")
		util.JobSetCompleted(ctx, k8sClient, &jobset.JobSet{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}, timeout)
	})

	ginkgo.It("should run a JobSet created through v1 after the upgrade", func() {
		v1alpha2JS := testing.MakeJobSet("upgrade-new-v1", upgradeNamespace).
			ReplicatedJob(testing.MakeReplicatedJob("workers").
				Job(testing.MakeJobTemplate("job", upgradeNamespace).PodSpec(testing.TestPodSpec).Obj()).
				Replicas(2).
				Obj()).
			Obj()
		js := &jobsetv1.JobSet{}
		gomega.Expect(jobsetv1.Convert_v1alpha2_JobSet_To_v1_JobSet(v1alpha2JS, js, nil)).To(gomega.Succeed())

		ginkgo.By("creating it through the v1 API")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		ginkgo.DeferCleanup(func() {
			gomega.Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, js))).To(gomega.Succeed())
		})

		ginkgo.By("waiting for it to complete")
		gomega.Eventually(func(g gomega.Gomega) {
			got := &jobsetv1.JobSet{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), got)).To(gomega.Succeed())
			g.Expect(got.Status.TerminalState).To(gomega.Equal(string(jobsetv1.JobSetComplete)))
		}, timeout, interval).Should(gomega.Succeed())
	})
})
