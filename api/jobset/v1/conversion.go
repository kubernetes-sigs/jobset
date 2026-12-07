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

package v1

import (
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/conversion"
	"k8s.io/utils/ptr"

	"sigs.k8s.io/jobset/api/jobset/v1alpha2"
)

// This file holds the conversions between v1 and v1alpha2 that
// conversion-gen cannot generate. v1alpha2 is the hub (storage) version.
//
// The generated functions copy slices, maps and pointers without copying the
// data they point to, so the output shares memory with the input. The
// functions below clone anything they modify to keep the input unchanged.

// Convert_v1alpha2_JobSet_To_v1_JobSet converts a v1alpha2 JobSet to v1.
// v1 has no startupPolicy, so an InOrder startupPolicy is shown as a dependsOn
// chain, where every ReplicatedJob after the first depends on the previous one
// being Ready. The deprecated startupPolicy is not restored on the way back:
// a v1 write stores the chain as dependsOn.
func Convert_v1alpha2_JobSet_To_v1_JobSet(in *v1alpha2.JobSet, out *JobSet, s conversion.Scope) error {
	if err := autoConvert_v1alpha2_JobSet_To_v1_JobSet(in, out, s); err != nil {
		return err
	}
	if in.Spec.StartupPolicy == nil || in.Spec.StartupPolicy.StartupPolicyOrder != v1alpha2.InOrder {
		return nil
	}

	replicatedJobs := slices.Clone(out.Spec.ReplicatedJobs)
	for i := range replicatedJobs {
		if len(replicatedJobs[i].DependsOn) > 0 {
			return fmt.Errorf("replicatedJob %q sets dependsOn together with the InOrder startupPolicy", replicatedJobs[i].Name)
		}
		if i > 0 {
			replicatedJobs[i].DependsOn = []DependsOn{{Name: replicatedJobs[i-1].Name, Status: DependencyReady}}
		}
	}
	out.Spec.ReplicatedJobs = replicatedJobs
	return nil
}

// Convert_v1_JobSet_To_v1alpha2_JobSet converts a v1 JobSet to v1alpha2 with
// the default AnyOrder startupPolicy. dependsOn is kept as it is.
func Convert_v1_JobSet_To_v1alpha2_JobSet(in *JobSet, out *v1alpha2.JobSet, s conversion.Scope) error {
	if err := autoConvert_v1_JobSet_To_v1alpha2_JobSet(in, out, s); err != nil {
		return err
	}
	out.Spec.StartupPolicy = &v1alpha2.StartupPolicy{StartupPolicyOrder: v1alpha2.AnyOrder}
	return nil
}

// Convert_v1alpha2_JobSetSpec_To_v1_JobSetSpec drops startupPolicy, which has
// no v1 field. Convert_v1alpha2_JobSet_To_v1_JobSet maps an InOrder
// startupPolicy to dependsOn.
func Convert_v1alpha2_JobSetSpec_To_v1_JobSetSpec(in *v1alpha2.JobSetSpec, out *JobSetSpec, s conversion.Scope) error {
	return autoConvert_v1alpha2_JobSetSpec_To_v1_JobSetSpec(in, out, s)
}

// Convert_v1alpha2_JobSetStatus_To_v1_JobSetStatus renames the Completed
// condition type and terminal state to Complete.
func Convert_v1alpha2_JobSetStatus_To_v1_JobSetStatus(in *v1alpha2.JobSetStatus, out *JobSetStatus, s conversion.Scope) error {
	if err := autoConvert_v1alpha2_JobSetStatus_To_v1_JobSetStatus(in, out, s); err != nil {
		return err
	}
	from, to := string(v1alpha2.JobSetCompleted), string(JobSetComplete)
	out.Conditions = renameConditionType(out.Conditions, from, to)
	if out.TerminalState == from {
		out.TerminalState = to
	}
	return nil
}

// Convert_v1_JobSetStatus_To_v1alpha2_JobSetStatus renames the Complete
// condition type and terminal state back to Completed.
func Convert_v1_JobSetStatus_To_v1alpha2_JobSetStatus(in *JobSetStatus, out *v1alpha2.JobSetStatus, s conversion.Scope) error {
	if err := autoConvert_v1_JobSetStatus_To_v1alpha2_JobSetStatus(in, out, s); err != nil {
		return err
	}
	from, to := string(JobSetComplete), string(v1alpha2.JobSetCompleted)
	out.Conditions = renameConditionType(out.Conditions, from, to)
	if out.TerminalState == from {
		out.TerminalState = to
	}
	return nil
}

// renameConditionType returns conditions with the condition of type from
// renamed to to. It returns a copy when it renames, so the input is unchanged.
func renameConditionType(conditions []metav1.Condition, from, to string) []metav1.Condition {
	i := slices.IndexFunc(conditions, func(c metav1.Condition) bool { return c.Type == from })
	if i < 0 {
		return conditions
	}
	renamed := slices.Clone(conditions)
	renamed[i].Type = to
	return renamed
}

// Convert_v1alpha2_ReplicatedJobStatus_To_v1_ReplicatedJobStatus maps
// succeeded to complete.
func Convert_v1alpha2_ReplicatedJobStatus_To_v1_ReplicatedJobStatus(in *v1alpha2.ReplicatedJobStatus, out *ReplicatedJobStatus, s conversion.Scope) error {
	if err := autoConvert_v1alpha2_ReplicatedJobStatus_To_v1_ReplicatedJobStatus(in, out, s); err != nil {
		return err
	}
	out.Complete = in.Succeeded
	return nil
}

// Convert_v1_ReplicatedJobStatus_To_v1alpha2_ReplicatedJobStatus maps
// complete to succeeded.
func Convert_v1_ReplicatedJobStatus_To_v1alpha2_ReplicatedJobStatus(in *ReplicatedJobStatus, out *v1alpha2.ReplicatedJobStatus, s conversion.Scope) error {
	if err := autoConvert_v1_ReplicatedJobStatus_To_v1alpha2_ReplicatedJobStatus(in, out, s); err != nil {
		return err
	}
	out.Succeeded = in.Complete
	return nil
}

// Convert_v1alpha2_FailurePolicy_To_v1_FailurePolicy maps restartStrategy to
// restartPolicy.
func Convert_v1alpha2_FailurePolicy_To_v1_FailurePolicy(in *v1alpha2.FailurePolicy, out *FailurePolicy, s conversion.Scope) error {
	if err := autoConvert_v1alpha2_FailurePolicy_To_v1_FailurePolicy(in, out, s); err != nil {
		return err
	}
	out.RestartPolicy = nil
	if in.RestartStrategy != "" {
		out.RestartPolicy = ptr.To(JobSetRestartPolicy(in.RestartStrategy))
	}
	return nil
}

// Convert_v1_FailurePolicy_To_v1alpha2_FailurePolicy maps restartPolicy to
// restartStrategy.
func Convert_v1_FailurePolicy_To_v1alpha2_FailurePolicy(in *FailurePolicy, out *v1alpha2.FailurePolicy, s conversion.Scope) error {
	if err := autoConvert_v1_FailurePolicy_To_v1alpha2_FailurePolicy(in, out, s); err != nil {
		return err
	}
	out.RestartStrategy = v1alpha2.JobSetRestartStrategy(ptr.Deref(in.RestartPolicy, ""))
	return nil
}
