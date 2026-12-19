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
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/features"
	"sigs.k8s.io/jobset/pkg/metrics"
	testutil "sigs.k8s.io/jobset/test/util"
)

// Terminal metrics are recorded by the controller running in this process, so
// the counters can be read directly. Each spec uses its own namespace, which
// keeps the (jobset_name, namespace) label pairs independent.
var _ = ginkgo.Describe("JobSet terminal metrics", func() {
	var ns *corev1.Namespace

	ginkgo.BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "jobset-metrics-ns-"}}
		gomega.Expect(k8sClient.Create(ctx, ns)).To(gomega.Succeed())
	})

	ginkgo.AfterEach(func() {
		gomega.Expect(testutil.DeleteNamespace(ctx, k8sClient, ns)).To(gomega.Succeed())
	})

	listJobs := func(js *jobset.JobSet) *batchv1.JobList {
		var jobList batchv1.JobList
		gomega.Expect(k8sClient.List(ctx, &jobList, client.InNamespace(js.Namespace))).To(gomega.Succeed())
		return &jobList
	}

	// touch changes a label on the JobSet so the controller reconciles the
	// already finished JobSet again.
	touch := func(js *jobset.JobSet, value string) {
		gomega.Eventually(func() error {
			var fetched jobset.JobSet
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: js.Name, Namespace: js.Namespace}, &fetched); err != nil {
				return err
			}
			if fetched.Labels == nil {
				fetched.Labels = map[string]string{}
			}
			fetched.Labels["metrics-test-touch"] = value
			return k8sClient.Update(ctx, &fetched)
		}, timeout, interval).Should(gomega.Succeed())
	}

	// expectCountedOnce checks the counter reaches 1 once the terminal status is
	// persisted and stays at 1 across later reconciles of the finished JobSet.
	expectCountedOnce := func(js *jobset.JobSet, counter func() float64) {
		gomega.Eventually(counter, timeout, interval).Should(gomega.Equal(1.0))
		for _, v := range []string{"a", "b", "c"} {
			touch(js, v)
		}
		gomega.Consistently(counter, shortDuration, interval).Should(gomega.Equal(1.0))
	}

	ginkgo.It("counts a completed JobSet once", func() {
		js := testJobSet(ns).Obj()
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		counter := func() float64 {
			return promtestutil.ToFloat64(metrics.CompletedTotal.WithLabelValues(js.Name, js.Namespace))
		}
		gomega.Expect(counter()).To(gomega.Equal(0.0))

		gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
		completeAllJobs(listJobs(js))
		testutil.JobSetCompleted(ctx, k8sClient, js, timeout)

		expectCountedOnce(js, counter)
		gomega.Expect(promtestutil.ToFloat64(metrics.FailedTotal.WithLabelValues(js.Name, js.Namespace))).To(gomega.Equal(0.0))
	})

	ginkgo.It("counts a failed JobSet once", func() {
		js := testJobSet(ns).Obj()
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		counter := func() float64 {
			return promtestutil.ToFloat64(metrics.FailedTotal.WithLabelValues(js.Name, js.Namespace))
		}
		gomega.Expect(counter()).To(gomega.Equal(0.0))

		gomega.Eventually(testutil.NumJobs, timeout, interval).WithArguments(ctx, k8sClient, js).Should(gomega.Equal(testutil.NumExpectedJobs(js)))
		failFirstMatchingJob(listJobs(js), "replicated-job-a")
		testutil.JobSetFailed(ctx, k8sClient, js, timeout)

		expectCountedOnce(js, counter)
		gomega.Expect(promtestutil.ToFloat64(metrics.CompletedTotal.WithLabelValues(js.Name, js.Namespace))).To(gomega.Equal(0.0))
	})

	ginkgo.It("counts an active deadline failure once", func() {
		features.SetFeatureGateDuringTest(ginkgo.GinkgoTB(), features.JobSetActiveDeadlineSeconds, true)

		js := testJobSet(ns).ActiveDeadlineSeconds(1).Obj()
		gomega.Expect(k8sClient.Create(ctx, js)).To(gomega.Succeed())
		deadline := func() float64 {
			return promtestutil.ToFloat64(metrics.ActiveDeadlineExceededTotal.WithLabelValues(js.Name, js.Namespace))
		}
		failed := func() float64 {
			return promtestutil.ToFloat64(metrics.FailedTotal.WithLabelValues(js.Name, js.Namespace))
		}

		testutil.JobSetFailed(ctx, k8sClient, js, timeout)

		expectCountedOnce(js, deadline)
		gomega.Expect(failed()).To(gomega.Equal(1.0))
	})
})
