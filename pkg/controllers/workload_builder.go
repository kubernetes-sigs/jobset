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

package controllers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	schedulingv1alpha3 "k8s.io/api/scheduling/v1alpha3"
	schedulingv1beta1 "k8s.io/api/scheduling/v1beta1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	workloadbuilder "k8s.io/component-helpers/scheduling/schedulingv1/workloadbuilder"
	"k8s.io/utils/ptr"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	jobsetutil "sigs.k8s.io/jobset/pkg/util"
)

// schedulingRootPath is the field path at which every WorkloadItem's
// scheduling building blocks are embedded in the JobSet API, used to
// generate field-path-accurate validation errors.
var schedulingRootPath = field.NewPath("spec", "scheduling")

// jobSetOwnerRef returns a non-controller OwnerReference for the JobSet,
// suitable for use with the workloadbuilder. The actual controller reference
// is set via ctrl.SetControllerReference in the reconciler.
func jobSetOwnerRef(js *jobset.JobSet) *metav1.OwnerReference {
	return &metav1.OwnerReference{
		APIVersion: jobset.GroupVersion.String(),
		Kind:       "JobSet",
		Name:       js.Name,
		UID:        js.UID,
	}
}

// buildOpts returns the BuildOptions common to all builder invocations for a JobSet.
func buildOpts(js *jobset.JobSet) workloadbuilder.BuildOptions {
	return workloadbuilder.BuildOptions{
		Name:      workloadName(js),
		Namespace: js.Namespace,
		Owner:     jobSetOwnerRef(js),
		AllowedPolicies: []workloadbuilder.SchedulingPolicyOption{
			workloadbuilder.BasicPolicy,
			workloadbuilder.GangPolicy,
		},
		AllowedDisruptionModes: []workloadbuilder.DisruptionModeOption{
			workloadbuilder.SingleMode,
			workloadbuilder.AllMode,
		},
		// JobSet is an out-of-tree controller, so we let the workloadbuilder
		// run declarative validation on the building blocks for us.
		DisableDeclarativeValidation: false,
	}
}

// mapCompositePolicyInput maps a composite JobSet or ReplicatedJob policy to
// the leaf PodGroup policy used by the alpha implementation. Composite groups
// are not materialized yet, so only the policy variant is carried over; a gang's
// PodGroup minCount is derived from the represented pods by the controller.
func mapCompositePolicyInput(policy *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy, pathElements []string) workloadbuilder.PolicyInput {
	if policy == nil {
		return workloadbuilder.PolicyInput{}
	}
	wlPolicy := &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{}
	if policy.Basic != nil {
		wlPolicy.Basic = &schedulingv1alpha3.WorkloadPodGroupBasicSchedulingPolicy{}
	}
	if policy.Gang != nil {
		wlPolicy.Gang = &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{}
	}
	return workloadbuilder.PolicyInput{
		PodGroupData: wlPolicy,
		PathElements: pathElements,
	}
}

// mapPodPolicyInput maps an individual Job's leaf policy directly to the
// workloadbuilder input.
func mapPodPolicyInput(policy *schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy, pathElements []string) workloadbuilder.PolicyInput {
	if policy == nil {
		return workloadbuilder.PolicyInput{}
	}
	return workloadbuilder.PolicyInput{
		PodGroupData: policy.DeepCopy(),
		PathElements: pathElements,
	}
}

// mapCompositeConstraintsInput maps composite constraints to the leaf PodGroup
// constraints used by the alpha implementation, which does not materialize
// CompositePodGroups yet.
func mapCompositeConstraintsInput(constraints *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingConstraints, pathElements []string) workloadbuilder.ConstraintsInput {
	if constraints == nil {
		return workloadbuilder.ConstraintsInput{}
	}
	return workloadbuilder.ConstraintsInput{
		PodGroupData: &schedulingv1alpha3.WorkloadPodGroupSchedulingConstraints{
			Topology: append([]schedulingv1alpha3.TopologyConstraint(nil), constraints.Topology...),
		},
		PathElements: pathElements,
	}
}

// mapPodConstraintsInput maps an individual Job's leaf constraints directly
// to the workloadbuilder input.
func mapPodConstraintsInput(constraints *schedulingv1alpha3.WorkloadPodGroupSchedulingConstraints, pathElements []string) workloadbuilder.ConstraintsInput {
	if constraints == nil {
		return workloadbuilder.ConstraintsInput{}
	}
	return workloadbuilder.ConstraintsInput{
		PodGroupData: constraints.DeepCopy(),
		PathElements: pathElements,
	}
}

// mapCompositeDisruptionInput maps a composite disruption mode to the leaf
// PodGroup mode used by the alpha implementation.
func mapCompositeDisruptionInput(disruption *schedulingv1alpha3.WorkloadCompositePodGroupDisruptionMode, pathElements []string) workloadbuilder.DisruptionModeInput {
	if disruption == nil {
		return workloadbuilder.DisruptionModeInput{}
	}
	wlDisruption := &schedulingv1alpha3.WorkloadPodGroupDisruptionMode{}
	if disruption.Single != nil {
		wlDisruption.Single = &schedulingv1alpha3.WorkloadPodGroupSingleDisruptionMode{}
	}
	if disruption.All != nil {
		wlDisruption.All = &schedulingv1alpha3.WorkloadPodGroupAllDisruptionMode{}
	}
	return workloadbuilder.DisruptionModeInput{
		PodGroupData: wlDisruption,
		PathElements: pathElements,
	}
}

// mapPodDisruptionInput maps an individual Job's leaf disruption mode directly
// to the workloadbuilder input.
func mapPodDisruptionInput(disruption *schedulingv1alpha3.WorkloadPodGroupDisruptionMode, pathElements []string) workloadbuilder.DisruptionModeInput {
	if disruption == nil {
		return workloadbuilder.DisruptionModeInput{}
	}
	return workloadbuilder.DisruptionModeInput{
		PodGroupData: disruption.DeepCopy(),
		PathElements: pathElements,
	}
}

// mapResourceClaimsInput maps workload resource claims to the workloadbuilder input.
func mapResourceClaimsInput(claims []schedulingv1alpha3.WorkloadPodGroupResourceClaim, pathElements []string) workloadbuilder.ResourceClaimsInput {
	if len(claims) == 0 {
		return workloadbuilder.ResourceClaimsInput{}
	}
	wlClaims := make([]schedulingv1alpha3.WorkloadPodGroupResourceClaim, len(claims))
	for i := range claims {
		claims[i].DeepCopyInto(&wlClaims[i])
	}
	return workloadbuilder.ResourceClaimsInput{
		PodGroupData: wlClaims,
		PathElements: pathElements,
	}
}

// gangMinCountCallback returns a SchedulingConfigFunc that defaults the gang
// minCount to the given value when the user left it unset. This is used to
// default minCount to parallelism * replicas for a ReplicatedJob.
func gangMinCountCallback(minCount int32) workloadbuilder.SchedulingConfigFunc {
	return func(cfg *workloadbuilder.SchedulingConfig) {
		if cfg.Policy != nil && cfg.Policy.Gang != nil && cfg.Policy.Gang.MinCount == nil {
			cfg.Policy.Gang.MinCount = ptr.To(minCount)
		}
	}
}

// defaultGangConfig returns a SchedulingConfig that defaults to Gang scheduling.
func defaultGangConfig() *workloadbuilder.SchedulingConfig {
	return &workloadbuilder.SchedulingConfig{
		Policy: &workloadbuilder.SchedulingPolicy{
			Gang: &workloadbuilder.GangSchedulingPolicy{},
		},
	}
}

// SchedulingGroupName deterministically names the WorkloadItem/PodGroupTemplate
// formed by grouping one or more ReplicatedJobs under a single
// ReplicatedJobScheduling's targetReplicatedJobs list.
func SchedulingGroupName(targets []string) string {
	return strings.Join(targets, "-")
}

// duplicateSchedulingGroupNameError indicates that two different scheduling
// inputs (a ReplicatedJob's own name, a replicatedJobs grouping, or a
// per-Job scheduling item) produced the same generated WorkloadItem name,
// which would compile into two identically named PodGroupTemplates.
type duplicateSchedulingGroupNameError struct {
	name string
}

func (e *duplicateSchedulingGroupNameError) Error() string {
	return fmt.Sprintf("generated scheduling group name %q is not unique: rename the colliding ReplicatedJob or replicatedJobs targetReplicatedJobs grouping so generated PodGroupTemplate names don't collide", e.name)
}

// buildTopLevelGangItem creates a single WorkloadItem for top-level gang scheduling
// where all ReplicatedJobs are ganged together in a single PodGroup.
func buildTopLevelGangItem(js *jobset.JobSet) *workloadbuilder.WorkloadItem {
	scheduling := js.Spec.Scheduling

	policy := scheduling.SchedulingPolicy

	input := workloadbuilder.WorkloadInput{
		Policy:      mapCompositePolicyInput(policy, []string{"schedulingPolicy"}),
		Constraints: mapCompositeConstraintsInput(scheduling.SchedulingConstraints, []string{"schedulingConstraints"}),
	}
	if scheduling.DisruptionMode != nil {
		input.DisruptionMode = mapCompositeDisruptionInput(scheduling.DisruptionMode, []string{"disruptionMode"})
	}

	// For top-level gang, compute total minCount across all ReplicatedJobs.
	totalMin := totalMinCount(js)

	// Propagate priorityClassName from the first ReplicatedJob.
	defaultCfg := defaultGangConfig()
	if len(js.Spec.ReplicatedJobs) > 0 {
		defaultCfg.PriorityClassName = js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.PriorityClassName
	}

	return &workloadbuilder.WorkloadItem{
		Name:          topLevelTemplateName(js),
		Path:          schedulingRootPath,
		DefaultConfig: defaultCfg,
		Input:         input,
		Callbacks: []workloadbuilder.SchedulingConfigFunc{
			gangMinCountCallback(totalMin),
		},
	}
}

// buildPerRJItem creates a WorkloadItem for a single ReplicatedJob that has no
// dedicated replicatedJobs entry, using the JobSet's global scheduling
// configuration.
func buildPerRJItem(js *jobset.JobSet, rjob *jobset.ReplicatedJob, globalScheduling *jobset.JobSetScheduling) *workloadbuilder.WorkloadItem {
	input := globalSchedulingInput(globalScheduling)

	minCount := computeMinCount(rjob)

	defaultCfg := defaultGangConfig()
	defaultCfg.PriorityClassName = rjob.Template.Spec.Template.Spec.PriorityClassName

	return &workloadbuilder.WorkloadItem{
		Name:          perRJTemplateName(js, rjob.Name),
		Path:          schedulingRootPath,
		DefaultConfig: defaultCfg,
		Input:         input,
		Callbacks: []workloadbuilder.SchedulingConfigFunc{
			gangMinCountCallback(minCount),
		},
	}
}

// buildGroupItem creates a single WorkloadItem shared by every ReplicatedJob a
// ReplicatedJobScheduling targets, so they are compiled into one PodGroup.
// members must be non-empty and contain only ReplicatedJobs that were resolved
// from leafPolicy.TargetReplicatedJobs.
func buildGroupItem(js *jobset.JobSet, members []*jobset.ReplicatedJob, leafPolicy *jobset.ReplicatedJobScheduling, globalScheduling *jobset.JobSetScheduling) *workloadbuilder.WorkloadItem {
	groupName := SchedulingGroupName(leafPolicy.TargetReplicatedJobs)

	leafSchedulingPolicy := leafPolicy.SchedulingPolicy

	var input workloadbuilder.WorkloadInput
	if leafSchedulingPolicy != nil {
		input.Policy = mapCompositePolicyInput(leafSchedulingPolicy, []string{"replicatedJobs", groupName, "schedulingPolicy"})
	}
	if leafPolicy.SchedulingConstraints != nil {
		input.Constraints = mapCompositeConstraintsInput(leafPolicy.SchedulingConstraints, []string{"replicatedJobs", groupName, "schedulingConstraints"})
	}
	if leafPolicy.DisruptionMode != nil {
		input.DisruptionMode = mapCompositeDisruptionInput(leafPolicy.DisruptionMode, []string{"replicatedJobs", groupName, "disruptionMode"})
	}

	// If the leaf policy didn't set policy/constraints/disruption, fall back to global.
	globalInput := globalSchedulingInput(globalScheduling)
	if input.Policy.PodGroupData == nil {
		input.Policy = globalInput.Policy
	}
	if input.Constraints.PodGroupData == nil {
		input.Constraints = globalInput.Constraints
	}
	if input.DisruptionMode.PodGroupData == nil {
		input.DisruptionMode = globalInput.DisruptionMode
	}

	var totalMin int32
	for _, rjob := range members {
		totalMin += computeMinCount(rjob)
	}

	defaultCfg := defaultGangConfig()
	defaultCfg.PriorityClassName = members[0].Template.Spec.Template.Spec.PriorityClassName

	return &workloadbuilder.WorkloadItem{
		Name:          groupTemplateName(js, leafPolicy.TargetReplicatedJobs),
		Path:          schedulingRootPath,
		DefaultConfig: defaultCfg,
		Input:         input,
		Callbacks: []workloadbuilder.SchedulingConfigFunc{
			gangMinCountCallback(totalMin),
		},
	}
}

// buildJobItem creates a WorkloadItem for a single Job (replica) of a
// ReplicatedJob whose leaf policy configures job, so this
// one replica is compiled into its own independent PodGroup instead of
// sharing a single PodGroup with the ReplicatedJob's other replicas (the
// Gang-of-Gangs per-Job model). Callers must only invoke this for policies
// that have already been validated to target exactly one ReplicatedJob.
func buildJobItem(js *jobset.JobSet, rjob *jobset.ReplicatedJob, jobIdx int, jobPolicy *jobset.JobScheduling, globalScheduling *jobset.JobSetScheduling) *workloadbuilder.WorkloadItem {
	itemName := perJobTemplateName(js, rjob.Name, jobIdx)

	// A non-zero Gang.MinCount is always the user's explicit quorum; the webhook
	// never persists a derived value into spec. An unset (0) value falls through
	// to the gangMinCountCallback below, which recomputes this Job's own
	// parallelism so ElasticJobSet scaling keeps minCount in sync.
	policy := jobPolicy.SchedulingPolicy

	var input workloadbuilder.WorkloadInput
	if policy != nil {
		input.Policy = mapPodPolicyInput(policy, []string{"replicatedJobs", rjob.Name, "job", "schedulingPolicy"})
	}
	if jobPolicy.SchedulingConstraints != nil {
		input.Constraints = mapPodConstraintsInput(jobPolicy.SchedulingConstraints, []string{"replicatedJobs", rjob.Name, "job", "schedulingConstraints"})
	}
	if jobPolicy.DisruptionMode != nil {
		input.DisruptionMode = mapPodDisruptionInput(jobPolicy.DisruptionMode, []string{"replicatedJobs", rjob.Name, "job", "disruptionMode"})
	}
	if len(jobPolicy.ResourceClaims) > 0 {
		input.ResourceClaims = mapResourceClaimsInput(jobPolicy.ResourceClaims, []string{"replicatedJobs", rjob.Name, "job", "resourceClaims"})
	}

	// Fall back to the JobSet's global scheduling policy, constraints, and
	// disruption mode when job didn't set them, matching the leaf-level
	// fallback behavior used for grouped/per-RJ PodGroups.
	globalInput := globalSchedulingInput(globalScheduling)
	if input.Policy.PodGroupData == nil {
		input.Policy = globalInput.Policy
	}
	if input.Constraints.PodGroupData == nil {
		input.Constraints = globalInput.Constraints
	}
	if input.DisruptionMode.PodGroupData == nil {
		input.DisruptionMode = globalInput.DisruptionMode
	}

	// Each Job's own gang is sized to its own parallelism (the pods within
	// that single replica), not the ReplicatedJob's total pod count across
	// every replica.
	minCount := jobsetutil.JobParallelism(rjob)

	defaultCfg := defaultGangConfig()
	defaultCfg.PriorityClassName = rjob.Template.Spec.Template.Spec.PriorityClassName

	return &workloadbuilder.WorkloadItem{
		Name:          itemName,
		Path:          schedulingRootPath,
		DefaultConfig: defaultCfg,
		Input:         input,
		Callbacks: []workloadbuilder.SchedulingConfigFunc{
			gangMinCountCallback(minCount),
		},
	}
}

// globalSchedulingInput maps the JobSet-level scheduling configuration to a
// WorkloadInput usable as a fallback by ReplicatedJobs or groups that don't set
// their own leaf-level policy/constraints/disruption.
func globalSchedulingInput(globalScheduling *jobset.JobSetScheduling) workloadbuilder.WorkloadInput {
	var input workloadbuilder.WorkloadInput
	if globalScheduling == nil {
		return input
	}
	if globalScheduling.SchedulingPolicy != nil {
		input.Policy = mapCompositePolicyInput(globalScheduling.SchedulingPolicy, []string{"schedulingPolicy"})
	}
	if globalScheduling.SchedulingConstraints != nil {
		input.Constraints = mapCompositeConstraintsInput(globalScheduling.SchedulingConstraints, []string{"schedulingConstraints"})
	}
	if globalScheduling.DisruptionMode != nil {
		input.DisruptionMode = mapCompositeDisruptionInput(globalScheduling.DisruptionMode, []string{"disruptionMode"})
	}
	return input
}

// schedulingBuilder pairs a compiled workloadbuilder.Builder with the field path
// and 64-bit represented pod count of the JobSet scheduling entry it came from,
// so admission validation can report accurate errors without int32 truncation.
type schedulingBuilder struct {
	builder         *workloadbuilder.Builder
	path            *field.Path
	representedPods int64
}

// newBuildersForJobSet creates a workloadbuilder.Builder for the given JobSet.
// For top-level gang mode (single PodGroup), it creates one item. For per-RJ mode,
// it creates one item per replicatedJobs group (which may span more than
// one ReplicatedJob) plus one item for every ReplicatedJob not covered by a group.
// Since the workloadbuilder only supports single-item trees, in per-RJ mode we
// return multiple builders.
func newBuildersForJobSet(js *jobset.JobSet) ([]*workloadbuilder.Builder, error) {
	items, _, err := compileBuildersForJobSet(js, schedulingRootPath)
	if err != nil {
		return nil, err
	}
	builders := make([]*workloadbuilder.Builder, len(items))
	for i := range items {
		builders[i] = items[i].builder
	}
	return builders, nil
}

func compileBuildersForJobSet(js *jobset.JobSet, rootPath *field.Path) ([]schedulingBuilder, field.ErrorList, error) {
	scheduling := js.Spec.Scheduling
	opts := buildOpts(js)

	if UseTopLevelGang(js.Spec.Scheduling) {
		var totalPods int64
		for i := range js.Spec.ReplicatedJobs {
			totalPods += int64(jobsetutil.JobParallelism(&js.Spec.ReplicatedJobs[i])) * int64(js.Spec.ReplicatedJobs[i].Replicas)
		}
		item := buildTopLevelGangItem(js)
		return []schedulingBuilder{{
			builder:         workloadbuilder.NewBuilder(item, opts),
			path:            rootPath,
			representedPods: totalPods,
		}}, nil, nil
	}

	rjobsByName := make(map[string]*jobset.ReplicatedJob, len(js.Spec.ReplicatedJobs))
	for i := range js.Spec.ReplicatedJobs {
		rjobsByName[js.Spec.ReplicatedJobs[i].Name] = &js.Spec.ReplicatedJobs[i]
	}

	var items []schedulingBuilder
	var validationErrs field.ErrorList
	// seenNames tracks every WorkloadItem/PodGroupTemplate name generated so
	// far. Names are derived independently for grouped policies
	// (groupTemplateName), per-Job items (perJobTemplateName), and ungrouped
	// ReplicatedJobs (perRJTemplateName). Each name carries a hash over the
	// source object's kind/namespace/identity, so a human-readable prefix
	// collision (e.g. a group targeting ["leader","worker"] joins to
	// "leader-worker", matching a ReplicatedJob literally named "leader-worker")
	// no longer produces the same generated name. This guard remains as a
	// safety net so PodGroupTemplates are never silently overwritten, failing
	// loudly here rather than opaquely at Workload creation.
	seenNames := sets.New[string]()
	addBuilder := func(item *workloadbuilder.WorkloadItem, itemPath *field.Path, representedPods int64) error {
		if seenNames.Has(item.Name) {
			return &duplicateSchedulingGroupNameError{name: item.Name}
		}
		seenNames.Insert(item.Name)
		items = append(items, schedulingBuilder{
			builder:         workloadbuilder.NewBuilder(item, opts),
			path:            itemPath,
			representedPods: representedPods,
		})
		return nil
	}

	grouped := sets.New[string]()
	if scheduling != nil {
		for i := range scheduling.ReplicatedJobs {
			policy := &scheduling.ReplicatedJobs[i]
			entryPath := rootPath.Child("replicatedJobs").Index(i)
			var members []*jobset.ReplicatedJob
			for _, name := range policy.TargetReplicatedJobs {
				rjob, ok := rjobsByName[name]
				if !ok {
					// Invalid target name; reported separately by webhook validation.
					continue
				}
				members = append(members, rjob)
				grouped.Insert(name)
			}
			if len(members) == 0 {
				continue
			}
			// job switches this entry to the Gang-of-Gangs
			// per-Job model: each replica (Job) of the targeted ReplicatedJob
			// compiles into its own independent WorkloadItem/PodGroup instead
			// of one PodGroup shared across every replica. Webhook validation
			// guarantees exactly one member in this case.
			if policy.Job != nil {
				rjob := members[0]
				if rjob.Replicas < 1 {
					if len(policy.TargetReplicatedJobs) == 1 {
						validationErrs = append(validationErrs, field.Invalid(
							entryPath.Child("job"),
							rjob.Replicas,
							fmt.Sprintf("replicatedJob %q must have at least 1 replica when job scheduling is configured", rjob.Name),
						))
					}
					continue
				}
				podsPerJob := int64(jobsetutil.JobParallelism(rjob))
				for jobIdx := 0; jobIdx < int(rjob.Replicas); jobIdx++ {
					item := buildJobItem(js, rjob, jobIdx, policy.Job, scheduling)
					if err := addBuilder(item, entryPath.Child("job"), podsPerJob); err != nil {
						return nil, nil, err
					}
				}
				continue
			}
			var groupPods int64
			for _, rjob := range members {
				groupPods += int64(jobsetutil.JobParallelism(rjob)) * int64(rjob.Replicas)
			}
			item := buildGroupItem(js, members, policy, scheduling)
			if err := addBuilder(item, entryPath, groupPods); err != nil {
				return nil, nil, err
			}
		}
	}

	for i := range js.Spec.ReplicatedJobs {
		rjob := &js.Spec.ReplicatedJobs[i]
		if grouped.Has(rjob.Name) {
			continue
		}
		pods := int64(jobsetutil.JobParallelism(rjob)) * int64(rjob.Replicas)
		item := buildPerRJItem(js, rjob, scheduling)
		if err := addBuilder(item, rootPath, pods); err != nil {
			return nil, nil, err
		}
	}
	return items, validationErrs, nil
}

// buildWorkloadFromBuilders compiles the Workload from the builders. Since each builder
// produces a Workload with a single PodGroupTemplate (the library's current limitation),
// we merge all templates into a single Workload when there are multiple builders.
func buildWorkloadFromBuilders(builders []*workloadbuilder.Builder) (*schedulingv1beta1.Workload, error) {
	if len(builders) == 0 {
		return nil, errors.New("no scheduling items were compiled from spec.scheduling")
	}
	if len(builders) == 1 {
		return builders[0].BuildWorkload()
	}

	// Multiple builders (per-RJ mode): build each and merge templates.
	var allTemplates []schedulingv1beta1.PodGroupTemplate
	base, err := builders[0].BuildWorkload()
	if err != nil {
		return nil, err
	}
	for i, b := range builders {
		wl, err := b.BuildWorkload()
		if err != nil {
			return nil, err
		}
		if i > 0 && !apiequality.Semantic.DeepEqual(wl.Spec.ControllerRef, base.Spec.ControllerRef) {
			return nil, fmt.Errorf("cannot merge Workloads with different controller references")
		}
		allTemplates = append(allTemplates, wl.Spec.PodGroupTemplates...)
	}

	// The builders intentionally differ only in their PodGroupTemplates. Keep
	// the common Workload-level fields from the first builder and fail loudly if
	// that assumption stops being true for controller references.
	base.Spec.PodGroupTemplates = allTemplates
	return base, nil
}

// ValidateSchedulingWithBuilder validates the scheduling configuration of a JobSet
// using the workloadbuilder's Validate method. This runs declarative validation on
// the building blocks and the complex cross-field controller-policy checks.
func ValidateSchedulingWithBuilder(ctx context.Context, js *jobset.JobSet, rootPath *field.Path) field.ErrorList {
	items, validationErrs, err := compileBuildersForJobSet(js, rootPath)
	if err != nil {
		var dupErr *duplicateSchedulingGroupNameError
		if errors.As(err, &dupErr) {
			return field.ErrorList{field.Invalid(rootPath.Child("replicatedJobs"), dupErr.name, dupErr.Error())}
		}
		return field.ErrorList{field.InternalError(rootPath, err)}
	}
	var allErrs field.ErrorList
	allErrs = append(allErrs, validationErrs...)
	// A Workload requires at least one PodGroupTemplate. Reject configurations
	// that compile zero templates at admission rather than failing Workload
	// compilation on every reconcile.
	if len(items) == 0 && len(allErrs) == 0 {
		return field.ErrorList{field.Invalid(rootPath, 0, "must compile to at least one PodGroupTemplate")}
	}
	// Each builder compiles into one PodGroupTemplate, and the upstream Workload
	// API caps a Workload at WorkloadMaxPodGroupTemplates. Reject the JobSet here
	// rather than let Workload creation fail as Invalid on every reconcile (e.g.
	// job: {} on a ReplicatedJob with replicas > 8), which would create no Jobs.
	if len(items) > schedulingv1beta1.WorkloadMaxPodGroupTemplates {
		return append(allErrs, field.TooMany(rootPath, len(items), schedulingv1beta1.WorkloadMaxPodGroupTemplates))
	}
	reportedZeroPodPaths := sets.New[string]()
	for _, item := range items {
		errs := item.builder.Validate(ctx, workloadbuilder.ValidationInput{})
		if len(errs) > 0 {
			allErrs = append(allErrs, errs...)
			continue
		}
		// The upstream scheduling/v1beta1 Workload API enforces gang.minCount >= 1.
		// Declarative validation above runs on user inputs where derived gang
		// minCounts are unset; compile the template to reject any derived gang
		// PodGroupTemplate whose minCount would be 0 (for example from replicas,
		// parallelism, or completions set to 0), which would otherwise fail
		// Workload creation as Invalid on every reconcile.
		wl, err := item.builder.BuildWorkload()
		if err != nil {
			allErrs = append(allErrs, field.InternalError(item.path, err))
			continue
		}
		for _, tmpl := range wl.Spec.PodGroupTemplates {
			if tmpl.SchedulingPolicy.Gang != nil && item.representedPods < 1 && tmpl.SchedulingPolicy.Gang.MinCount < 1 {
				pathKey := item.path.String()
				if !reportedZeroPodPaths.Has(pathKey) {
					reportedZeroPodPaths.Insert(pathKey)
					allErrs = append(allErrs, field.Invalid(
						item.path,
						item.representedPods,
						"must represent at least 1 pod for gang scheduling (derived gang minCount must be >= 1)",
					))
				}
			}
		}
	}
	return allErrs
}
