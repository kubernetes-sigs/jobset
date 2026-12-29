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

package e2e

import (
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobsetv1 "sigs.k8s.io/jobset/api/jobset/v1"
	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/util/testing"
	"sigs.k8s.io/jobset/test/util"
)

const (
	jobSetCRDName           = "jobsets.jobset.x-k8s.io"
	validatingWebhookConfig = "jobset-validating-webhook-configuration"
)

var _ = ginkgo.Describe("JobSet CRD conversion webhook", func() {
	ginkgo.It("should have the internal cert CA injected", func() {
		ginkgo.By("reading the CA injected into the validating webhook")
		vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: validatingWebhookConfig}, vwc)).To(gomega.Succeed())
		gomega.Expect(vwc.Webhooks).NotTo(gomega.BeEmpty())
		wantCABundle := vwc.Webhooks[0].ClientConfig.CABundle
		gomega.Expect(wantCABundle).NotTo(gomega.BeEmpty())

		ginkgo.By("checking the same CA is injected into the CRD conversion webhook")
		gomega.Eventually(func(g gomega.Gomega) {
			crd := &apiextensionsv1.CustomResourceDefinition{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: jobSetCRDName}, crd)).To(gomega.Succeed())
			g.Expect(crd.Spec.Conversion).NotTo(gomega.BeNil())
			g.Expect(crd.Spec.Conversion.Strategy).To(gomega.Equal(apiextensionsv1.WebhookConverter))
			g.Expect(crd.Spec.Conversion.Webhook).NotTo(gomega.BeNil())
			g.Expect(crd.Spec.Conversion.Webhook.ClientConfig).NotTo(gomega.BeNil())
			g.Expect(crd.Spec.Conversion.Webhook.ClientConfig.CABundle).To(gomega.Equal(wantCABundle))
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.It("should serve v1 and keep v1alpha2 as the storage version", func() {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: jobSetCRDName}, crd)).To(gomega.Succeed())
		served := map[string]bool{}
		storage := map[string]bool{}
		for _, v := range crd.Spec.Versions {
			served[v.Name] = v.Served
			storage[v.Name] = v.Storage
		}
		gomega.Expect(served).To(gomega.Equal(map[string]bool{jobsetv1.GroupVersion.Version: true, jobset.GroupVersion.Version: true}))
		gomega.Expect(storage).To(gomega.Equal(map[string]bool{jobsetv1.GroupVersion.Version: false, jobset.GroupVersion.Version: true}))
	})

	ginkgo.It("should run a JobSet created through v1 and read it through v1alpha2", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-conversion-"}}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
		ginkgo.DeferCleanup(func() {
			gomega.Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, ns))).To(gomega.Succeed())
		})

		hub := testing.MakeJobSet("v1-created", ns.Name).
			FailurePolicy(&jobset.FailurePolicy{MaxRestarts: 1, RestartStrategy: jobset.BlockingRecreate}).
			ReplicatedJob(testing.MakeReplicatedJob("workers").
				Job(testing.MakeJobTemplate("job", ns.Name).PodSpec(testing.TestPodSpec).Obj()).
				Replicas(2).
				Obj()).
			Obj()
		js := &jobsetv1.JobSet{}
		gomega.Expect(jobsetv1.Convert_v1alpha2_JobSet_To_v1_JobSet(hub, js, nil)).To(gomega.Succeed())

		ginkgo.By("creating the JobSet through v1")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())

		ginkgo.By("reading it through v1alpha2, with the renamed failure policy field converted back")
		stored := &jobset.JobSet{}
		gomega.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), stored)).To(gomega.Succeed())
		gomega.Expect(stored.Spec.FailurePolicy).NotTo(gomega.BeNil())
		gomega.Expect(stored.Spec.FailurePolicy.RestartStrategy).To(gomega.Equal(jobset.BlockingRecreate))

		ginkgo.By("waiting for it to complete, reading the status through v1")
		util.JobSetCompleted(ctx, k8sClient, stored, timeout)
		got := &jobsetv1.JobSet{}
		gomega.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), got)).To(gomega.Succeed())
		gomega.Expect(got.Status.TerminalState).To(gomega.Equal(string(jobsetv1.JobSetComplete)))
		gomega.Expect(got.Spec.FailurePolicy.RestartPolicy).To(gomega.Equal(ptr.To(jobsetv1.BlockingRecreate)))
	})
})
