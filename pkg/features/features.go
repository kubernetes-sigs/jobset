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

package features

import (
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/util/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
)

const (
	// owner: @GiuseppeTT
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/467-InPlaceRestart/README.md
	//
	// Enables in-place restart, allowing JobSet workloads to restart much faster by restarting
	// healthy Pods in-place to skip the Pod deletion+schedule+creation process.
	InPlaceRestart featuregate.Feature = "InPlaceRestart"

	// owner: @kannon92
	//
	// Enables TLSOptions for TLSMinVersion and CipherSuites for JobSet servers.
	// Graduated to GA; locked to its default (enabled).
	TLSOptions featuregate.Feature = "TLSOptions"

	// owner: @GiuseppeTT
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/262-ConfigurableFailurePolicy/README.md
	//
	// Enables the restart actions `RestartJob` and `RestartJobAndIgnoreMaxRestarts`, allowing JobSet to
	// recover from failures (i.e., failed Jobs) by recreating only the failed Job instead of all Jobs
	// as in `RestartJobSet`.
	RestartJob featuregate.Feature = "RestartJob"

	// owner: @aniket2405
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/463-ElasticJobsets/README.md
	//
	// ElasticJobSet enables the mutation of parallelism and completions for ReplicatedJobs
	// to support dynamic horizontal pod-level scaling.
	ElasticJobSet featuregate.Feature = "ElasticJobSet"

	// owner: @jianqiaol
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/1282-execution-attempts/README.md
	//
	// Enables tracking and propagating JobSet execution attempts as a monotonic counter.
	ExecutionAttemptsTracking featuregate.Feature = "ExecutionAttemptsTracking"

	// owner: @yindia
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/1186-active-deadline-seconds/README.md
	//
	// Enables enforcement of the JobSet-level spec.activeDeadlineSeconds, which bounds the
	// continuous active runtime of a JobSet before the controller marks it Failed and deletes
	// its active Jobs. The .status.startTime field is only maintained while this gate is
	// enabled; when the gate is off the controller clears any existing value.
	JobSetActiveDeadlineSeconds featuregate.Feature = "JobSetActiveDeadlineSeconds"

	// owner: @kehannon
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/969-WAS-integration/README.md
	//
	// JobSetWorkloadAwareSchedulingAPI enables integration with Workload-Aware Scheduling (WAS)
	// building blocks from scheduling.k8s.io, allowing users to configure gang scheduling,
	// topology constraints, and disruption policies on JobSets.
	JobSetWorkloadAwareSchedulingAPI featuregate.Feature = "JobSetWorkloadAwareSchedulingAPI"

	// owner: @kannon92
	//
	// MutablePodResourcesForSuspendedJobSets enables mutation of container/initContainer resource
	// requests/limits and claim references on a ReplicatedJob's pod template while the JobSet is suspended (or
	// getting suspended), so that integrators (e.g., Kueue/DWS) can right-size Pods before
	// the JobSet is resumed. This relies on the Kubernetes `MutablePodResourcesForSuspendedJobs`
	// feature gate, which was introduced as alpha (disabled by default) in Kubernetes 1.35.
	MutablePodResourcesForSuspendedJobSets featuregate.Feature = "MutablePodResourcesForSuspendedJobSets"

	// owner: @yindia
	// kep: https://github.com/kubernetes-sigs/jobset/blob/main/keps/969-WAS-integration/README.md
	//
	// JobSetGangOfGangs enables the composite PodGroup (gang of gangs) scheduling model.
	// It extends JobSetWorkloadAwareSchedulingAPI rather than replacing it: both use the
	// same spec.scheduling fields, and the two gates are meant to be enabled together.
	//
	// With it on, every JobSet with spec.scheduling compiles into one CompositePodGroup
	// tree (root, one child CompositePodGroup per ReplicatedJob group, leaf PodGroups,
	// linked through spec.parentCompositePodGroupName), the Alpha rules that keep the
	// top-level and per-ReplicatedJob models apart are dropped, and the root policy is
	// defaulted as described in KEP-969. With it off, the two models stay mutually
	// exclusive and behavior is unchanged.
	//
	// Requires Kubernetes 1.38+ serving the scheduling.k8s.io/v1beta1 CompositePodGroup
	// API (upstream CompositePodGroup feature gate enabled). Enabling JobSetGangOfGangs
	// without JobSetWorkloadAwareSchedulingAPI is rejected at startup; see
	// ValidateFeatureGates.
	JobSetGangOfGangs featuregate.Feature = "JobSetGangOfGangs"
)

func init() {
	runtime.Must(utilfeature.DefaultMutableFeatureGate.Add(defaultFeatureGates))
}

// defaultFeatureGates consists of all known JobSet-specific feature keys.
// To add a new feature, define a key for it above and add it here. The features will be
// available throughout JobSet binaries.
//
// Entries are separated from each other with blank lines to avoid sweeping gofmt changes
// when adding or removing one entry.
var defaultFeatureGates = map[featuregate.Feature]featuregate.FeatureSpec{
	InPlaceRestart: {Default: false, PreRelease: featuregate.Alpha},

	TLSOptions: {Default: true, PreRelease: featuregate.GA, LockToDefault: true},

	RestartJob: {Default: false, PreRelease: featuregate.Alpha},

	ElasticJobSet: {Default: false, PreRelease: featuregate.Alpha},

	ExecutionAttemptsTracking: {Default: false, PreRelease: featuregate.Alpha},

	JobSetActiveDeadlineSeconds: {Default: false, PreRelease: featuregate.Alpha},

	JobSetWorkloadAwareSchedulingAPI: {Default: false, PreRelease: featuregate.Alpha},

	MutablePodResourcesForSuspendedJobSets: {Default: false, PreRelease: featuregate.Alpha},

	JobSetGangOfGangs: {Default: false, PreRelease: featuregate.Alpha},
}

// ValidateFeatureGates rejects unsupported feature-gate combinations at startup. It is a
// fail-fast guard so an operator learns about a misconfiguration immediately rather than through
// silently inert behavior.
func ValidateFeatureGates() error {
	// JobSetGangOfGangs extends JobSetWorkloadAwareSchedulingAPI and is only reachable
	// through spec.scheduling, which the webhook rejects unless that gate is enabled.
	// Enabling it alone would look enabled but do nothing, so reject it at startup.
	if Enabled(JobSetGangOfGangs) && !Enabled(JobSetWorkloadAwareSchedulingAPI) {
		return fmt.Errorf("feature gate %s requires %s to be enabled", JobSetGangOfGangs, JobSetWorkloadAwareSchedulingAPI)
	}
	return nil
}

func SetFeatureGateDuringTest(tb testing.TB, f featuregate.Feature, value bool) {
	featuregatetesting.SetFeatureGateDuringTest(tb, utilfeature.DefaultFeatureGate, f, value)
}

// Enabled is helper for `utilfeature.DefaultFeatureGate.Enabled()`
func Enabled(f featuregate.Feature) bool {
	return utilfeature.DefaultFeatureGate.Enabled(f)
}
