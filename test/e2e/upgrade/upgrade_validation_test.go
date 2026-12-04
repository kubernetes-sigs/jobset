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
	"fmt"
	"strings"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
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

// These names match the resources hack/e2e-test.sh creates with the old
// release in upgrade_test_flow.
const (
	upgradeTestNamespace = "jobset-upgrade-test"
	completedJobSetName  = "upgrade-test-completed"
	suspendedJobSetName  = "upgrade-test-suspended"
)

var jobSetCRDName = "jobsets." + jobset.GroupVersion.Group

var _ = ginkgo.Describe("Upgrade Validation", ginkgo.Ordered, func() {
	ginkgo.It("should have completed upgrade successfully", func() {
		ginkgo.By("Listing JobSets created before the upgrade")
		gomega.Eventually(func(g gomega.Gomega) {
			jsList := &jobset.JobSetList{}
			g.Expect(k8sClient.List(ctx, jsList, client.InNamespace(upgradeTestNamespace))).To(gomega.Succeed())
			g.Expect(jsList.Items).NotTo(gomega.BeEmpty(), "Should have at least one JobSet")
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("Waiting for mutating webhook to be ready")
		gomega.Eventually(func(g gomega.Gomega) {
			mwc := &admissionregistrationv1.MutatingWebhookConfiguration{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Name: "jobset-mutating-webhook-configuration"}, mwc)).To(gomega.Succeed())
			for _, webhook := range mwc.Webhooks {
				g.Expect(webhook.ClientConfig.CABundle).NotTo(gomega.BeEmpty())
			}
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("Waiting for validating webhook to be ready")
		gomega.Eventually(func(g gomega.Gomega) {
			vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Name: "jobset-validating-webhook-configuration"}, vwc)).To(gomega.Succeed())
			for _, webhook := range vwc.Webhooks {
				g.Expect(webhook.ClientConfig.CABundle).NotTo(gomega.BeEmpty())
			}
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.It("should have CA bundles injected in all CRD conversion webhooks", func() {
		gomega.Eventually(func(g gomega.Gomega) {
			crdList := &apiextensionsv1.CustomResourceDefinitionList{}
			g.Expect(k8sClient.List(ctx, crdList)).To(gomega.Succeed())

			for _, crd := range crdList.Items {
				if !strings.HasSuffix(crd.Name, "."+jobset.GroupVersion.Group) {
					continue
				}
				if crd.Spec.Conversion == nil || crd.Spec.Conversion.Strategy != apiextensionsv1.WebhookConverter {
					continue
				}
				if crd.Spec.Conversion.Webhook == nil || crd.Spec.Conversion.Webhook.ClientConfig == nil {
					continue
				}

				caBundle := crd.Spec.Conversion.Webhook.ClientConfig.CABundle
				g.Expect(caBundle).NotTo(gomega.BeEmpty(), "CA bundle should not be empty for CRD %s", crd.Name)
				g.Expect(string(caBundle)).To(gomega.ContainSubstring("-----BEGIN CERTIFICATE-----"),
					"CA bundle should contain a valid PEM certificate for CRD %s", crd.Name)
			}
		}, timeout, interval).Should(gomega.Succeed())
	})

	ginkgo.It("should keep v1alpha2 as the served storage version", func() {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: jobSetCRDName}, crd)).To(gomega.Succeed())
		var v1alpha2 *apiextensionsv1.CustomResourceDefinitionVersion
		for i := range crd.Spec.Versions {
			if crd.Spec.Versions[i].Name == jobset.GroupVersion.Version {
				v1alpha2 = &crd.Spec.Versions[i]
			}
		}
		gomega.Expect(v1alpha2).NotTo(gomega.BeNil())
		gomega.Expect(v1alpha2.Served).To(gomega.BeTrue())
		gomega.Expect(v1alpha2.Storage).To(gomega.BeTrue())
	})

	ginkgo.It("should read pre-existing JobSets without x509 errors", func() {
		for _, name := range []string{completedJobSetName, suspendedJobSetName} {
			key := types.NamespacedName{Name: name, Namespace: upgradeTestNamespace}
			gomega.Expect(k8sClient.Get(ctx, key, &jobset.JobSet{})).To(gomega.Succeed())
		}
	})

	ginkgo.It("should keep the status of a JobSet completed before the upgrade", func() {
		js := &jobset.JobSet{}
		gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: completedJobSetName, Namespace: upgradeTestNamespace}, js)).To(gomega.Succeed())
		gomega.Expect(js.Status.TerminalState).To(gomega.Equal(string(jobset.JobSetCompleted)))
		gomega.Expect(apimeta.IsStatusConditionTrue(js.Status.Conditions, string(jobset.JobSetCompleted))).To(gomega.BeTrue())
	})

	ginkgo.It("should have webhook secret with valid certificates", func() {
		secret := &corev1.Secret{}
		secretKey := types.NamespacedName{Name: "jobset-webhook-server-cert", Namespace: jobsetNS}
		gomega.Expect(k8sClient.Get(ctx, secretKey, secret)).To(gomega.Succeed())

		gomega.Expect(secret.Data).To(gomega.HaveKey("tls.crt"))
		gomega.Expect(secret.Data).To(gomega.HaveKey("tls.key"))
		gomega.Expect(secret.Data["tls.crt"]).NotTo(gomega.BeEmpty())
		gomega.Expect(secret.Data["tls.key"]).NotTo(gomega.BeEmpty())
	})

	ginkgo.It("should have healthy controller manager pods", func() {
		podList := &corev1.PodList{}
		listOpts := []client.ListOption{
			client.InNamespace(jobsetNS),
			client.MatchingLabels{"control-plane": "controller-manager"},
		}
		gomega.Expect(k8sClient.List(ctx, podList, listOpts...)).To(gomega.Succeed())
		gomega.Expect(podList.Items).NotTo(gomega.BeEmpty())

		for _, pod := range podList.Items {
			gomega.Expect(pod.Status.ContainerStatuses).NotTo(gomega.BeEmpty())
			for _, containerStatus := range pod.Status.ContainerStatuses {
				if containerStatus.Name == "manager" {
					gomega.Expect(containerStatus.Ready).To(gomega.BeTrue(),
						"Container %s in pod %s should be ready", containerStatus.Name, pod.Name)
					ginkgo.GinkgoLogr.Info("Pod health check",
						"pod", pod.Name,
						"container", containerStatus.Name,
						"restarts", containerStatus.RestartCount,
						"ready", containerStatus.Ready)
				}
			}
		}
	})

	ginkgo.It("should run a pre-existing suspended JobSet after resuming it", func() {
		key := types.NamespacedName{Name: suspendedJobSetName, Namespace: upgradeTestNamespace}

		ginkgo.By("Resuming the JobSet")
		gomega.Eventually(func(g gomega.Gomega) {
			js := &jobset.JobSet{}
			g.Expect(k8sClient.Get(ctx, key, js)).To(gomega.Succeed())
			js.Spec.Suspend = ptr.To(false)
			g.Expect(k8sClient.Update(ctx, js)).To(gomega.Succeed())
		}, timeout, interval).Should(gomega.Succeed())

		ginkgo.By("Waiting for the JobSet to complete")
		util.JobSetCompleted(ctx, k8sClient, &jobset.JobSet{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}, timeout)
	})

	ginkgo.It("should run a new JobSet created after the upgrade", func() {
		js := newTestJobSet("upgrade-validation-jobset")

		ginkgo.By("Creating test JobSet")
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		ginkgo.DeferCleanup(func() {
			gomega.Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, js))).To(gomega.Succeed())
		})
		ginkgo.GinkgoLogr.Info("Created test JobSet", "jobset", js.Name)

		util.JobSetCompleted(ctx, k8sClient, js, timeout)
	})

	// v1 ships unserved, so the API server never calls the conversion webhook
	// on a real upgrade yet. Serving v1 here exercises the conversion webhook
	// through the CA injected on the upgraded cluster, against JobSets stored
	// by the old release.
	ginkgo.When("v1 is served", ginkgo.Ordered, func() {
		ginkgo.BeforeAll(func() {
			setV1Served(true)
			ginkgo.DeferCleanup(func() { setV1Served(false) })
		})

		ginkgo.It("should read JobSets created before the upgrade as v1", func() {
			gomega.Eventually(func(g gomega.Gomega) {
				jsList := &jobsetv1.JobSetList{}
				g.Expect(k8sClient.List(ctx, jsList, client.InNamespace(upgradeTestNamespace))).To(gomega.Succeed(), "Should be able to list v1 JobSets (conversion webhook should be ready)")
				g.Expect(jsList.Items).NotTo(gomega.BeEmpty())
			}, timeout, interval).Should(gomega.Succeed())

			ginkgo.By("Checking the completed JobSet status converts to v1")
			js := &jobsetv1.JobSet{}
			gomega.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: completedJobSetName, Namespace: upgradeTestNamespace}, js)).To(gomega.Succeed())
			gomega.Expect(js.Status.TerminalState).To(gomega.Equal(string(jobsetv1.JobSetComplete)))
			gomega.Expect(apimeta.IsStatusConditionTrue(js.Status.Conditions, string(jobsetv1.JobSetComplete))).To(gomega.BeTrue())
		})

		ginkgo.It("should run a JobSet created through v1", func() {
			js := &jobsetv1.JobSet{}
			gomega.Expect(jobsetv1.Convert_v1alpha2_JobSet_To_v1_JobSet(newTestJobSet("upgrade-validation-v1"), js, nil)).To(gomega.Succeed())

			ginkgo.By("Creating test JobSet through v1")
			gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
			ginkgo.DeferCleanup(func() {
				gomega.Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, js))).To(gomega.Succeed())
			})

			gomega.Eventually(func(g gomega.Gomega) {
				got := &jobsetv1.JobSet{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(js), got)).To(gomega.Succeed())
				g.Expect(got.Status.TerminalState).To(gomega.Equal(string(jobsetv1.JobSetComplete)))
			}, timeout, interval).Should(gomega.Succeed())
		})
	})
})

func newTestJobSet(name string) *jobset.JobSet {
	return testing.MakeJobSet(name, upgradeTestNamespace).
		ReplicatedJob(testing.MakeReplicatedJob("workers").
			Job(testing.MakeJobTemplate("job", upgradeTestNamespace).PodSpec(testing.TestPodSpec).Obj()).
			Replicas(2).
			Obj()).
		Obj()
}

// setV1Served flips whether the JobSet CRD serves v1.
func setV1Served(served bool) {
	ginkgo.By(fmt.Sprintf("Setting v1 served to %t", served))
	gomega.Eventually(func(g gomega.Gomega) {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: jobSetCRDName}, crd)).To(gomega.Succeed())
		found := false
		for i := range crd.Spec.Versions {
			if crd.Spec.Versions[i].Name == jobsetv1.GroupVersion.Version {
				crd.Spec.Versions[i].Served = served
				found = true
			}
		}
		g.Expect(found).To(gomega.BeTrue(), "CRD has no v1 version")
		g.Expect(k8sClient.Update(ctx, crd)).To(gomega.Succeed())
	}, timeout, interval).Should(gomega.Succeed())
}
