# KEP-969: Workload-Aware Scheduling Integration

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Future Goals](#future-goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [User Stories](#user-stories)
  - [Representative APIs](#representative-apis)
- [Risks and Mitigations](#risks-and-mitigations)
  - [Upstream API dependency](#upstream-api-dependency)
- [Design Details](#design-details)
  - [MVP goals](#mvp-goals)
  - [MultiLevel support](#multilevel-support)
  - [Gang of Gangs Support](#gang-of-gangs-support)
  - [API](#api)
  - [Defaulting](#defaulting)
  - [Validation](#validation)
  - [Controller Integration](#controller-integration)
    - [Naming Convention](#naming-convention)
    - [Conflict detection](#conflict-detection)
    - [Sequenced Startup](#sequenced-startup)
    - [Exclusive Placement](#exclusive-placement)
    - [Scaling](#scaling)
  - [Delegated Scheduling (Parent-Owned Workload)](#delegated-scheduling-parent-owned-workload)
  - [Workload Lifecycle](#workload-lifecycle)
  - [Test Plan](#test-plan)
  - [Downstream Integrations](#downstream-integrations)
  - [Graduation Criteria](#graduation-criteria)
    - [Alpha (v0.13.0, Kubernetes 1.37)](#alpha-v0130-kubernetes-137)
    - [Alpha 2 (v0.14.0, Kubernetes 1.38+)](#alpha-2-v0140-kubernetes-138)
    - [Beta](#beta)
    - [GA](#ga)
- [Implementation History](#implementation-history)
- [Drawbacks](#drawbacks)
- [Open Questions](#open-questions)
- [Alternatives](#alternatives)
  - [Template Delegation Model](#template-delegation-model)
<!-- /toc -->

## Summary

This KEP integrates the [KEP-6089 Workload-Aware Scheduling (WAS) Controller APIs][kep-6089]
with JobSet.
An optional `spec.scheduling` field lets users configure gang scheduling, topology
constraints, disruption modes, and ReplicatedJob-level resource claims.

[kep-6089]: https://github.com/kubernetes/enhancements/tree/master/keps/sig-scheduling/6089-was-controller-apis

## Motivation

Distributed training and HPC workloads often need all pods admitted together, placed within a
specific topology domain, or disrupted as a group. JobSet currently has no native API for these
requirements.
WAS supplies standard scheduling APIs and a `workloadbuilder` library that JobSet
can compile into `Workload` and `PodGroup` resources.

### Goals

- Add optional, centralized scheduling configuration to `JobSetSpec`.
- Support Basic and Gang policies, topology constraints, disruption modes, and shared
  ReplicatedJob-level resource claims.
- Make the scheduling configuration available to external schedulers and queueing systems, so
  they can select the appropriate workload representation and admission behavior.
- Adopt the workload builder library for Workload/PodGroup creation and validation.
- Support a composite PodGroup hierarchy (gang of gangs) so a top-level JobSet policy and
  per-ReplicatedJob policies can be used together instead of one or the other. With the
  `JobSetGangOfGangs` feature gate on, every JobSet that sets `spec.scheduling` compiles to the
  same three-level tree (root `CompositePodGroup` → per-group `CompositePodGroup` → leaf
  `PodGroup`), regardless of which levels the user configures (see
  [Gang of Gangs Support](#gang-of-gangs-support)).
- Let a parent controller that owns the `Workload` (for example Kubeflow Trainer) delegate the
  runtime `PodGroup`s and `CompositePodGroup`s to JobSet, using the same annotation contract as
  the Job and LeaderWorkerSet integrations (see
  [Delegated Scheduling](#delegated-scheduling-parent-owned-workload)).

Composite PodGroup is alpha in 1.37 and beta in 1.38, and its upstream feature gate is off by
default in both, so it sits behind its own feature gate rather than the Workload/PodGroup path.
Workload and PodGroup are beta as of 1.37, so a cluster that only enables the Workload/PodGroup
APIs can still use JobSet scheduling without enabling `CompositePodGroup`.

### Future Goals

- Partial eviction and rescheduling of a single ReplicatedJob or replica within a composite
  hierarchy.
- First-class support for dependency-ordered scheduling (`DependsOn`) within the composite
  hierarchy. Alpha works around ordering by excluding a `DependsOn`-deferred member from the
  shared gang `minCount` (the deferred Pods join opportunistically with no reserved capacity)
  and by rejecting a full-quorum Gang root with sequenced startup. A first-class mechanism would
  let a gang or CompositePodGroup account for members its controller creates later, instead of
  that workaround. The open questions are tracked upstream in
  [kubernetes/kubernetes#142855](https://github.com/kubernetes/kubernetes/issues/142855).

### Non-Goals

- Implementing Kueue admission or queue management. Kueue integration is out of scope for this
  KEP and is owned by a follow-up Kueue-side design.
- Always creating WAS objects regardless of `spec.scheduling`. By current agreement a nil
  `spec.scheduling` creates no WAS resources; JobSet does not compile an empty configuration
  into a Basic-policy tree.

## Proposal

Add `spec.scheduling` to `JobSetSpec`. Configuration is centralized at the JobSet level and can
specify defaults for all ReplicatedJobs plus targeted overrides using
`targetReplicatedJobs`. When enabled, the JobSet controller builds one `Workload`, materializes
one `PodGroup` per scheduling template, and maps child Jobs and Pods to those PodGroups.

Design principles:

1. **The schema represents the full hierarchy from day one.** Level 1 (`spec.scheduling`) maps
   to the root `CompositePodGroup`, level 2 (`replicatedJobs[]`) to child `CompositePodGroup`s,
   and level 3 (`replicatedJobs[].job`) to leaf `PodGroup`s. The mutual exclusion between levels
   in Alpha is a temporary validation rule while `CompositePodGroup` is alpha upstream, not an
   API limitation; it is lifted by the `JobSetGangOfGangs` gate without any schema change.
2. **One JobSet, one Workload.** A JobSet that owns its scheduling compiles exactly one
   `Workload`. A JobSet driven by a parent controller compiles none and only materializes the
   runtime objects (see [Delegated Scheduling](#delegated-scheduling-parent-owned-workload)).
3. **Same contract as other WAS integrations.** Naming, delegation annotations, and lifecycle
   follow the Job integration (KEP-5547), the LeaderWorkerSet integration, and the Kubeflow
   Trainer integration (KEP-3015), so a parent controller can drive all of them the same way.

### User Stories

| User need | Behavior |
|---|---|
| Gang-schedule a complete training JobSet | A top-level Gang policy creates one PodGroup whose `minCount` is the total pod count. |
| Schedule groups independently | A `replicatedJobs` entry creates one PodGroup per targeted ReplicatedJob; Basic, Gang, topology, and disruption settings can be overridden. |
| Use an independent driver and constrained workers | The driver can use Basic scheduling while workers use a topology-constrained Gang PodGroup. With `JobSetGangOfGangs` off the groups are independent; with it on they sit under one root `CompositePodGroup`. |
| Nest topology constraints (gang of gangs) | With `JobSetGangOfGangs` on, a zone constraint on the whole JobSet and a tighter rack constraint per ReplicatedJob group compose into one tree. |
| Give leader and workers different disruption behavior (gang of gangs) | With `JobSetGangOfGangs` on, each group carries its own `disruptionMode` under a shared root. |
| Keep existing JobSets unchanged | A JobSet without `spec.scheduling` creates no WAS resources. |
| Avoid reserving resources for suspended workloads | Suspended JobSets have their Workload and PodGroups deleted; they are recreated on resume. |
| Combine sequencing with Gang scheduling | `DependsOn` and `InOrder` startup use per-ReplicatedJob gangs (or a shared gang that excludes the deferred member from `minCount`) to avoid deadlock. With `JobSetGangOfGangs` on, a Basic root or a Gang root with an explicit `minGroupCount` is also allowed. |
| Let a parent controller own the Workload | A parent such as Kubeflow Trainer compiles the `Workload` and JobSet materializes only the runtime CompositePodGroups and PodGroups under it (see [Delegated Scheduling](#delegated-scheduling-parent-owned-workload)). |
| Scale an elastic workload | Changes to the represented pod count update the generated Gang `minCount`; other template changes require deleting and recreating the jobset with updated values |
| Share a DRA claim across a Job's pods | A `resourceClaims` entry in a `JobScheduling` policy is copied to each Job's PodGroup, and each pod references that shared claim explicitly. Pod-level claims such as a per-pod GPU claim remain independent. |
| Run a TPU multi-slice workload | A JobSet can use a PodGroup per replica and topology constraints to request coordinated placement for TPU slices. The TPU-specific pod resources and topology values remain in the JobSet pod templates. |
| Recover one failed component | Partial eviction and rescheduling of an individual ReplicatedJob remain future work; alpha restarts follow JobSet's existing group-level semantics. |

### Representative APIs

Each user story above maps to a concrete `spec.scheduling` configuration and a specific set of
generated `Workload`/`PodGroup` resources. In the names below, each `<hash>` is derived from the
corresponding source object's identity as described in [Naming Convention](#naming-convention).

**Gang-schedule a complete training JobSet**

```yaml
scheduling:
  schedulingPolicy:
    gang: {}
```

Creates: one `Workload` and one `PodGroup`, each named `<jobset-name>-<hash>`, with `minCount`
defaulted to `parallelism × replicas` summed across all ReplicatedJobs.

**Schedule groups independently**

```yaml
scheduling:
  replicatedJobs:
    - targetReplicatedJobs: [launcher]
      schedulingPolicy:
        gang: {}
    - targetReplicatedJobs: [worker]
      schedulingPolicy:
        gang: {}
```

Creates: one `Workload` named `<jobset-name>-<hash>` containing one `PodGroup` per targeted
ReplicatedJob. The PodGroups are named `<jobset-name>-launcher-<hash>` and
`<jobset-name>-worker-<hash>`.

**Schedule groups together**

```yaml
scheduling:
  replicatedJobs:
    - targetReplicatedJobs: [launcher, worker]
      schedulingPolicy:
        gang: {}
```

Creates: one `Workload` named `<jobset-name>-<hash>` containing one `PodGroup` for launcher and
worker, named `<jobset-name>-launcher-worker-<hash>`. MinCount for the gang of launcher and
worker is the sum of the number of replicas for each.

**Independent driver and constrained workers**

```yaml
scheduling:
  replicatedJobs:
    - targetReplicatedJobs: [driver]
      schedulingPolicy:
        basic: {}
    - targetReplicatedJobs: [worker]
      schedulingPolicy:
        gang: {}
      schedulingConstraints:
        topology: ...
```

Creates: one `Workload` named `<jobset-name>-<hash>` with two independent `PodGroups` — a Basic
`PodGroup` named `<jobset-name>-driver-<hash>` and a topology-constrained Gang `PodGroup` named
`<jobset-name>-worker-<hash>`. No composite `PodGroup` links them in alpha.

**Keep existing JobSets unchanged**

```yaml
# spec.scheduling omitted
```

Creates: no `Workload` and no `PodGroup`; child Jobs and Pods are unaffected.

**Avoid reserving resources for suspended workloads**

```yaml
spec:
  suspend: true
  scheduling:
    ...
```

Creates: the existing `Workload` and `PodGroup`(s) are deleted on suspend and recreated with the
same names/mapping on resume.

**Combine sequencing with Gang scheduling**

```yaml
scheduling:
  replicatedJobs:
    - targetReplicatedJobs: [leader]
      schedulingPolicy:
        gang: {}
    - targetReplicatedJobs: [worker]
      schedulingPolicy:
        gang: {}
replicatedJobs:
  - name: leader
    dependsOn: []
  - name: worker
    dependsOn:
      - name: leader
        status: Ready
```

Creates: one `Workload` named `<jobset-name>-<hash>` containing one Gang `PodGroup` per
ReplicatedJob (`<jobset-name>-leader-<hash>`, `<jobset-name>-worker-<hash>`) instead of a single
JobSet-wide `PodGroup`, avoiding deadlock from sequential Job creation. With `JobSetGangOfGangs`
off, top-level scheduling, including an empty `scheduling: {}`, is rejected with `DependsOn` or
`InOrder` startup; the ReplicatedJobs are configured under `spec.scheduling.replicatedJobs`
instead (with the gate on, see [Gang of Gangs Support](#gang-of-gangs-support)). This example gives
each ReplicatedJob its own gang; dependent ReplicatedJobs can also share one gang in a single
entry, in which case the deferred member is excluded from `minCount` (see
[Sequenced Startup](#sequenced-startup)).

**Scale an elastic workload**

```yaml
scheduling:
  schedulingPolicy:
    gang: {}
```

Creates: the existing `Workload`/`PodGroup`(s) are preserved; only the generated Gang `minCount`
is patched in place as the represented pod count changes.

**Share a DRA claim across a Job's pods**

```yaml
scheduling:
  replicatedJobs:
    - targetReplicatedJobs: [worker]
      job:
        schedulingPolicy:
          gang: {}
        resourceClaims:
          - name: imex-channel
            resourceClaimTemplateName: imex-channel-template
```

Creates: one `Workload` containing one `PodGroup` per `worker` Job replica. Each PodGroup carries
the `resourceClaims` entry, and each pod in that Job references the shared claim explicitly,
while per-pod claims (for example a GPU claim) remain independent.

**Run a TPU multi-slice workload**

worker has three replicas.

```yaml
scheduling:
  replicatedJobs:
  - targetReplicatedJobs: [worker]
    job:
      schedulingPolicy:
        gang: {}
      schedulingConstraints:
        topology: ...
      disruptionMode:
        all: {}
      resourceClaims:
        - name: tpu-slice
          resourceClaimTemplateName: tpu-slice-template
```

Creates: one `Workload` and three PodGroups with the requested topology constraint,
coordinating placement across TPU slices; TPU-specific pod resources stay in the JobSet pod
templates.

ResourceClaims are created for each Job replica and the same topology request must be matched for each Job.

**Nest topology constraints (gang of gangs, `JobSetGangOfGangs` on)**

```yaml
scheduling:
  schedulingPolicy:
    gang: {}                     # all groups or none
  schedulingConstraints:
    topology:
      - key: topology.kubernetes.io/zone
  replicatedJobs:
    - targetReplicatedJobs: [leader]
      schedulingPolicy:
        gang: {}
      schedulingConstraints:
        topology:
          - key: example.com/rack
    - targetReplicatedJobs: [worker]
      schedulingPolicy:
        gang: {}
      schedulingConstraints:
        topology:
          - key: example.com/rack
```

Creates: one `Workload` with a root `CompositePodGroup` constrained to one zone and gang over both
groups (`minGroupCount: 2`), and one child `CompositePodGroup` per entry, each constrained to one
rack, with a shared Gang leaf `PodGroup` for its pods. The leader and the workers each land in a
single rack, and both racks are in the same zone.

**Give leader and workers different disruption behavior (gang of gangs, `JobSetGangOfGangs` on)**

```yaml
scheduling:
  schedulingPolicy:
    basic: {}
  replicatedJobs:
    - targetReplicatedJobs: [leader]
      schedulingPolicy:
        gang: {}
      disruptionMode:
        single: {}               # the leader pod can be disrupted alone
    - targetReplicatedJobs: [worker]
      schedulingPolicy:
        gang: {}
      disruptionMode:
        all: {}                  # disrupting one worker disrupts all workers
```

Creates: a Basic root `CompositePodGroup` and one child `CompositePodGroup` per entry, each with
its own `disruptionMode`. The worker leaf takes `all` from its group, since upstream requires every
descendant of an `all` group to be `all`. Every group shares one `priorityClassName` and
`preemptionPolicy`: upstream requires them to match across the whole `Workload` (see
[Open Questions](#open-questions)).

## Risks and Mitigations

### Upstream API dependency

Upstream apis for WAS are fast changing. To keep disruption minimal to end-users,
we will keep the feature alpha until scheduling APIs are stable.

The API embeds the upstream building-block types (`WorkloadCompositePodGroup*`,
`WorkloadPodGroup*`, `WorkloadTopologyConstraint`). In Kubernetes 1.38 these types are defined in
`scheduling.k8s.io/v1`, and the `scheduling.k8s.io/v1alpha3` names are deprecated aliases of them,
so JobSet imports the `scheduling/v1` types. Because they are aliases, neither the Go types nor
the CRD schema change, and no JobSet needs migrating. The Workload, PodGroup, and
CompositePodGroup objects themselves are still served from `scheduling.k8s.io/v1beta1`. Fields
behind an alpha feature gate may still change until the WAS APIs reach v1, and users of
`JobSetGangOfGangs` must be ready to migrate their JobSets manually, in line with the WG
Workload-Aware Scheduling consensus that the stability of `spec.scheduling` does not block JobSet
API graduation.

## Design Details

### MVP goals

To release this API to users, we have to make some compromises.

a. The first round of this will only support Workload / PodGroup APIs.
This allows one to use v1beta1 apis only for 1.37 so users can use this API sooner.

b. The use of compositePodGroups will handle under a separate feature gate as this depends on an alpha API in 1.37.

### MultiLevel support

JobSet has three layers: JobSet, ReplicatedJobs, Jobs.

Its useful to explain what each level of scheduling can buy you.

For the top layer, the main goal is to schedule a JobSet as a gang.
All the replicated jobs and their replicas are scheduled as one single podgroup.

For the ReplicatedJobs level, the goal is to control the podgroups for each ReplicatedJob.
One podgroup will be created for the entire replicated job and their replicas.
This is useful when you want to control disruption or gang scheduling at the replicated job level.

For MVP, the top layer and replicatedJobs level are mutually exclusive.

For the last level, the goal would be that each replica of a ReplicatedJob should be a separate gang.
This enables the use of preemption at the replica level and provides a way for individual jobs within a JobSet
to use resourceClaims.

### Gang of Gangs Support

> This lands in Alpha 2 (1.38) behind the `JobSetGangOfGangs` gate. `JobSetGangOfGangs` is not a
> separate scheduling feature: it changes how `JobSetWorkloadAwareSchedulingAPI` compiles the same
> `spec.scheduling` fields, so it has no effect on its own, and enabling it without
> `JobSetWorkloadAwareSchedulingAPI` is rejected at startup. That leaves two valid setups:
>
> | Gates enabled | Result |
> |---|---|
> | `JobSetWorkloadAwareSchedulingAPI` | Alpha: flat `PodGroup`s, and the top-level and per-ReplicatedJob models are mutually exclusive |
> | `JobSetWorkloadAwareSchedulingAPI` and `JobSetGangOfGangs` | Alpha 2: the CompositePodGroup tree below, the two models can be combined, and the root policy defaults as described below |
>
> At beta the two gates fold into one and the tree becomes the only path (see
> [Graduation Criteria](#graduation-criteria)).

At a high level, the API looks like:

```yaml
scheduling:
  schedulingPolicy: .. (if gang, all pods scheduled together)
  schedulingConstraints: ... (topology for all jobs within JobSet)
  disruptionMode: ... (disruption for all pods within jobset)
  replicatedJobs:
    targetReplicatedJobs: ..(the below policies apply to these group of replicated jobs)
    schedulingPolicy: .. (gang within all replicas of the ReplicatedJob)
    schedulingConstraints: .. (tas requirements for all replicas of ReplicatedJob)
    disruptionMode: .. (disruption within replicas of replicated job)
    job:
      gang requirements at the job level
```

With the `JobSetGangOfGangs` feature gate enabled and the cluster serving the upstream
`CompositePodGroup` (CPG) API, the levels above become one hierarchy instead of mutually exclusive
alternatives. Clusters that do not serve the API are covered under **When the CompositePodGroup
API is not served** below.

**Uniform tree.** Whenever `spec.scheduling` is set and the gate is on, the controller compiles
the JobSet into one `Workload` with the same three-level tree, regardless of which levels the
user configures:

- **Level 1, root `CompositePodGroup`**, from the top-level `schedulingPolicy`,
  `schedulingConstraints`, and `disruptionMode`.
- **Level 2, one child `CompositePodGroup` per group.** Each `replicatedJobs` entry is a group,
  and each ReplicatedJob that no entry targets is a group of its own under the top-level policy.
- **Level 3, leaf `PodGroup`s** under each child: one per targeted ReplicatedJob, or one per Job
  replica when the entry sets `job`. Every leaf holds pods from a single pod template.

Every child `CompositePodGroup` and leaf `PodGroup` points at its parent through the
`spec.parentCompositePodGroupName` field. A JobSet that sets only top-level fields therefore
compiles to a root with one group and one leaf per ReplicatedJob; a JobSet that sets only
`replicatedJobs` compiles to a Basic root over one child per entry. Grouping ReplicatedJobs
happens at the `CompositePodGroup` level, never inside a `PodGroup`: one resource shape per leaf
is what scheduler optimizations such as opportunistic batching expect, and it gives
`minGroupCount` a real meaning on an entry that targets several ReplicatedJobs. A higher-level
controller (for example Kubeflow Trainer) gets one tree shape to reason about and a one-to-one
mapping from ReplicatedJob group to level-2 node. With the gate off, Alpha behavior is unchanged: flat
`PodGroup`s and no `CompositePodGroup`.

Because untargeted ReplicatedJobs get their own groups, the Alpha rule that every
ReplicatedJob must be targeted only applies with the gate off. A top-level policy and
`replicatedJobs` can be set together only with the gate on; in Alpha that combination is rejected
(see [Validation](#validation)) because nothing links the two levels, and with the gate on the
root `CompositePodGroup` is that link.

**Policy placement and defaults.**

| Node | Policy source | Default when unset |
|---|---|---|
| Root `CompositePodGroup` | top-level `schedulingPolicy` | Basic when `replicatedJobs` is set and no top-level field is; Gang otherwise, including an empty `scheduling: {}` |
| Child `CompositePodGroup`, entry without `job` | entry `schedulingPolicy`, `schedulingConstraints`, `disruptionMode` | Gang `minGroupCount` = targeted ReplicatedJobs, excluding those deferred by another targeted ReplicatedJob of the same entry |
| Leaf `PodGroup`, one per targeted ReplicatedJob | Gang when the entry is Gang, Basic otherwise | Gang `minCount` = pods of that ReplicatedJob |
| Child `CompositePodGroup`, entry with `job` | entry `schedulingPolicy`, `schedulingConstraints`, `disruptionMode` | Gang `minGroupCount` = Job replicas |
| Per-Job leaf `PodGroup` | `job` fields | Gang `minCount` = Job `parallelism` |
| Group of an untargeted ReplicatedJob, and its leaf | inherit the root policy (Gang root gives a Gang group and leaf, Basic root Basic ones) | as root: Gang `minGroupCount` 1 and leaf `minCount` = pods of that ReplicatedJob |

The root default keeps what each Alpha shape already means. An empty `scheduling: {}` is a gang
of the whole JobSet in Alpha and gets a Gang root here, so it stays the shorthand for gang
scheduling the JobSet. A JobSet that sets only `replicatedJobs` gets independent `PodGroup`s in
Alpha, with nothing linking them, and a Basic root keeps them independent. Gang scheduling is not
turned off: each entry still defaults to Gang. Only the new link between entries starts as Basic,
and setting `schedulingPolicy: {gang: {}}` on the root gang-schedules the entries together.

A targeted ReplicatedJob is deferred when its Jobs are created only after another ReplicatedJob of
the same entry is Ready: it depends on that ReplicatedJob through `DependsOn`, directly or through
a chain (`a` → `b` → `c` defers both `b` and `c`), or it comes after it in an `InOrder`
StartupPolicy, which follows the order of `spec.replicatedJobs`.

An explicit `minGroupCount` is used as given, up to the number of children of its node (see
[Validation](#validation)). A defaulted Gang `minGroupCount` is full quorum: the number of children
of that node, minus, for an entry, the targeted ReplicatedJobs that are deferred. `minGroupCount`
on the top level and on an entry always counts child groups, so it is accepted only with the gate
on. With the gate off it is rejected, as in Alpha, since the flat `PodGroup`s have no child groups
to count.

**Rules the builder enforces.** `workloadbuilder.Validate`, which the webhook runs at admission,
and the upstream Workload API require every descendant of a Gang node to be Gang, every
descendant of an `all` node to be `all`, and a Basic node not to use `all`. The controller copies
`disruptionMode: all` down to descendants that leave `disruptionMode` unset, so an `all` entry
does not have to repeat it on `job`; an explicit `single` below an `all` node is still rejected.
Scheduling policy is not copied down: a Basic entry under a Gang root is rejected. Top-level
`schedulingConstraints` or `disruptionMode` without a `schedulingPolicy` default the root to Gang,
so a JobSet that sets them and wants Basic entries must set `schedulingPolicy: {basic: {}}` on the
root. Entry-level fields and `job` can be set on the same entry only
with the gate on, since only a `CompositePodGroup` can hold the entry-level policy above the
per-Job leaves; with the gate off they remain mutually exclusive.

**Implementation notes.** This stays out of the initial Alpha because CompositePodGroup is
alpha in 1.37. This KEP proposes the Alpha 2 design; the `JobSetGangOfGangs` gate and the
controller that compiles the tree are delivered by a separate implementation change tracked
under #1365. The controller compiles the tree with the upstream `workloadbuilder`. The builder's
`NewPodGroup` only indexes top-level `PodGroupTemplates`, so leaf `PodGroup`s nested under a
`CompositePodGroupTemplate` are built directly from their templates until the builder supports
them; the gap will be raised upstream.

**When the CompositePodGroup API is not served.** In Kubernetes 1.38 the cluster serves the
CompositePodGroup API only when the `CompositePodGroup` feature gate is enabled, together with the
`GenericWorkload` and `TopologyAwareWorkloadScheduling` gates it depends on (all off by default),
and the `scheduling.k8s.io/v1beta1` API group is enabled with `--runtime-config` (beta API groups
are off by default). Enable `JobSetGangOfGangs` only on such clusters.

If it is enabled on a cluster that does not serve the API, the JobSet controller does not fail.
It checks for the API once at startup, logs that it is missing, and skips the CompositePodGroup
watch, since a watch on a missing API fails the cache sync and would take down the manager and
its webhooks. Every JobSet that sets `spec.scheduling` then gets a reconcile error and a warning
event naming the missing API, and no Workload or child Jobs are created for it. JobSets without
`spec.scheduling` are unaffected. Failing the controller instead would stop every JobSet in the
cluster for a configuration problem that affects only the JobSets that ask for WAS. Admission
does not reject these JobSets either, so they start once the API is enabled and the JobSet
controller is restarted to pick it up.

**Interaction with sequenced startup (`DependsOn`/`InOrder`).** The composite tree keeps per-entry
gangs as separate children, so sequencing is expressed by `DependsOn` ordering child creation. This
converges only under a `Basic` root: a `Basic` root imposes no cross-child quorum, so a child whose
Jobs are deferred is fine. A `Gang` root whose `minGroupCount` spans a `DependsOn`-deferred child
can never reach quorum and deadlocks — the same failure a single top-level gang hits with sequenced
startup, one level up. With sequenced startup, the proposed Alpha 2 webhook behavior therefore allows only two root
shapes: an explicit `Basic` root, or a `Gang` root with an explicit `minGroupCount`. Every other shape is a
full-quorum Gang root and is rejected, including a root that sets only `schedulingConstraints` or
`disruptionMode` and no `schedulingPolicy`, since such a root defaults to Gang (see the defaults
table above). A JobSet that sets only `replicatedJobs` gets a Basic root and is unaffected. An explicit `minGroupCount` is accepted as the user opting
into partial quorum; the webhook does not check that the value is actually reachable before the
deferred children, so setting it equal to the full child count is still full quorum and can
deadlock. Keeping that responsibility with the user avoids the controller reasoning about
DependsOn order at admission; tightening it to reject unreachable explicit quorums is possible
future hardening. Inside an entry the same rule applies one level down: the defaulted entry
`minGroupCount` leaves out targeted ReplicatedJobs that a sibling in the entry defers, and each of
those schedules as its own leaf once its Jobs are created.

**Representative use case (MPI / KEP-4064, the shape the Kubeflow Trainer integration
uses).** Each MPI node group is its own ReplicatedJob; listing the launcher and all groups in one
`replicatedJobs` entry puts them in one gang of gangs with a leaf `PodGroup` per ReplicatedJob,
while distinct entries gang-schedule independently:

```yaml
scheduling:
  schedulingPolicy: { basic: {} }   # root: groups scheduled independently
  replicatedJobs:
    - targetReplicatedJobs: [launcher, cpu, l40s, w7900]  # one group, one leaf per ReplicatedJob
      schedulingPolicy: { gang: {} }
```

The Workload API caps each node of the tree at 8 child `PodGroupTemplates` and 8 child
`CompositePodGroupTemplates`, so the limits apply per node rather than per Workload:

- **Root:** `replicatedJobs` entries plus untargeted ReplicatedJobs must not exceed 8 children.
  The `replicatedJobs` list itself is capped at 8 by the schema, and the webhook rejects a JobSet
  whose entries and untargeted ReplicatedJobs add up to more.
- **Entry without `job`:** one leaf per targeted ReplicatedJob, so an entry can target at most 8
  ReplicatedJobs with the gate on (the schema allows 50 for the gate-off flat mode). The upstream
  limit is not a design constraint and can be raised if workloads need more.
- **Entry with `job`:** one leaf per Job replica, so the targeted ReplicatedJob may have at most
  8 replicas; the webhook rejects more. `job` still requires exactly one target.

For a jobset, with three replicated jobs with 2 replicas each, gang of gangs could be represented
(entry-level fields together with `job` are accepted only with `JobSetGangOfGangs` on):

JobSet (CPG, basic, zone-level topology)
  ReplicatedJobA (CPGA, preempt all) ReplicatedJobB(CPGB, preempt all) ReplicatedJobC (CPGC, preempt all)
    Job1 (PG1, gang, rack, DRA)         Job3 (PG3, gang, rack)                  Job5 (PG5, gang, rack)
    Job2 (PG2, gang, rack, DRA)         Job4 (PG4, gang, rack)                  Job6 (PG6, gang, rack)

```yaml
scheduling:
  schedulingPolicy:
    basic: {}
  schedulingConstraints: zone
  disruptionMode: single
  replicatedJobs:
    - targetReplicatedJobs: [ReplicatedJobA]
      schedulingPolicy:
        gang: {}
      disruptionMode:
        all: {}
      job:
        schedulingPolicy:
          gang: {}
        schedulingConstraints: rack
        resourceClaims: ... #shared claim for all pods within podgroup
    - targetReplicatedJobs: [ReplicatedJobB]
      schedulingPolicy:
        gang: {}
      disruptionMode:
        all: {}
      job:
        schedulingPolicy:
          gang: {}
        schedulingConstraints: rack
    - targetReplicatedJobs: [ReplicatedJobC]
      schedulingPolicy:
        gang: {}
      disruptionMode:
        all: {}
      job:
        schedulingPolicy:
          gang: {}
        schedulingConstraints: rack
        resourceClaims: ... #shared claim for all pods within podgroup
```

### API

The api is defined below, matching the alpha implementation.

```go
type JobSetSpec struct {
    ...
    // scheduling defines the Workload-Aware Scheduling configuration for this JobSet.
    // When nil, no scheduling objects are created and behavior is unchanged.
    // Requires the JobSetWorkloadAwareSchedulingAPI feature gate.
    // +optional
    Scheduling *JobSetScheduling `json:"scheduling,omitempty"`
}

// JobSetScheduling defines the Workload-Aware Scheduling configuration for a JobSet.
// With the JobSetGangOfGangs feature gate disabled (alpha default), a JobSet must
// configure scheduling using exactly one of two mutually exclusive models (with
// the gate enabled, a composite Gang-of-Gangs PodGroup hierarchy links the two):
//   - the top-level (level 1 / composite) model: set schedulingPolicy,
//     schedulingConstraints, and/or disruptionMode to configure a single PodGroup
//     covering the whole JobSet, and leave replicatedJobs unset. This model is
//     rejected with sequenced startup (DependsOn or InOrder); use the
//     per-ReplicatedJob model in that case.
//   - the per-ReplicatedJob (level 2 / composite) model: set replicatedJobs and
//     leave schedulingPolicy, schedulingConstraints, and disruptionMode unset at
//     the top level. Every ReplicatedJob must then be targeted by exactly one
//     replicatedJobs entry, since there is no top-level policy for an
//     untargeted ReplicatedJob to fall back to.
//
// With JobSetGangOfGangs enabled, these two models may be combined: a top-level
// policy and replicatedJobs entries are composed into a Gang-of-Gangs hierarchy,
// and each ReplicatedJob not targeted by a replicatedJobs entry gets its own group
// under the root CompositePodGroup and the top-level policy, linked through the
// spec.parentCompositePodGroupName field. Because CEL cannot read feature gates,
// this gate-aware mutual exclusion is enforced in the validating webhook
// (validateScheduling) rather than as a type-level CEL rule.
type JobSetScheduling struct {
    // schedulingPolicy defines the composite-level (level 1) scheduling policy for
    // the entire JobSet. Defaults to Gang when spec.scheduling is set but
    // schedulingPolicy is nil and replicatedJobs is not set. With JobSetGangOfGangs
    // enabled it configures the root CompositePodGroup and, when nil, defaults to
    // Basic if no other top-level field is set and to Gang otherwise.
    // Mutually exclusive with replicatedJobs: see the type-level comment.
    // +optional
    SchedulingPolicy *schedulingv1.WorkloadCompositePodGroupSchedulingPolicy `json:"schedulingPolicy,omitempty"`

    // schedulingConstraints defines composite-level (level 1) topology constraints
    // for the entire JobSet.
    // Mutually exclusive with replicatedJobs: see the type-level comment.
    // +optional
    SchedulingConstraints *schedulingv1.WorkloadCompositePodGroupSchedulingConstraints `json:"schedulingConstraints,omitempty"`

    // disruptionMode defines how the entire composite group (level 1) can be disrupted.
    // Mutually exclusive with replicatedJobs: see the type-level comment.
    // +optional
    DisruptionMode *schedulingv1.WorkloadCompositePodGroupDisruptionMode `json:"disruptionMode,omitempty"`

    // replicatedJobs specifies per-ReplicatedJob composite-level (level 2)
    // scheduling overrides. With JobSetGangOfGangs disabled, mutually exclusive
    // with the top-level schedulingPolicy, schedulingConstraints, and
    // disruptionMode fields, and every ReplicatedJob must be targeted by exactly
    // one entry: see the type-level comment. With JobSetGangOfGangs enabled, may
    // be combined with a top-level policy, and each untargeted ReplicatedJob gets
    // its own group under the root CompositePodGroup.
    // The list is limited to a maximum of 8 entries, since each entry compiles into
    // at least one PodGroupTemplate and the Workload API allows at most 8 templates.
    // +optional
    // +listType=atomic
    // +kubebuilder:validation:MaxItems=8
    ReplicatedJobs []ReplicatedJobScheduling `json:"replicatedJobs,omitempty"`
}

// ReplicatedJobScheduling targets one or more named ReplicatedJobs with
// level 2 (composite-level) scheduling configuration.
type ReplicatedJobScheduling struct {
    // targetReplicatedJobs is the list of ReplicatedJob names this policy applies to.
    // When more than one name is listed, the targeted ReplicatedJobs share a single
    // PodGroup with JobSetGangOfGangs disabled, and one CompositePodGroup with a leaf
    // PodGroup per ReplicatedJob with it enabled (at most 8 names in that case).
    // Every name must be unique across all replicatedJobs entries.
    // +required
    // +listType=set
    // +kubebuilder:validation:MinItems=1
    // +kubebuilder:validation:MaxItems=50
    // +kubebuilder:validation:items:MaxLength=256
    TargetReplicatedJobs []string `json:"targetReplicatedJobs,omitempty"`

    // schedulingPolicy defines the composite-level (level 2) scheduling policy (basic or
    // gang) for jobs created by the targeted ReplicatedJobs. Defaults to Gang when
    // not specified.
    // +optional
    SchedulingPolicy *schedulingv1.WorkloadCompositePodGroupSchedulingPolicy `json:"schedulingPolicy,omitempty"`

    // schedulingConstraints defines composite-level (level 2) topology constraints for
    // the targeted ReplicatedJobs' pods.
    // +optional
    SchedulingConstraints *schedulingv1.WorkloadCompositePodGroupSchedulingConstraints `json:"schedulingConstraints,omitempty"`

    // disruptionMode defines how pods within the targeted ReplicatedJobs can be disrupted.
    // +optional
    DisruptionMode *schedulingv1.WorkloadCompositePodGroupDisruptionMode `json:"disruptionMode,omitempty"`

    // job defines job-level (replica-level / level 3) scheduling
    // configuration, where each replica of the targeted ReplicatedJobs forms its
    // own independent gang (i.e. one PodGroup per Job) instead of sharing a single
    // PodGroup across every replica. This is part of the Gang-of-Gangs model. When
    // set, targetReplicatedJobs must contain exactly one ReplicatedJob name, and the
    // targeted ReplicatedJob may have at most 8 replicas (one PodGroupTemplate each).
    // With JobSetGangOfGangs disabled, the composite-level schedulingPolicy,
    // schedulingConstraints, and disruptionMode fields on this
    // ReplicatedJobScheduling must not be set, since without a CompositePodGroup
    // there is nothing to hold them above the per-Job PodGroups. With
    // JobSetGangOfGangs enabled they may be set and configure the child
    // CompositePodGroup above the per-Job PodGroups.
    // +optional
    Job *JobScheduling `json:"job,omitempty"`
}

// JobScheduling defines scheduling configuration applied at the individual
// Job (ReplicatedJob replica) level (level 3), enabling each replica to be
// scheduled as its own independent gang. The controller compiles one
// PodGroupTemplate/PodGroup per Job (replica) of the targeted ReplicatedJob, sized
// to that Job's own parallelism, rather than one PodGroup shared across all of the
// ReplicatedJob's replicas.
type JobScheduling struct {
    // +optional
    SchedulingPolicy *schedulingv1.WorkloadPodGroupSchedulingPolicy `json:"schedulingPolicy,omitempty"`
    // +optional
    SchedulingConstraints *schedulingv1.WorkloadPodGroupSchedulingConstraints `json:"schedulingConstraints,omitempty"`
    // +optional
    DisruptionMode *schedulingv1.WorkloadPodGroupDisruptionMode `json:"disruptionMode,omitempty"`
    // resourceClaims defines claims shared by all pods in each Job's PodGroup.
    // +optional
    // +listType=atomic
    // +kubebuilder:validation:MaxItems=4
    ResourceClaims []schedulingv1.WorkloadPodGroupResourceClaim `json:"resourceClaims,omitempty"`
}
```

`JobSetSpec.Scheduling` is optional and is immutable once the JobSet is running (not suspended).

### Defaulting

Defaulting applies only when `spec.scheduling` is present:

- Top-level Gang `minCount` defaults to the sum of `parallelism × replicas` across all
  ReplicatedJobs.
- Per-ReplicatedJob Gang `minCount` defaults to `parallelism × replicas` for that
  ReplicatedJob.
- With `JobSetGangOfGangs` off, a shared Gang `minCount` (one `replicatedJobs` entry targeting
  several ReplicatedJobs) defaults to the sum across those ReplicatedJobs, excluding any whose
  Jobs a sibling in the same entry defers through `DependsOn` (see
  [Sequenced Startup](#sequenced-startup)).
- With `JobSetGangOfGangs` on, a Gang `CompositePodGroup` without an explicit `minGroupCount`
  defaults to full quorum (the number of its children, excluding children an entry defers through
  `DependsOn`), each leaf's Gang `minCount` defaults to the pods of its ReplicatedJob or Job, a
  leaf under an `all` group takes `all`, and the root policy defaults as described in
  [Gang of Gangs Support](#gang-of-gangs-support).

Gang `minCount` defaulting is performed **dynamically by the JobSet controller during
compilation** — the controller computes the represented pod count and writes it to
`PodGroup.spec.minCount` — rather than by the mutating webhook writing a value back into
`JobSet.spec.scheduling`.

Sequenced startup (`DependsOn` or an `InOrder` StartupPolicy) requires the per-ReplicatedJob
model: top-level scheduling is incompatible with it, so the `spec.scheduling` block (if set)
must configure `replicatedJobs`. Because an empty `spec.scheduling` block would otherwise
default to a top-level gang, the empty/top-level case with sequenced startup is rejected at
admission rather than silently falling back. Users configure Gang (or Basic) policies for
individual ReplicatedJobs under `spec.scheduling.replicatedJobs` instead.

### Validation

The validating webhook and `workloadbuilder` enforce that:

- Every policy target names an existing ReplicatedJob and targets are unique.
- Policies are Basic or Gang; disruption modes are Single or All.
- `spec.scheduling` is immutable after jobset is running.
- With `JobSetGangOfGangs` off, top-level and per-ReplicatedJob gang values do not exceed their
  represented pod counts.
- With `JobSetGangOfGangs` on, an explicit `minGroupCount` does not exceed the children of its
  node: the root's level-2 groups (entries plus untargeted ReplicatedJobs), the targeted
  ReplicatedJobs of an entry without `job`, or the targeted ReplicatedJob's `replicas` for an entry
  with `job`, including after a downscale. Upstream does not check this, since one template can
  back several runtime children.
- A `job` Gang `minCount` does not exceed the Job's `parallelism`.
- When a single top-level gang PodGroup is used, the total represented pod count across all
  ReplicatedJobs fits in an `int32`, so the derived `minCount` is well-defined rather than
  silently saturated.
- Every ReplicatedJob uses the same `priorityClassName`. Upstream `validateWorkloadPriority`
  requires every template in a `Workload`, at any depth, to share `priorityClassName`, `priority`,
  and `preemptionPolicy`.
- With `JobSetGangOfGangs` on, a Basic node under a Gang node, an explicit non-`all` node under an
  `all` node, and `disruptionMode: all` on a Basic node are rejected, as
  `workloadbuilder.Validate` requires.
- With `JobSetGangOfGangs` off, top-level scheduling is rejected with `DependsOn` or `InOrder`
  startup. This covers an explicit top-level `schedulingPolicy` (Basic or Gang, with or without
  `minGroupCount`) and the defaulted top-level gang represented by a `spec.scheduling` block that
  sets no `replicatedJobs` entries. Sequenced startup must use per-ReplicatedJob scheduling.
- In gang-of-gangs mode (`JobSetGangOfGangs` on), a full-quorum Gang root is rejected with
  `DependsOn`/`InOrder`, since its derived quorum could never be met while a dependent child's
  Jobs are deferred. Only two root shapes are allowed with sequenced startup: an explicit `Basic`
  root, or a `Gang` root with an explicit `minGroupCount`. A root with no `schedulingPolicy` (only
  `schedulingConstraints`/`disruptionMode`) defaults to Gang and is therefore also rejected.
- An explicit Gang `minCount` cannot exceed the represented pod count, including after a
  requested downscale; this permanently blocks downscaling
  an ElasticJobSet below that count (see [Scaling](#scaling)) unless `minCount` was left unset.
- If scheduling api is specified then there can be no scheduling api on the job api itself.
- `spec.scheduling` supports exactly one of the two models above, unless the
  `JobSetGangOfGangs` gate is on. With the gate off, setting a top-level (level 1)
  `schedulingPolicy`, `schedulingConstraints`, or `disruptionMode` together with
  `replicatedJobs` (level 2) is rejected, since there is no composite PodGroup to link a
  level 1 policy to level 2 policies. With the gate on that combination is accepted and
  compiled into the composite hierarchy from
  [Gang of Gangs Support](#gang-of-gangs-support). The two-model restriction is Alpha
  behavior only.
- When only `replicatedJobs` (level 2) is set and no top-level (level 1) field
  is set, every ReplicatedJob must be targeted by exactly one `replicatedJobs`
  entry, since there is no level 1 policy for an untargeted ReplicatedJob to fall back to.
  With `JobSetGangOfGangs` on, this rule does not apply: an untargeted ReplicatedJob gets its
  own group under the root CompositePodGroup and inherits the root policy (a Basic root when
  only `replicatedJobs` is set).
- Per-ReplicatedJob mode produces one PodGroup per resulting template. The upstream Workload
  API caps `podGroupTemplates` at 8 per Workload, while `JobSetSpec.ReplicatedJobs` has no such
  cap; the webhook rejects a JobSet in per-ReplicatedJob mode whose resulting PodGroup count
  would exceed 8, rather than partitioning across multiple Workloads or merging PodGroups.
- The `alpha.jobset.sigs.k8s.io/exclusive-topology` annotation is rejected when `spec.scheduling`
  is set. See [Exclusive Placement](#exclusive-placement).
- With `JobSetGangOfGangs` on, the 8-template cap is checked per node of the tree: at most 8
  level-2 groups under the root (entries plus untargeted ReplicatedJobs), at most 8 targets in an
  entry without `job`, and at most 8 Job replicas under an entry that sets `job`.
- With `JobSetGangOfGangs` off, a `replicatedJobs` entry cannot set both `job` and its own
  `schedulingPolicy`, `schedulingConstraints`, or `disruptionMode`; with the gate on it can.

### Controller Integration

When the feature is enabled and `spec.scheduling` is non-nil:

1. **Top-level mode** is selected when there are no `replicatedJobs` entries, regardless of
   whether the effective composite policy is Gang or Basic. One WorkloadItem represents the
   entire JobSet. For a Gang policy, its PodGroup uses the total represented pod count as
   `minCount`; for a Basic policy, the PodGroup has no `minCount` and each pod is admitted
   independently. Top-level mode is incompatible with sequenced startup (`DependsOn`/`InOrder`),
   which is rejected at admission (see [Sequenced Startup](#sequenced-startup)), so a JobSet that
   reaches this branch is never sequenced.
2. **Per-ReplicatedJob mode** is selected when `replicatedJobs` entries exist. One WorkloadItem
   is built for each ReplicatedJob (or, when a `replicatedJobs` entry targets more than one
   ReplicatedJob, one shared WorkloadItem for that group). A targeted policy takes precedence
   over composite defaults. Sequenced startup requires this mode.
3. **Per-Job mode (Gang-of-Gangs)** is selected per `replicatedJobs` entry when that
   entry sets `job`. Each replica (Job) of the targeted ReplicatedJob gets its
   own WorkloadItem and PodGroup instead of sharing one PodGroup across the whole ReplicatedJob,
   so replicas can be gang-scheduled and preempted independently and can carry per-replica
   resource claims. `job` requires `targetReplicatedJobs` to name exactly one
   ReplicatedJob. With the gate off it is mutually exclusive with the composite-level
   `schedulingPolicy`, `schedulingConstraints`, and `disruptionMode` fields on the same entry;
   with the gate on those fields configure the entry's `CompositePodGroup`.
4. With the gate off, each WorkloadItem is compiled with `workloadbuilder`, and because the flat
   model builds only single-item trees, per-ReplicatedJob and per-Job templates are merged into
   one Workload. With the gate on, the whole JobSet is compiled into the one CompositePodGroup
   tree described in [Gang of Gangs Support](#gang-of-gangs-support).
5. The controller creates one PodGroup for each resulting template and sets the JobSet as the
   controller owner of the Workload and PodGroups.
6. Child Jobs receive:
   - `scheduling.k8s.io/group-template-name`, identifying the template;
   - `scheduling.k8s.io/workload-name`, set to the name of the JobSet's Workload. Kubernetes 1.38
     validates the two annotations as a pair: if either is set, both must be non-empty, or the
     API server rejects the Job; and
   - a pod-template `schedulingGroup.podGroupName` pointing to the PodGroup.

With the `JobSetGangOfGangs` gate **off**, the controller creates no `CompositePodGroup`: child Jobs
carry only the `scheduling.k8s.io/group-template-name` / `scheduling.k8s.io/workload-name`
annotation pair and no parent linkage is set. With the gate **on**, the controller always builds the
uniform CompositePodGroup tree from [Gang of Gangs Support](#gang-of-gangs-support), names it as
described in [Naming Convention](#naming-convention), and sets `spec.parentCompositePodGroupName` on
each child CPG and leaf PodGroup so it points at its parent. Child Jobs are still mapped to their
leaf via `scheduling.k8s.io/group-template-name`, paired with `scheduling.k8s.io/workload-name`, and
their Pods carry `schedulingGroup.podGroupName`. The 1.38 Job controller checks the Pod template's
`schedulingGroup` before the annotations, so it does not create PodGroups of its own for these Jobs
(KEP-5547 `manageNone`).

#### Naming Convention

The Workload is always named after the JobSet with a 10-character SHA-1 hash (`<jobset-name>-<hash>`). Because the current
`workloadbuilder` only supports single-item builder trees, every WorkloadItem the JobSet
produces is built independently and then merged into that one Workload.

Each WorkloadItem — which compiles to one PodGroupTemplate — is named according to how it was
produced:

- **Top-level mode** (composite Gang or Basic policy, no `replicatedJobs` entries): the JobSet
  name, `<jobset-name>-<hash>`.
- **Per-ReplicatedJob mode** (a ReplicatedJob with no `replicatedJobs` entry targeting
  it): the ReplicatedJob's own name, `<replicatedjob-name>-<hash>`.
- **Grouped ReplicatedJobs** (a `replicatedJobs` entry's `targetReplicatedJobs` names more
  than one ReplicatedJob): the target names joined with `-`, e.g. `<target-1>-<target-2>`.
- **Per-Job mode / Gang-of-Gangs** (a `replicatedJobs` entry sets `job`):
  one item per replica, `<replicatedjob-name>-<job-index>-<hash>`.

**With `JobSetGangOfGangs` on**, the tree uses the index-prefix model from the Kubeflow Trainer
integration (KEP-3015), extended to the composite levels. Upstream requires template names to be
unique across the whole tree, at every depth, so the scheme is collision-free by construction:

| Template | Name | Example |
|---|---|---|
| Root `CompositePodGroupTemplate` | `<jobset-name>-cpg` | `js-cpg` |
| Level-2 `CompositePodGroupTemplate` for entry `i` | `<i>-<joined-target-names>-cpg` | `0-launcher-node-cpg` |
| Leaf `PodGroupTemplate` for ReplicatedJob `r` in entry `i` | `<i>-<r>` | `0-launcher`, `0-node` |
| Group of an untargeted ReplicatedJob | the next indexes after the entries, in spec order, then as above | `2-sidecar-cpg`, `2-sidecar` |
| Per-Job leaf `PodGroupTemplate` (`job`) | `<replicatedjob-name>-<job-index>` | `worker-0` |

ReplicatedJob names are DNS-1035 labels and cannot start with a digit, so names derived from an
entry index never collide with root or per-Job names, or with each other, even when ReplicatedJob
names contain `-` (`[a, b]` gives `0-a-b`, `[a-b]` gives `1-a-b`). Per-Job names end in a digit and
composite names end in `-cpg`, so those cannot collide either. Template names that would exceed the
63-character limit are truncated and suffixed with a hash of the full name.

Runtime objects follow KEP-5547 and KEP-3015: the Workload is `<jobset-name>-<hash>`, and each
`CompositePodGroup` or `PodGroup` is `<workload-name>-<template-name>-<hash>`, truncated as needed,
with the redundant segment dropped for the root. For a JobSet `js` with a Basic root and two
entries, `[driver]` and `[workers]` where `workers` sets `job` with 2 replicas, the tree is:

```
Workload:              js-<hash>
  root CPG:            js-<hash>-<hash>                       (template js-cpg)
    child CPG:         js-<hash>-0-driver-cpg-<hash>          (template 0-driver-cpg)
      leaf PodGroup:   js-<hash>-0-driver-<hash>              (template 0-driver, driver pods)
    child CPG:         js-<hash>-1-workers-cpg-<hash>         (template 1-workers-cpg)
      leaf PodGroup:   js-<hash>-workers-0-<hash>             (template workers-0)
      leaf PodGroup:   js-<hash>-workers-1-<hash>             (template workers-1)
```

With the gate off, the Alpha naming below is unchanged in Alpha 2, so upgrading JobSet does not
rename the Workloads and PodGroups of running JobSets. Moving the gate-off path to the same model
is a beta item.

Generated WorkloadItem names must be unique within a Workload — for example, a ReplicatedJob
literally named `leader-worker` could collide with a group formed from `leader` and `worker`.
With the gate off, the controller detects this and rejects reconciliation with an error naming
the collision, rather than silently merging or overwriting a PodGroupTemplate. With the gate on
the index-prefix model rules this collision out.

The PodGroup object created for each WorkloadItem follows the same split:

- For the top-level item (composite Gang or Basic policy, no `replicatedJobs` entries), the
  PodGroup reuses the JobSet name directly: `<jobset-name>-<hash>`.
- For every other item, the PodGroup is named `<jobset-name>-<item-name>-<hash>`. If that exceeds the
  63-character DNS label limit, the JobSet name is truncated and a 10-character SHA-1 hash of
  `<jobset-name>/<item-name>` is appended instead, so the name stays deterministic and unique:
  `<truncated-jobset-name>-<hash>`.

Child Jobs are annotated with `scheduling.k8s.io/group-template-name`, set to the name of the
WorkloadItem/PodGroupTemplate that owns their pods, using the same per-level rules: the JobSet
name for top-level mode, the per-Job item name (`<replicatedjob-name>-<job-index>`) for
Gang-of-Gangs, the joined group name for a `replicatedJobs` grouping, or the
ReplicatedJob's own name otherwise. They also carry `scheduling.k8s.io/workload-name`, set to the
Workload's name, because Kubernetes 1.38+ requires the two annotations together.

If `spec.scheduling` is nil, all scheduling logic — and all of the naming above — is skipped
entirely: no Workload, PodGroup, or annotation is created.

#### Conflict detection

Workloads and PodGroups are namespaced, so a name the JobSet controller generates can collide
with an existing Workload or PodGroup in the same namespace — for example one created by Kueue's
Job integration for a plain Job, by another JobSet, or by any other controller that manages these
objects.

To keep generated names both deterministic and collision-resistant, every generated name is
suffixed with a 10-character SHA-1 hash (`<name of object>-<hash>`). The hash is computed over the
fully-qualified identity of the source object — its kind, namespace, and name (for per-Job items,
the Job index is included as well) — rather than over the human-readable name alone. Hashing the
object's identity (JobSet, ReplicatedJob, or Job) rather than just its display name gives two
properties:

- **Deterministic:** the same JobSet always produces the same Workload, PodGroup, and annotation
  names, so reconciliation is idempotent and the controller can locate the objects it owns by
  recomputing the name rather than by storing a reference.
- **Collision-resistant:** because the hash input includes the object's kind and namespace, a
  JobSet-owned object cannot share a name with a Workload or PodGroup that another controller
  derived from a different object, even when the human-readable prefixes happen to match.

When the base name (`<jobset-name>-<item-name>`) would exceed the 63-character DNS label limit, the
prefix is truncated and the hash is appended, as described in
[Naming Convention](#naming-convention), so the result stays within the limit while remaining
unique.

Naming alone is not relied on for correctness. The controller sets the JobSet as the controller
owner reference on every Workload and PodGroup it creates, and refuses to adopt or overwrite a
pre-existing object of the same name that it does not already own, surfacing a reconciliation error
instead of silently taking over another controller's resource.

#### Sequenced Startup

`DependsOn` and `InOrder` create Jobs sequentially, so a single top-level PodGroup requiring all
pods could never reach its `minCount`. With `JobSetGangOfGangs` off, top-level scheduling is
therefore rejected with sequenced startup — both an explicit top-level `schedulingPolicy` and the
defaulted top-level gang that an empty `scheduling: {}` block would otherwise produce. A JobSet
using `DependsOn` or `InOrder` must instead configure per-ReplicatedJob scheduling under
`spec.scheduling.replicatedJobs`. `AnyOrder` is unaffected and may use top-level scheduling. With
the gate on, the root is a `CompositePodGroup` and the root shapes allowed with sequenced startup
are described in [Gang of Gangs Support](#gang-of-gangs-support).

A `replicatedJobs` entry may still target several ReplicatedJobs that `DependsOn` one another and
share one Gang PodGroup. In that case the shared Gang `minCount` excludes the pods of any targeted
ReplicatedJob that depends on another targeted ReplicatedJob in the same entry, since its Jobs
are created only after that dependency is Ready. The dependent Job's Pods join the already-admitted
PodGroup afterward; the kube-scheduler does not reserve capacity for them, so they schedule
opportunistically into the space the gang already holds and remain Pending if none is left.

For example, an MPI JobSet with a `launcher` ReplicatedJob (1 Pod) that `dependsOn` a `node`
ReplicatedJob (49 Pods), both targeted by one `replicatedJobs` entry, produces a single Gang
PodGroup with `minCount: 49`. The 49 workers gang-schedule together; the launcher Pod joins the
same PodGroup once the workers are Ready. Including the launcher in `minCount` would deadlock: the
workers could not schedule until the launcher Pod existed, while the launcher is created only after
the workers are Ready. This is the same shape and `minCount` rule the Kubeflow Trainer MPI runtime
(KEP-3015) uses. Trainer compiles that Workload itself; it does not delegate Workload creation to
JobSet. The deferred launcher's capacity is not reserved, which is the open upstream problem
tracked in kubernetes/kubernetes#142855.

With `JobSetGangOfGangs` on, the same entry compiles to one group with a `node` leaf
(`minCount: 49`) and a `launcher` leaf (`minCount: 1`). The group's defaulted `minGroupCount` is
1, because the launcher is deferred: the workers are admitted as their own gang, and the launcher
leaf schedules once its Job is created. No `PodGroup` mixes the two pod templates, and no leaf
`minCount` is lowered to work around the dependency.

#### Exclusive Placement

Exclusive placement (the `alpha.jobset.sigs.k8s.io/exclusive-topology` annotation) is not
supported together with `spec.scheduling`. With the default placement strategy and a Gang
policy, the Job would never start: follower pods are admitted only after the leader pod is
scheduled, while the gang does not schedule the leader until the followers exist. The webhook
rejects the annotation on the JobSet, a ReplicatedJob's Job template, or its pod template. On
update, only annotations newly combined with `spec.scheduling` are rejected, so an existing
JobSet can still be suspended or fixed.

#### Scaling

The controller patches the generated Gang `minCount` when ElasticJobSet scaling changes the
represented pod count, as long as `minCount` was left unset in `spec.scheduling` and is therefore
fully controller-computed. This preserves the existing Workload and PodGroups and allows the
scheduler to apply the new quorum.

Because `spec.scheduling` is immutable once a jobset is unsuspended (see [API](#api)), an *explicitly*
configured `Gang.minCount` can never be lowered after the JobSet is created. A downscale that
would make the represented pod count smaller than such an explicit `minCount` is therefore
rejected at validation time, and there is no supported way to unblock it short of recreating the
JobSet. ElasticJobSets that need to scale below their initial pod count must leave `minCount`
unset so the controller can keep computing and patching it automatically; setting an explicit
`Gang.minCount` opts a JobSet out of downscaling below that value for its lifetime.

Changes to generated template fields other than `Gang.minCount` are handled as immutable
resource changes.

With `JobSetGangOfGangs` on:

- Leaf `PodGroup` `minCount` and `CompositePodGroup` `minGroupCount` are both mutable in
  Kubernetes 1.38 (kubernetes/kubernetes#141023). Leaf `minCount` is patched in place on scaling,
  as above. A defaulted `minGroupCount` is the number of child groups, which changes only when
  templates are added or removed, and that recreates the Workload (next point). No change patches
  it in place today; the controller still patches it if the derived value ever differs, so a
  future mutable input needs no new mechanism. An explicit `minGroupCount` is used as given and
  is never patched.
- `PodGroupTemplates` and `CompositePodGroupTemplates` cannot be added to or removed from a
  Workload after creation. Changing the number of Job replicas of a ReplicatedJob that uses `job`
  (one template per replica) therefore also recreates the Workload and tree.

### Delegated Scheduling (Parent-Owned Workload)

A controller that composes JobSets, such as Kubeflow Trainer, owns the `Workload` (KEP-6089: the
root controller compiles the Workload). JobSet still creates the Jobs, so it creates the runtime
`CompositePodGroup`s and `PodGroup`s for them under the parent's tree. JobSet owns the runtime
objects in both the JobSet-owned and the delegated mode, so creation, sync, suspend, resume, and
cleanup live in one controller, and the contract works for any parent, not only Trainer.

Delegation uses `CompositePodGroup`s only. There is no interim flat `PodGroup` mode
(kubernetes-sigs/jobset#1381): on Kubernetes 1.38+ the Job controller's KEP-5547
`managePodGroupOnly` already creates per-Job `PodGroup`s from a parent's flat templates, so a
JobSet mode for that case adds nothing. This direction is on the WG Workload Aware Scheduling
agenda (see [Open Questions](#open-questions)).

**Modes.** A JobSet uses at most one of the two:

| Mode | Selected by | JobSet creates |
|---|---|---|
| None | neither below | nothing |
| JobSet-owned | `spec.scheduling` | the `Workload` and its runtime tree |
| Delegated | `scheduling.k8s.io/workload-name` on the JobSet | only the runtime objects under the parent's `Workload` |

The webhook rejects a JobSet that sets both. Delegated mode needs `JobSetWorkloadAwareSchedulingAPI`
and `JobSetGangOfGangs`. With either gate off, a JobSet with the annotation is rejected, the same as
`spec.scheduling` with the gate off.

**Contract.** Delegation follows the KEP-6089 downward annotations that the Job integration
(KEP-5547) and LeaderWorkerSet (KEP-666) use, so a parent drives Job, JobSet, and LeaderWorkerSet
the same way. The parent sets:

- On the JobSet:
  - `scheduling.k8s.io/workload-name` (required): the parent's `Workload`, in the JobSet's
    namespace.
  - `scheduling.k8s.io/parent-compositepodgroup` (optional): the runtime `CompositePodGroup` that
    the JobSet's nodes attach under. When unset, each node the JobSet creates is a root.
- On every ReplicatedJob's `template.metadata.annotations`:
  - `scheduling.k8s.io/group-template-name` (required): the template in the parent's `Workload`
    for that ReplicatedJob. Each template is named by one ReplicatedJob, so every leaf holds a
    single pod template; the parent groups ReplicatedJobs in its own `CompositePodGroup`s.

The parent already knows which ReplicatedJob maps to which node, so a per-ReplicatedJob reference
lets it nest JobSet anywhere in its tree. A fixed layout would break as soon as a parent nests
differently (for example Trainer adding its own `CompositePodGroup` above a JobSet and a
LeaderWorkerSet).

The template kind sets what JobSet creates, matching levels 2 and 3 of the
[JobSet-owned tree](#gang-of-gangs-support):

- A `PodGroupTemplate`: one `PodGroup` for every Job of that ReplicatedJob.
- A `CompositePodGroupTemplate` with exactly one `PodGroupTemplate` child: one runtime
  `CompositePodGroup` for the group, and one `PodGroup` per Job from the child template.

Runtime objects are named as in [Naming Convention](#naming-convention). The JobSet name and, for
per-Job leaves, the Job index are part of the hashed input, so two JobSets under one `Workload`, or
two Jobs from one template, never collide. Child Jobs carry the leaf's
`scheduling.k8s.io/group-template-name` and `scheduling.k8s.io/workload-name` and a pod-template
`schedulingGroup.podGroupName`, as in the JobSet-owned mode, so the Job controller does not create
`PodGroup`s of its own.

**Watching the parent's Workload.** The parent's `Workload` is not owned by the JobSet, so `Owns()`
does not enqueue the JobSet for it. The controller adds a field index on JobSets keyed by
`scheduling.k8s.io/workload-name` and a `Watches(&Workload{}, EnqueueRequestsFromMapFunc(...))`
whose map function looks up that index in the `Workload`'s namespace. A predicate drops
status-only updates. This uses the same `Workload` informer as `Owns()`, so it adds no API server
list or watch, and `Workload`s that no JobSet points at map to nothing. The pattern is the one the
controller already uses to watch Pods for in-place restart.

**Lifecycle.**

- **Workload or parent not there yet.** JobSet creates no runtime objects and reports a
  condition. The `Workload`'s create event triggers the reconcile.
- **Template missing or of another shape.** Templates cannot be added after a `Workload` is
  created, so this cannot fix itself: JobSet reports a failed condition instead of requeueing.
- **Suspend, complete, or fail.** JobSet deletes the runtime objects it created and recreates them
  on resume. It never deletes or changes the parent's `Workload` or `CompositePodGroup`. The JobSet
  object itself stays, as Trainer requires (kubeflow/trainer#4441).
- **Parent changes `minCount` or `minGroupCount`.** Both are mutable in 1.38
  (kubernetes/kubernetes#141023). JobSet patches the existing runtime objects, so an elastic parent
  can resize without recreating them. This differs from LeaderWorkerSet today, where existing
  `PodGroup`s keep their value (kubernetes-sigs/lws#1162).
- **Workload recreated under the same name.** JobSet compares the `Workload` UID recorded on its
  runtime objects and recreates them when it changes.
- **JobSet deleted.** OwnerReferences remove the runtime objects.

**Validation.**

- The three annotations cannot change once set (kubernetes-sigs/lws#1144).
- `scheduling.k8s.io/workload-name` together with `spec.scheduling` is rejected.
- In delegated mode every ReplicatedJob needs `scheduling.k8s.io/group-template-name`.
- With either gate off, the annotations are rejected.

### Workload Lifecycle

| Event | Action |
|---|---|
| Scheduling configured and gate enabled | Create one Workload and its PodGroups. |
| Suspend | Delete the Workload and PodGroups. |
| Resume | Recreate them. |
| Generated template changes | Patch Gang `minCount` for represented pod-count changes; delete and recreate for other immutable template changes. |
| Restart | Retain scheduling resources; recreated Jobs receive the same mapping. |
| Complete or fail | Delete the Workload and PodGroups so the scheduler releases their resources. |
| Delete | OwnerReferences provide cleanup. |
| No scheduling configuration | Create no WAS resources. |
| Delegated (a parent owns the Workload) | Create only the runtime CompositePodGroups and PodGroups under the parent's Workload, delete them on suspend, complete, or fail, and never touch the Workload (see [Delegated Scheduling](#delegated-scheduling-parent-owned-workload)). |
| Gate disabled with scheduling configured | Reject the JobSet at admission. |

In gang-of-gangs mode (`JobSetGangOfGangs` enabled), "Workload and PodGroups" above includes the
root and child `CompositePodGroup` objects: they are created with the Workload, deleted on
suspend, complete, or fail, and recreated on resume, with the same OwnerReference-based cleanup.

**Child Jobs are recreated when their mapping changes.** In Kubernetes 1.38 a Job's
`scheduling.k8s.io/workload-name`, `scheduling.k8s.io/group-template-name`, and
`scheduling.k8s.io/parent-compositepodgroup` annotations cannot change after creation, and its pod
template, which carries `schedulingGroup.podGroupName`, is immutable. When the template a Job
maps to changes, the controller therefore deletes the active Jobs and recreates them with the new
mapping instead of updating them. This happens:

- on resume, when `spec.scheduling` was changed while suspended in a way that renames templates,
  such as adding, removing, or reordering `replicatedJobs` entries; and
- when the `JobSetGangOfGangs` gate is turned on or off, since the flat and tree models name their
  templates differently. Every running JobSet with `spec.scheduling` restarts its Jobs once after
  the controller restarts with the new gate value (a suspended JobSet does so on resume). Operators
  should flip the gate only when such a restart is acceptable.

Two lifecycle choices above are Alpha decisions with open long-term questions, raised in WG
Workload-Aware Scheduling:

- **Nil `spec.scheduling` creates nothing.** This is a declarative opt-out: a composing controller
  (for example Kubeflow Trainer) or a queueing integration can keep JobSet from creating WAS
  objects by leaving the field unset, which is simpler than detecting owner references. Always
  creating WAS objects is a Non-Goal: by current agreement a nil field stays "create nothing".
- **Suspend deletes the Workload, not just the PodGroups.** A suspended JobSet can be mutated
  before it resumes (today its Jobs' resource requests, and potentially replicas or TPU slice
  shape in the future), and such changes can alter the Workload structure itself, not only a
  gang `minCount`. Deleting and recreating the Workload on resume avoids reconciling an
  incompatible structure in place. Whether to keep this, or retain the Workload across suspend,
  is being aligned with the Job WAS controller KEPs (kubernetes/enhancements KEP-6089 and
  KEP-5547) so JobSet and Job behave consistently.

### Test Plan

- **Unit** (`pkg/controllers/scheduling_test.go`, `pkg/controllers/scheduling_reconcile_test.go`,
  `pkg/util/scheduling_test.go`): `workloadbuilder` translation for top-level and per-RJ modes,
  per-Job (Gang-of-Gangs) PodGroup templates, group/template naming and collision handling,
  `minCount` computation and defaulting, sequenced startup compiled with per-RJ scheduling,
  immutable-field recreation detection, Gang `minCount` patch-in-place on scale, and rejection of
  reconciling a pre-existing Workload the JobSet does not own.
- **Webhook** (`pkg/webhooks/jobset_webhook_test.go`): defaulting of the composite and per-RJ/per-Job
  Gang policy, no-op defaulting when the feature gate is disabled, and validation of invalid/duplicate
  targets, `minCount` exceeding represented pod counts, `spec.scheduling` immutability when not suspended, and
  feature-gate-disabled rejection. Explicitly covers disallowing level 1 and level 2
  configurations together:
  - `"top-level schedulingPolicy cannot be combined with replicatedJobs"` — a JobSet
    setting a top-level (level 1) `schedulingPolicy` together with a `replicatedJobs`
    (level 2) entry is rejected with `spec.scheduling: Forbidden: cannot set schedulingPolicy,
    schedulingConstraints, or disruptionMode together with replicatedJobs`.
  - `"replicatedJobs must cover every replicatedJob when no top-level scheduling API is
    set"` — when only level 2 is used, a ReplicatedJob left untargeted by any
    `replicatedJobs` entry is rejected, since there is no level 1 policy for it to fall
    back to.
  - `"replicatedJobs covering every replicatedJob with no top-level scheduling API is
    valid"` — the accepting counterpart, confirming level 2 alone is valid once every
    ReplicatedJob is targeted.
  - `"job cannot be combined with leaf-level schedulingPolicy"` — the analogous
    mutual-exclusion check one level down, between a `replicatedJobs` entry's leaf fields
    (level 2) and its `job` (level 3, Gang-of-Gangs per-Job).

  Also covers acceptance: a JobSet with no top-level
  `spec.scheduling` is admitted unchanged even when a ReplicatedJob's JobTemplate sets the native
  `batch/v1` Job `spec.scheduling` field directly, since the "no scheduling api on the job api
  itself" rule only applies once `spec.scheduling` is set on the JobSet.
- **Integration** (`test/integration/scheduling/scheduling_test.go`, run via
  `make test-integration` against standard `setup-envtest` binaries with WAS
  feature gates and the `scheduling.k8s.io/v1alpha3` and `scheduling.k8s.io/v1beta1` API
  versions enabled). The Gang-of-Gangs specs need the `scheduling.k8s.io/v1beta1`
  CompositePodGroup API and are skipped until `setup-envtest` ships Kubernetes 1.38 binaries; a
  spec covers the reconcile error raised when that API is not served:
  - Workload/PodGroup creation for per-RJ leaf overrides, top-level Gang with no overrides, and
    Basic-only top-level and per-RJ modes; child-Job annotation with the owning template name in
    each mode.
  - No scheduling objects created when `spec.scheduling` is nil, and OwnerReferences set on the
    Workload/PodGroups for garbage collection.
  - No JobSet-level `spec.scheduling` with a native `batch/v1` Job `spec.scheduling` (WorkloadWithJob)
    set directly on a ReplicatedJob's JobTemplate (see
    `site/static/examples/scheduling/no-top-level-scheduling-per-job-gang.yaml`): JobSet creates no
    Workload/PodGroup of its own and does not modify, reject, or strip the Job template's
    `spec.scheduling`, leaving the Kubernetes Job controller to compile that Job's Workload/PodGroup
    independently; a sibling ReplicatedJob with no `spec.scheduling` on its JobTemplate remains
    ordinary, ungrouped pods.
  - Suspend/resume lifecycle: no objects on creation while suspended, deletion on suspend,
    recreation on resume, and repeated suspend-resume cycles.
  - `DependsOn` and `InOrder` startup with per-ReplicatedJob scheduling producing one Gang
    PodGroup per ReplicatedJob, and rejection of top-level scheduling with sequenced startup.
  - A shared Gang PodGroup from one `replicatedJobs` entry targeting several ReplicatedJobs that
    `DependsOn` one another (the MPI launcher + node shape): the gang `minCount` excludes the
    deferred member's pods, and the deferred Job's Pods join the PodGroup once its dependency is
    Ready.
  - Per-Job PodGroups when `job` is set (Gang-of-Gangs per-Job model).
  - Generated PodGroup name exceeding the 63-character DNS label limit at each naming level —
    long JobSet/ReplicatedJob names chosen so `<jobset-name>-<item-name>` overflows — verifying
    against the real envtest apiserver (which enforces `metav1.ObjectMeta.Name` validation,
    unlike the `podGroupName`/`schedulingPodGroupName` unit tests) that the PodGroup is still
    created successfully with the truncated-name-plus-hash form, the child Job's
    `scheduling.k8s.io/group-template-name` annotation and `schedulingGroup.podGroupName`
    reference the same (truncated) name, and the same overflowing inputs always resolve to the
    same generated name across reconciles:
    - **Per-ReplicatedJob mode**: one ReplicatedJob whose name alone pushes
      `<jobset-name>-<replicatedjob-name>` over the limit.
    - **Grouped ReplicatedJobs**: a `replicatedJobs` entry targeting multiple
      ReplicatedJobs whose joined `SchedulingGroupName` overflows the limit.
    - **Per-Job / Gang-of-Gangs mode**: a targeted ReplicatedJob with enough replicas that its
      `jobSchedulingItemName` (`<replicatedjob-name>-<job-index>`) overflows the limit for at
      least one replica, and each replica's PodGroup remains distinct after truncation.
    - Top-level mode is excluded: its PodGroup always reuses the JobSet name verbatim
      (`schedulingPodGroupName` never appends a template name in that case), so it cannot
      overflow independently of the JobSet's own name, which is already bounded by JobSet
      admission.
  - Gang `minCount` patched in place when ElasticJobSet scaling changes parallelism.
  - DRA `resourceClaims` propagation from `JobScheduling` to per-Job PodGroups, including
    direct `ResourceClaimName` references, multiple claims on one PodGroup, and preservation
    across a suspend-resume cycle.
  - Feature-gate-disabled behavior: no scheduling objects created, and reconciliation skipped even
    when `spec.scheduling` is set (the webhook is expected to have already rejected it).
- **Webhook integration** (`test/integration/webhook/scheduling_webhook_test.go`): with
  `JobSetGangOfGangs` on, a full-quorum `Gang` root combined with `DependsOn` is rejected at
  admission, while a `Basic` root or a `Gang` root with an explicit `minGroupCount` is accepted.
- **E2E** (`test/e2e/scheduling/scheduling_test.go`, run via `make test-e2e-kind-scheduling` on a
  Kind cluster built from the Kubernetes v1.38.0-beta.0 release with WAS feature gates enabled —
  see `hack/e2e-scheduling-cluster.sh`). The Gang-of-Gangs specs run in an ordered container that
  enables `JobSetGangOfGangs` by updating the controller configuration and restarting the
  controller, as the custom configuration suite does, and restores the default afterwards:
  - Workload/PodGroup creation for per-RJ leaf overrides, top-level Gang with no overrides, and
    computed `minCount` with an empty `scheduling` block.
  - Suspend and recreate-on-resume behavior.
  - Gang-scheduling a single ReplicatedJob with multiple pods, and per-RJ PodGroups with
    `DependsOn` startup.
  - Preemption of a low-priority JobSet's PodGroup when a high-priority JobSet needs its
    resources.
  - Gang `minCount` patched in place on ElasticJobSet scaling.
  - Per-Job PodGroups when `job` is set (Gang-of-Gangs per-Job model).
  - Gang-of-Gangs (`JobSetGangOfGangs` gate) combined with `DependsOn`:
    - A `Basic` root over per-child `Gang`s with `DependsOn: Ready` builds the composite tree
      (root + per-entry child `CompositePodGroup`s, leaf `PodGroup`s linked via
      `spec.parentCompositePodGroupName`, correct leaf `minCount`s) and the JobSet completes.
    - `DependsOn: Complete` sequencing: worker Jobs are not created until the driver completes,
      and the composite tree still converges.
    - An untargeted ReplicatedJob gets its own group under the root `CompositePodGroup`, with
      one leaf for its pods, while a targeted sibling uses `DependsOn`.
    - An entry targeting a `launcher` that `DependsOn` a `node` ReplicatedJob gets one leaf per
      ReplicatedJob and a defaulted `minGroupCount` of 1, so the workers schedule first and the
      launcher leaf schedules once its Job is created.
  - Gang-of-Gangs use cases (`JobSetGangOfGangs` gate):
    - Nested topology: a zone-constrained Gang root over rack-constrained leader and worker
      groups places each group in one rack and both racks in one zone, and a JobSet that cannot
      fit in one zone stays pending as a whole.
    - Per-group disruption: under a Basic root, preempting a worker pod in an `all` group
      disrupts every worker while a `single` leader group is left running.
    - Uniform tree: a top-level-only JobSet and a `replicatedJobs`-only JobSet both produce the
      three-level tree, with the expected default root policy.

  Unit and webhook coverage for Alpha 2 adds: index-prefix template names (including the
  `[a, b]` vs `[a-b]` case and truncation), default root policy and `minGroupCount`, per-node cap
  rejection (more than 8 level-2 groups, more than 8 targets in an entry without `job`, more than
  8 Job replicas with `job`), entry-level fields with `job` accepted only with the gate on,
  in-place patching of a defaulted `minGroupCount`, and Workload recreation when the replica count
  under `job` changes. It also covers one leaf per targeted ReplicatedJob and one group per
  untargeted ReplicatedJob; `minGroupCount` above the node's children rejected at the root, on an
  entry, and on an entry with `job`; `job` `minCount` above `parallelism` rejected; the defaulted
  entry `minGroupCount` leaving out a `DependsOn`-deferred ReplicatedJob; `all` copied to unset
  descendants and an explicit `single` under `all` rejected; a Basic entry under a Gang root
  rejected; and ReplicatedJobs with different `priorityClassName`s rejected.

  Delegated scheduling adds: the mode checks (annotation with `spec.scheduling`, a missing
  `group-template-name`, either gate off, and annotation changes, all rejected); mapping a
  `PodGroupTemplate` to a leaf for one ReplicatedJob and a `CompositePodGroupTemplate` to a group
  with per-Job leaves; the `Workload` watch enqueuing only the JobSets that point at it; waiting for
  a missing `Workload`; a failed condition for a missing template; patching existing runtime objects
  when the parent changes `minCount` or `minGroupCount`; recreating them when the `Workload` UID
  changes; and leaving the parent's `Workload` untouched on suspend and delete.

  DRA resource-claim propagation and feature-gate-disabled behavior are covered at the
  integration level only; the E2E suite does not re-test them on a live cluster.

### Downstream Integrations

Queueing systems such as Kueue are downstream consumers of the WAS `scheduling` configuration
exposed by this KEP. How they consume it — single all-or-nothing gang admission vs. per-
ReplicatedJob admission, partial eviction, or shape-aware preemption — is out of scope here and
is owned by a follow-up Kueue-side design, tracked separately in
[kueue#13707](https://github.com/kubernetes-sigs/kueue/issues/13707).

### Graduation Criteria

This feature relies on upstream feature gates (GenericWorkload, and for gang of gangs
CompositePodGroup and TopologyAwareWorkloadScheduling) and APIs.
Workload and PodGroup are beta in 1.37 while CompositePodGroups are alpha in 1.37 and beta in 1.38.

Stage headers name the JobSet release; the Kubernetes version each stage needs is noted
alongside.

#### Alpha (v0.13.0, Kubernetes 1.37)

- JobSetWorkloadAwareSchedulingAPI feature gate, API, defaulting, and validation are implemented.
- The controller creates Workloads and PodGroups through `workloadbuilder`.
- Unit, integration, and WAS-enabled E2E coverage is available.

#### Alpha 2 (v0.14.0, Kubernetes 1.38+)

- Requires Kubernetes 1.38+ so the tree is built on the beta CompositePodGroup API. The upstream
  `CompositePodGroup` feature gate is still off by default in 1.38 and must be enabled.
- `JobSetGangOfGangs` feature gate added (off by default, Alpha), needs
  `JobSetWorkloadAwareSchedulingAPI`.
- With the gate on and the CompositePodGroup API present, every JobSet with `spec.scheduling`
  compiles to the uniform root → level-2 → leaf tree (see
  [Gang of Gangs Support](#gang-of-gangs-support)), named with the index-prefix model.
- The Alpha rules rejecting a top-level policy together with `replicatedJobs`, and entry-level
  fields together with `job`, are dropped when the gate is on.
- Delegated `CompositePodGroup` scheduling (see
  [Delegated Scheduling](#delegated-scheduling-parent-owned-workload)), with unit, integration,
  and E2E coverage.
- Unit, integration, and E2E coverage for the tree, including parent/leaf linkage, the
  gang-of-gangs + `DependsOn` cases above, and a reconcile error (not admission rejection) when
  the CompositePodGroup API is not served.
- The webhook rejects a full-quorum `Gang` root combined with `DependsOn`/`InOrder` (which would
  deadlock); a `Basic` root, or a `Gang` root with an explicit `minGroupCount`, is required with
  sequenced startup.

#### Beta

- `JobSetGangOfGangs` folds into `JobSetWorkloadAwareSchedulingAPI`, so the CompositePodGroup
  tree is the only path. This renames the Workload and PodGroups of running JobSets on upgrade.
- The feature gates graduate to beta (on by default) only after the upstream WAS APIs reach v1
  and every Kubernetes version JobSet supports serves them. Until then they stay alpha and off by
  default.
- `spec.scheduling` already embeds the stable `scheduling.k8s.io/v1` building-block types, and
  Beta keeps them. Any later upstream change to those types gets a documented migration for
  JobSets that use the affected fields.
- The gate-off naming moves to the index-prefix model.
- Downstream distributions may choose to enable the gates when they detect the APIs on a
  cluster; upstream JobSet does not.

#### GA

- No bugs

## Implementation History

- 2026-06-28: KEP created and alpha implementation added, including Workload/PodGroup
  integration, per-ReplicatedJob scheduling, sequenced-startup handling, lifecycle handling,
  immutable-spec recreation, and DRA resource-claim propagation.
- 2026-10-13: Added the gang of gangs (CompositePodGroup) design for Alpha 2, gated by the
  `JobSetGangOfGangs` feature gate.
- 2026-10-24: Gang of gangs controller and validation proposed in the implementation PR
  (kubernetes-sigs/jobset#1372, in review). Parent linkage uses the
  `spec.parentCompositePodGroupName` field rather than the annotation the original design named,
  and a full-quorum Gang root is rejected with `DependsOn`/`InOrder` startup.
- 2026-10-31: Adopted the uniform CompositePodGroup tree and the index-prefix naming for Alpha 2,
  and outlined delegated scheduling as two separate integrations, following review on
  kubernetes-sigs/jobset#1367 and the Kubeflow Trainer integration (KEP-3015).
- 2026-11-01: Moved the detailed PodGroup delegation design to a follow-up tracked in
  kubernetes-sigs/jobset#1381.
- 2026-12-16: Replaced the two-stage delegation outline with a CompositePodGroup-only delegated
  design and dropped the flat PodGroup mode from kubernetes-sigs/jobset#1381, following discussion
  with WG Workload Aware Scheduling and Kubeflow Trainer.
- 2026-12-16: Switched the gang-of-gangs tree to one leaf `PodGroup` per ReplicatedJob and removed
  the fallback group, and added `minGroupCount` bounds, the tree-wide priority rule, and the
  builder's parent-child policy rules, following review on kubernetes-sigs/jobset#1367.

## Drawbacks

- Depends on pre-stable `scheduling.k8s.io/v1beta1` APIs for phase 1.
- Adds scheduling resources and reconciliation complexity to the JobSet controller.
- With `JobSetGangOfGangs` off, per-ReplicatedJob and sequenced modes are independently admitted
  because no composite PodGroup hierarchy is created.
- The uniform tree creates more objects than the flat Alpha layout (a root, one
  `CompositePodGroup` per group, and one leaf per ReplicatedJob, even for a single gang).
- One leaf per ReplicatedJob caps an entry at 8 targets until the upstream per-node limit is
  raised.

## Open Questions

- **Per-group preemption knobs.** Upstream `validateWorkloadPriority` requires every template in
  a `Workload` to share `priorityClassName`, `priority`, and `preemptionPolicy`, so one JobSet
  cannot give its leader and workers different preemption settings, and this API exposes only
  `disruptionMode` per group. Is per-group `disruptionMode` enough for the "different preemption
  knobs for leader and workers" use case, or should upstream relax the rule?
- **Per-Job leaves through the Job controller.** KEP-6089 recommends that a parent stamp the
  template and parent annotations on child Jobs and let the Job controller create each leaf.
  Kubernetes 1.38 supports this behind the `WorkloadWithJob` gate (beta, off by default): a Job
  with the delegation annotations and no `schedulingGroup` gets its PodGroup from the Job
  controller. JobSet creates the leaves itself and sets `schedulingGroup`, so it works with that
  gate off; whether to switch once `WorkloadWithJob` is on by default is open.
- **Delegation scope (WG Workload Aware Scheduling).** Confirm that delegation skips the flat
  `PodGroup` mode, whether it ships in this KEP or a follow-up, and whether patching existing
  runtime objects on a parent's `minCount` change should become the shared rule for Job,
  JobSet, and LeaderWorkerSet (LeaderWorkerSet keeps the old value today,
  kubernetes-sigs/lws#1162).
- **Partial quorum with `DependsOn`.** A Gang root with sequenced startup is rejected unless
  `minGroupCount` is explicit. Defaulting it to the number of non-deferred children instead
  would mirror the leaf `minCount` rule; this depends on kubernetes/kubernetes#142855.

## Alternatives

### Template Delegation Model

KEP-6089 also permits scheduling configuration inside an embedded Job template. This KEP rejects
that model because it splits configuration across API levels, depends on upstream Job API
changes, and does not match JobSet's existing targeted-policy pattern. Centralized configuration
keeps the API in one place and avoids that dependency.

Setting scheduling configuration within a Job Template will be rejected at validation time.
