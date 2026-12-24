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
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	jobsetv1 "sigs.k8s.io/jobset/api/jobset/v1"
	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/test/util"
)

const (
	timeout  = 10 * time.Minute
	interval = time.Millisecond * 250
)

var (
	k8sClient   client.Client
	ctx         context.Context
	jobsetNS    = getJobSetNamespace()
	upgradeFrom = os.Getenv("JOBSET_UPGRADE_FROM_VERSION")
)

func getJobSetNamespace() string {
	if ns := os.Getenv("NAMESPACE"); ns != "" {
		return ns
	}
	return "jobset-system"
}

func TestUpgrade(t *testing.T) {
	suiteName := "Upgrade Test Suite"
	if upgradeFrom != "" {
		suiteName = fmt.Sprintf("%s: %s -> current", suiteName, upgradeFrom)
	}
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, suiteName)
}

var _ = ginkgo.BeforeSuite(func() {
	if upgradeFrom == "" {
		ginkgo.Fail("JOBSET_UPGRADE_FROM_VERSION environment variable must be set")
	}

	ginkgo.GinkgoLogr.Info("Starting upgrade test suite",
		"upgradeFrom", upgradeFrom,
		"namespace", jobsetNS)

	ctx = context.Background()
	cfg := config.GetConfigOrDie()
	gomega.ExpectWithOffset(1, cfg).NotTo(gomega.BeNil())

	gomega.ExpectWithOffset(1, jobset.AddToScheme(scheme.Scheme)).To(gomega.Succeed())
	gomega.ExpectWithOffset(1, jobsetv1.AddToScheme(scheme.Scheme)).To(gomega.Succeed())
	gomega.ExpectWithOffset(1, batchv1.AddToScheme(scheme.Scheme)).To(gomega.Succeed())
	gomega.ExpectWithOffset(1, apiextensionsv1.AddToScheme(scheme.Scheme)).To(gomega.Succeed())

	var err error
	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	gomega.Expect(k8sClient).NotTo(gomega.BeNil())

	ginkgo.GinkgoLogr.Info("Waiting for JobSet to be available", "upgradeFrom", upgradeFrom)
	waitForAvailableStart := time.Now()
	util.JobSetReadyForTesting(ctx, k8sClient)
	ginkgo.GinkgoLogr.Info("JobSet is available",
		"upgradeFrom", upgradeFrom,
		"waitingTime", time.Since(waitForAvailableStart))
})
