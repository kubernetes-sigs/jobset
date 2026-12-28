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
	"fmt"
	"strconv"

	schedulingv1alpha3 "k8s.io/api/scheduling/v1alpha3"
	schedulingv1beta1 "k8s.io/api/scheduling/v1beta1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	workloadbuilder "k8s.io/component-helpers/scheduling/schedulingv1/workloadbuilder"
	"k8s.io/utils/ptr"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	jobsetutil "sigs.k8s.io/jobset/pkg/util"
)

// buildCompositeWorkload compiles a JobSet's scheduling configuration into a
// Workload whose templates form the uniform CompositePodGroup (gang of gangs)
// tree described in the Gang of Gangs Support section of KEP-969.
//
// It is used whenever the JobSetGangOfGangs feature gate is enabled and
// spec.scheduling is set, regardless of which levels the user configured. The
// flat single-PodGroup-per-template path (buildWorkload) is unchanged and still
// handles the gate-off models.
//
// The tree is:
//
//	root CompositePodGroup        level 1: top-level policy
//	  group CompositePodGroup     level 2: one per replicatedJobs entry, plus one
//	                              per ReplicatedJob that no entry targets
//	    leaf PodGroup(s)          level 3: one per targeted ReplicatedJob, or one
//	                              per Job when the entry sets job
//
// Every leaf holds the pods of a single pod template. Grouping ReplicatedJobs
// happens at the CompositePodGroup level, never inside a PodGroup.
func buildCompositeWorkload(js *jobset.JobSet) (*schedulingv1beta1.Workload, error) {
	root := newCompositeRootItem(js)
	return workloadbuilder.NewBuilder(root, buildOpts(js)).BuildWorkload()
}

// validateCompositeWorkload runs the workloadbuilder's declarative and
// cross-field validation over the composite tree: among others, the
// parent-child rules (a Gang node's children are Gang, an All node's children
// are All, and a Basic node is not All).
func validateCompositeWorkload(ctx context.Context, js *jobset.JobSet, rootPath *field.Path) field.ErrorList {
	root := newCompositeRootItem(js)
	// Upstream caps every node at WorkloadMaxPodGroupTemplates composite children
	// and WorkloadMaxPodGroupTemplates leaves, and the workloadbuilder reports a
	// violation as an Internal error. The reachable cases are more than 8 level-2
	// groups under the root (entries plus untargeted ReplicatedJobs), more than 8
	// targets in an entry without job, and an entry with job on a ReplicatedJob
	// with more than 8 replicas. Report them as a field error instead.
	if err := checkCompositeFanout(root, rootPath.Child("replicatedJobs")); err != nil {
		return field.ErrorList{err}
	}
	return workloadbuilder.NewBuilder(root, buildOpts(js)).Validate(ctx, workloadbuilder.ValidationInput{})
}

// checkCompositeFanout returns a TooMany error for the first node whose
// composite or leaf children exceed the upstream per-node cap.
func checkCompositeFanout(item *workloadbuilder.WorkloadItem, path *field.Path) *field.Error {
	var composites, leaves int
	for _, c := range item.Children {
		if len(c.Children) > 0 {
			composites++
		} else {
			leaves++
		}
	}
	if composites > schedulingv1beta1.WorkloadMaxPodGroupTemplates {
		return field.TooMany(path, composites, schedulingv1beta1.WorkloadMaxPodGroupTemplates)
	}
	if leaves > schedulingv1beta1.WorkloadMaxPodGroupTemplates {
		return field.TooMany(path, leaves, schedulingv1beta1.WorkloadMaxPodGroupTemplates)
	}
	for _, c := range item.Children {
		if err := checkCompositeFanout(c, path); err != nil {
			return err
		}
	}
	return nil
}

// compositeGroup is one level-2 group of the uniform tree: either a
// replicatedJobs entry or a ReplicatedJob that no entry targets.
type compositeGroup struct {
	// index is the group's position among the level-2 groups. Entries use their
	// position in spec.scheduling.replicatedJobs; untargeted ReplicatedJobs take
	// the next indexes, in spec.replicatedJobs order, so they read as implicit
	// trailing entries.
	index int
	// targets are the ReplicatedJob names of the group, in entry order.
	targets []string
	// members are the resolved ReplicatedJobs of the group.
	members []*jobset.ReplicatedJob
	// entry is the replicatedJobs entry, or nil for an untargeted ReplicatedJob.
	entry *jobset.ReplicatedJobScheduling
}

// compositeGroups returns the level-2 groups of the uniform tree in a stable
// order: one per replicatedJobs entry that resolves at least one ReplicatedJob,
// then one per untargeted ReplicatedJob in spec.replicatedJobs order.
func compositeGroups(js *jobset.JobSet) []compositeGroup {
	scheduling := js.Spec.Scheduling
	rjobsByName := make(map[string]*jobset.ReplicatedJob, len(js.Spec.ReplicatedJobs))
	for i := range js.Spec.ReplicatedJobs {
		rjobsByName[js.Spec.ReplicatedJobs[i].Name] = &js.Spec.ReplicatedJobs[i]
	}

	var groups []compositeGroup
	targeted := make(map[string]bool, len(js.Spec.ReplicatedJobs))
	for i := range scheduling.ReplicatedJobs {
		entry := &scheduling.ReplicatedJobs[i]
		g := compositeGroup{index: i, entry: entry}
		for _, name := range entry.TargetReplicatedJobs {
			rjob, ok := rjobsByName[name]
			if !ok || targeted[name] {
				// Invalid or repeated target; reported separately by webhook validation.
				continue
			}
			g.targets = append(g.targets, name)
			g.members = append(g.members, rjob)
			targeted[name] = true
		}
		if len(g.members) > 0 {
			groups = append(groups, g)
		}
	}

	next := len(scheduling.ReplicatedJobs)
	for i := range js.Spec.ReplicatedJobs {
		rjob := &js.Spec.ReplicatedJobs[i]
		if targeted[rjob.Name] {
			continue
		}
		groups = append(groups, compositeGroup{
			index:   next,
			targets: []string{rjob.Name},
			members: []*jobset.ReplicatedJob{rjob},
		})
		next++
	}
	return groups
}

// usesTopLevelScheduling reports whether any level-1 field is set.
func usesTopLevelScheduling(scheduling *jobset.JobSetScheduling) bool {
	return scheduling.SchedulingPolicy != nil || scheduling.SchedulingConstraints != nil || scheduling.DisruptionMode != nil
}

// compositeRootIsGang reports whether the root CompositePodGroup is Gang. An
// explicit policy wins. Otherwise a JobSet that only sets replicatedJobs gets a
// Basic root, which keeps the Alpha meaning of independent groups, and every
// other shape (including an empty scheduling block, the Alpha top-level gang)
// gets a Gang root.
func compositeRootIsGang(scheduling *jobset.JobSetScheduling) bool {
	if scheduling.SchedulingPolicy != nil {
		return scheduling.SchedulingPolicy.Gang != nil
	}
	return usesTopLevelScheduling(scheduling) || len(scheduling.ReplicatedJobs) == 0
}

// compositeEntryIsGang reports whether an entry's CompositePodGroup is Gang. An
// unset entry policy defaults to Gang (KEP-969, Policy placement and defaults).
func compositeEntryIsGang(entry *jobset.ReplicatedJobScheduling) bool {
	return entry.SchedulingPolicy == nil || entry.SchedulingPolicy.Gang != nil
}

// disruptionIsAll reports whether an explicit composite disruption mode is All.
func disruptionIsAll(mode *schedulingv1alpha3.WorkloadCompositePodGroupDisruptionMode) bool {
	return mode != nil && mode.All != nil
}

// inheritAll returns whether a node is All: explicitly, or by inheriting an All
// ancestor when its own mode is unset. Upstream requires every descendant of an
// All node to be All, so the controller copies All down to descendants that
// leave disruptionMode unset; an explicit Single below an All node is left as is
// and rejected by workloadbuilder validation.
func inheritAll(mode *schedulingv1alpha3.WorkloadCompositePodGroupDisruptionMode, parentAll bool) bool {
	if mode != nil {
		return mode.All != nil
	}
	return parentAll
}

// withAllDefault sets an All disruption mode on cfg's defaults when the node
// inherits All. The user's explicit mode, if any, still takes precedence.
func withAllDefault(cfg *workloadbuilder.SchedulingConfig, all bool) *workloadbuilder.SchedulingConfig {
	if all {
		cfg.DisruptionMode = &workloadbuilder.DisruptionMode{All: &workloadbuilder.AllDisruptionMode{}}
	}
	return cfg
}

// newCompositeRootItem builds the root composite WorkloadItem from the top-level
// policy, with one level-2 child per group.
func newCompositeRootItem(js *jobset.JobSet) *workloadbuilder.WorkloadItem {
	scheduling := js.Spec.Scheduling
	rootGang := compositeRootIsGang(scheduling)
	rootAll := disruptionIsAll(scheduling.DisruptionMode)

	groups := compositeGroups(js)
	children := make([]*workloadbuilder.WorkloadItem, 0, len(groups))
	for i := range groups {
		children = append(children, newCompositeGroupItem(js, &groups[i], rootGang, rootAll))
	}

	return &workloadbuilder.WorkloadItem{
		Name:          compositeRootTemplateName(js),
		Path:          schedulingRootPath,
		DefaultConfig: compositePolicyConfig(js, rootGang),
		Input:         compositeNodeInput(scheduling.SchedulingPolicy, scheduling.SchedulingConstraints, scheduling.DisruptionMode, nil),
		Callbacks:     []workloadbuilder.SchedulingConfigFunc{gangMinCountCallback(int32(len(children)))},
		Children:      children,
	}
}

// newCompositeGroupItem builds a level-2 CompositePodGroup for one group.
func newCompositeGroupItem(js *jobset.JobSet, g *compositeGroup, rootGang, rootAll bool) *workloadbuilder.WorkloadItem {
	switch {
	case g.entry == nil:
		return newCompositeUntargetedGroupItem(js, g, rootGang, rootAll)
	case g.entry.Job != nil:
		return newCompositePerJobGroupItem(js, g, rootAll)
	default:
		return newCompositeEntryGroupItem(js, g, rootAll)
	}
}

// newCompositePerJobGroupItem builds the level-2 CompositePodGroup for an entry
// that sets job: the entry-level fields configure the CompositePodGroup and each
// Job replica gets its own leaf from the job fields. Webhook validation
// guarantees exactly one member.
func newCompositePerJobGroupItem(js *jobset.JobSet, g *compositeGroup, parentAll bool) *workloadbuilder.WorkloadItem {
	entry := g.entry
	rjob := g.members[0]
	groupAll := inheritAll(entry.DisruptionMode, parentAll)
	children := make([]*workloadbuilder.WorkloadItem, 0, rjob.Replicas)
	for jobIdx := 0; jobIdx < int(rjob.Replicas); jobIdx++ {
		children = append(children, newLeafItem(
			compositeJobLeafTemplateName(rjob.Name, jobIdx),
			jobsetutil.JobParallelism(rjob),
			rjob.Template.Spec.Template.Spec.PriorityClassName,
			groupAll,
			jobLeafInput(entry.Job, g.index),
		))
	}
	return &workloadbuilder.WorkloadItem{
		Name:          compositeGroupTemplateName(g.index, g.targets),
		Path:          schedulingRootPath,
		DefaultConfig: withAllDefault(compositePolicyConfig(js, true), parentAll),
		Input:         compositeNodeInput(entry.SchedulingPolicy, entry.SchedulingConstraints, entry.DisruptionMode, entryPath(g.index)),
		Callbacks:     []workloadbuilder.SchedulingConfigFunc{gangMinCountCallback(int32(len(children)))},
		Children:      children,
	}
}

// newCompositeEntryGroupItem builds the level-2 CompositePodGroup for an entry
// without job: the entry's fields configure the CompositePodGroup, and each
// targeted ReplicatedJob gets its own leaf PodGroup. A leaf is Gang over that
// ReplicatedJob's pods when the entry is Gang, and Basic otherwise. A defaulted
// Gang minGroupCount counts the leaves whose Jobs are not deferred by a sibling
// in the same entry (see entryQuorum).
func newCompositeEntryGroupItem(js *jobset.JobSet, g *compositeGroup, parentAll bool) *workloadbuilder.WorkloadItem {
	entry := g.entry
	gang := compositeEntryIsGang(entry)
	groupAll := inheritAll(entry.DisruptionMode, parentAll)
	children := make([]*workloadbuilder.WorkloadItem, 0, len(g.members))
	for _, rjob := range g.members {
		children = append(children, newLeafItem(
			compositeGroupLeafTemplateName(g.index, rjob.Name),
			computeMinCount(rjob),
			rjob.Template.Spec.Template.Spec.PriorityClassName,
			groupAll,
			workloadbuilder.WorkloadInput{Policy: leafPolicyInput(gang)},
		))
	}
	return &workloadbuilder.WorkloadItem{
		Name:          compositeGroupTemplateName(g.index, g.targets),
		Path:          schedulingRootPath,
		DefaultConfig: withAllDefault(compositePolicyConfig(js, true), parentAll),
		Input:         compositeNodeInput(entry.SchedulingPolicy, entry.SchedulingConstraints, entry.DisruptionMode, entryPath(g.index)),
		Callbacks:     []workloadbuilder.SchedulingConfigFunc{gangMinCountCallback(entryQuorum(js, g.members))},
		Children:      children,
	}
}

// newCompositeUntargetedGroupItem builds the level-2 CompositePodGroup of a
// ReplicatedJob that no entry targets. It inherits the root policy: under a
// Gang root it is Gang with minGroupCount 1 over a Gang leaf, and under a Basic
// root both are Basic. It has no constraints of its own (the root holds them)
// and takes All from the root when the root is All.
func newCompositeUntargetedGroupItem(js *jobset.JobSet, g *compositeGroup, rootGang, rootAll bool) *workloadbuilder.WorkloadItem {
	rjob := g.members[0]
	leaf := newLeafItem(
		compositeGroupLeafTemplateName(g.index, rjob.Name),
		computeMinCount(rjob),
		rjob.Template.Spec.Template.Spec.PriorityClassName,
		rootAll,
		workloadbuilder.WorkloadInput{Policy: leafPolicyInput(rootGang)},
	)
	return &workloadbuilder.WorkloadItem{
		Name:          compositeGroupTemplateName(g.index, g.targets),
		Path:          schedulingRootPath,
		DefaultConfig: withAllDefault(compositePolicyConfig(js, rootGang), rootAll),
		Input:         compositeNodeInput(singleChildCompositePolicy(rootGang), nil, nil, nil),
		Children:      []*workloadbuilder.WorkloadItem{leaf},
	}
}

// entryQuorum is the defaulted minGroupCount of an entry without job: the
// number of targeted ReplicatedJobs whose Jobs are not deferred by another
// targeted ReplicatedJob of the same entry. A deferred ReplicatedJob's Jobs are
// created only after that sibling is Ready, so counting it would deadlock the
// group's gang; it schedules as its own leaf once its Jobs exist. There is
// always at least one member that no sibling defers, since dependencies cannot
// form a cycle.
func entryQuorum(js *jobset.JobSet, members []*jobset.ReplicatedJob) int32 {
	inEntry := make(map[string]bool, len(members))
	for _, m := range members {
		inEntry[m.Name] = true
	}
	var quorum int32
	for _, m := range members {
		if !deferredByAny(js, m.Name, inEntry) {
			quorum++
		}
	}
	return quorum
}

// deferredByAny reports whether the Jobs of rjobName are created only after one
// of the ReplicatedJobs in by: directly or transitively through DependsOn, or,
// with an InOrder StartupPolicy, because one of them comes earlier in
// spec.replicatedJobs.
func deferredByAny(js *jobset.JobSet, rjobName string, by map[string]bool) bool {
	if js.Spec.StartupPolicy != nil && js.Spec.StartupPolicy.StartupPolicyOrder == jobset.InOrder {
		for i := range js.Spec.ReplicatedJobs {
			name := js.Spec.ReplicatedJobs[i].Name
			if name == rjobName {
				return false
			}
			if by[name] {
				return true
			}
		}
		return false
	}

	dependsOn := make(map[string][]jobset.DependsOn, len(js.Spec.ReplicatedJobs))
	for i := range js.Spec.ReplicatedJobs {
		dependsOn[js.Spec.ReplicatedJobs[i].Name] = js.Spec.ReplicatedJobs[i].DependsOn
	}
	visited := map[string]bool{rjobName: true}
	queue := []string{rjobName}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, d := range dependsOn[current] {
			if by[d.Name] {
				return true
			}
			if !visited[d.Name] {
				visited[d.Name] = true
				queue = append(queue, d.Name)
			}
		}
	}
	return false
}

// singleChildCompositePolicy is the policy of a CompositePodGroup with exactly
// one child: Gang with minGroupCount 1, or Basic.
func singleChildCompositePolicy(gang bool) *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy {
	if gang {
		return &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
			Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
		}
	}
	return &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
		Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
	}
}

// leafPolicyInput returns an explicit Basic or Gang leaf policy. A Gang leaf's
// minCount is left unset so the leaf's gangMinCountCallback derives it.
func leafPolicyInput(gang bool) workloadbuilder.PolicyInput {
	policy := &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{}
	if gang {
		policy.Gang = &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{}
	} else {
		policy.Basic = &schedulingv1alpha3.WorkloadPodGroupBasicSchedulingPolicy{}
	}
	return workloadbuilder.PolicyInput{PodGroupData: policy}
}

// newLeafItem builds a leaf WorkloadItem (compiled into a single PodGroupTemplate)
// with a gang minCount default of its represented pod count. A leaf under an
// All group defaults to All.
func newLeafItem(name string, minCount int32, priorityClassName string, parentAll bool, input workloadbuilder.WorkloadInput) *workloadbuilder.WorkloadItem {
	cfg := defaultGangConfig()
	cfg.PriorityClassName = priorityClassName
	withAllDefault(cfg, parentAll)
	return &workloadbuilder.WorkloadItem{
		Name:          name,
		Path:          schedulingRootPath,
		DefaultConfig: cfg,
		Input:         input,
		Callbacks:     []workloadbuilder.SchedulingConfigFunc{gangMinCountCallback(minCount)},
	}
}

// entryPath is the field path prefix of a replicatedJobs entry, used to report
// validation errors against the field the user set.
func entryPath(index int) []string {
	return []string{"replicatedJobs", strconv.Itoa(index)}
}

// compositeNodeInput maps a composite node's building blocks to a WorkloadInput
// that sets CompositePodGroupData (not the leaf PodGroupData). pathPrefix is
// prepended to each field's path element for error reporting.
func compositeNodeInput(
	policy *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy,
	constraints *schedulingv1alpha3.WorkloadCompositePodGroupSchedulingConstraints,
	disruption *schedulingv1alpha3.WorkloadCompositePodGroupDisruptionMode,
	pathPrefix []string,
) workloadbuilder.WorkloadInput {
	path := func(name string) []string {
		return append(append([]string(nil), pathPrefix...), name)
	}
	var input workloadbuilder.WorkloadInput
	if policy != nil {
		input.Policy = workloadbuilder.PolicyInput{
			CompositePodGroupData: policy.DeepCopy(),
			PathElements:          path("schedulingPolicy"),
		}
	}
	if constraints != nil {
		input.Constraints = workloadbuilder.ConstraintsInput{
			CompositePodGroupData: constraints.DeepCopy(),
			PathElements:          path("schedulingConstraints"),
		}
	}
	if disruption != nil {
		input.DisruptionMode = workloadbuilder.DisruptionModeInput{
			CompositePodGroupData: disruption.DeepCopy(),
			PathElements:          path("disruptionMode"),
		}
	}
	return input
}

// jobLeafInput maps a JobScheduling (per-Job leaf) to a WorkloadInput.
func jobLeafInput(job *jobset.JobScheduling, entryIndex int) workloadbuilder.WorkloadInput {
	path := func(name string) []string {
		return append(entryPath(entryIndex), "job", name)
	}
	return workloadbuilder.WorkloadInput{
		Policy:         mapPodPolicyInput(job.SchedulingPolicy, path("schedulingPolicy")),
		Constraints:    mapPodConstraintsInput(job.SchedulingConstraints, path("schedulingConstraints")),
		DisruptionMode: mapPodDisruptionInput(job.DisruptionMode, path("disruptionMode")),
		ResourceClaims: mapResourceClaimsInput(job.ResourceClaims, path("resourceClaims")),
	}
}

// compositePolicyConfig returns the default config of a composite node: Gang or
// Basic. A Gang node's minGroupCount (carried in the IR as Gang.MinCount) is
// defaulted to full quorum by a callback when the user left it unset.
func compositePolicyConfig(js *jobset.JobSet, gang bool) *workloadbuilder.SchedulingConfig {
	cfg := &workloadbuilder.SchedulingConfig{
		Policy: &workloadbuilder.SchedulingPolicy{Basic: &workloadbuilder.BasicSchedulingPolicy{}},
	}
	if gang {
		cfg = defaultGangConfig()
	}
	// Upstream requires every template of a Workload, composite ones included, to
	// share one priorityClassName. The webhook requires every ReplicatedJob to
	// use the same one, so the first ReplicatedJob's is the JobSet's.
	cfg.PriorityClassName = jobSetPriorityClassName(js)
	return cfg
}

// jobSetPriorityClassName returns the priorityClassName shared by every
// ReplicatedJob of js (enforced by webhook validation).
func jobSetPriorityClassName(js *jobset.JobSet) string {
	if len(js.Spec.ReplicatedJobs) == 0 {
		return ""
	}
	return js.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec.PriorityClassName
}

// Naming (gate on). Template names follow the index-prefix model of the
// Kubeflow Trainer integration (KEP-3015), extended to the composite levels.
// Upstream requires template names to be unique across the whole tree, and the
// scheme below is collision-free by construction:
//
//   - root CompositePodGroupTemplate:   <jobset-name>-cpg
//   - level-2 CompositePodGroupTemplate: <index>-<joined-targets>-cpg
//   - leaf PodGroupTemplate:            <index>-<replicatedjob-name>
//   - per-Job leaf PodGroupTemplate:    <replicatedjob-name>-<job-index>
//
// Untargeted ReplicatedJobs take the indexes after the entries, in
// spec.replicatedJobs order.
//
// ReplicatedJob names cannot start with a digit, so index-prefixed names never
// collide with the root or per-Job names, and two groups never collide with
// each other even when ReplicatedJob names contain "-" ([a, b] is 0-a-b and
// [a-b] is 1-a-b). Leaves of different groups differ in their index, leaves of
// one group differ in their ReplicatedJob name, and a leaf never ends in -cpg
// unless its ReplicatedJob name does, in which case the group name gets a
// second -cpg. Per-Job names end in a digit, so those cannot collide either.

// compositeNameSuffix marks a CompositePodGroupTemplate name.
const compositeNameSuffix = "-cpg"

// compositeObjectSourceKind is the hash input kind of runtime CompositePodGroup
// and leaf PodGroup object names in the composite tree.
const compositeObjectSourceKind = "SchedulingTemplate"

// boundedTemplateName returns name if it fits a DNS label; otherwise it truncates
// it and appends a hash of the full name so the result stays deterministic and
// unique.
func boundedTemplateName(name string) string {
	if len(name) <= maxPodGroupNameLength {
		return name
	}
	hash := sha1Hash(name)[:podGroupNameHashLength]
	return fmt.Sprintf("%s-%s", name[:maxPodGroupNameLength-1-podGroupNameHashLength], hash)
}

// compositeNodeName appends the -cpg suffix to base, truncating and hashing base
// when the result would exceed the DNS label limit, so the suffix is always kept.
func compositeNodeName(base string) string {
	name := base + compositeNameSuffix
	if len(name) <= maxPodGroupNameLength {
		return name
	}
	hash := sha1Hash(base)[:podGroupNameHashLength]
	prefixLen := maxPodGroupNameLength - len(compositeNameSuffix) - 1 - podGroupNameHashLength
	return fmt.Sprintf("%s-%s%s", base[:prefixLen], hash, compositeNameSuffix)
}

// compositeRootTemplateName names the root CompositePodGroupTemplate.
func compositeRootTemplateName(js *jobset.JobSet) string {
	return compositeNodeName(js.Name)
}

// compositeGroupBaseName is the <index>-<joined-targets> stem of a level-2 group.
func compositeGroupBaseName(index int, targets []string) string {
	return fmt.Sprintf("%d-%s", index, SchedulingGroupName(targets))
}

// compositeGroupTemplateName names a level-2 CompositePodGroupTemplate.
func compositeGroupTemplateName(index int, targets []string) string {
	return compositeNodeName(compositeGroupBaseName(index, targets))
}

// compositeGroupLeafTemplateName names the leaf PodGroupTemplate of one
// ReplicatedJob in the level-2 group at index.
func compositeGroupLeafTemplateName(index int, rjobName string) string {
	return boundedTemplateName(fmt.Sprintf("%d-%s", index, rjobName))
}

// compositeJobLeafTemplateName names the per-Job leaf PodGroupTemplate of the
// jobIdx'th replica of a ReplicatedJob.
func compositeJobLeafTemplateName(rjobName string, jobIdx int) string {
	return boundedTemplateName(fmt.Sprintf("%s-%d", rjobName, jobIdx))
}

// compositeObjectName names the runtime CompositePodGroup or leaf PodGroup
// materialized from a template: <workload-name>-<template-name>-<hash>, with the
// redundant template segment dropped for the root, following KEP-5547 and
// KEP-3015. The prefix is truncated when needed; the hash over the JobSet and
// template identity keeps the name unique.
func compositeObjectName(js *jobset.JobSet, templateName string) string {
	prefix := workloadName(js)
	if templateName != compositeRootTemplateName(js) {
		prefix = fmt.Sprintf("%s-%s", prefix, templateName)
	}
	return hashedName(prefix, schedulingIdentityHash(compositeObjectSourceKind, js.Namespace, js.Name+"/"+templateName))
}

// compositeLeafTemplateName returns the leaf PodGroupTemplate that owns the pods
// of the jobIdx'th Job of rjobName in the composite tree.
func compositeLeafTemplateName(js *jobset.JobSet, rjobName string, jobIdx int) string {
	groups := compositeGroups(js)
	for i := range groups {
		g := &groups[i]
		for _, name := range g.targets {
			if name != rjobName {
				continue
			}
			if g.entry != nil && g.entry.Job != nil {
				return compositeJobLeafTemplateName(rjobName, jobIdx)
			}
			return compositeGroupLeafTemplateName(g.index, rjobName)
		}
	}
	// Unreachable for a ReplicatedJob of this JobSet: every ReplicatedJob is
	// either targeted by an entry or forms a group of its own.
	return compositeGroupLeafTemplateName(len(js.Spec.Scheduling.ReplicatedJobs), rjobName)
}

// CompositeGroupCount returns the number of level-2 groups under the root of the
// JobSet's CompositePodGroup tree: one per replicatedJobs entry that resolves a
// ReplicatedJob, plus one per untargeted ReplicatedJob.
func CompositeGroupCount(js *jobset.JobSet) int {
	return len(compositeGroups(js))
}
