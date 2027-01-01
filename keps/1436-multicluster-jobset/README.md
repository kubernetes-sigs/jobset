# KEP-1436: MultiCluster JobSet

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Distribution modes](#distribution-modes)
  - [User Stories](#user-stories)
    - [Story 1: Same training job in several clusters](#story-1-same-training-job-in-several-clusters)
    - [Story 2: Multi-slice JAX across clusters](#story-2-multi-slice-jax-across-clusters)
    - [Story 3: One JobSet too large for any single cluster](#story-3-one-jobset-too-large-for-any-single-cluster)
  - [Notes/Constraints/Caveats](#notesconstraintscaveats)
  - [Risks and Mitigations](#risks-and-mitigations)
- [Design Details](#design-details)
  - [Repository layout](#repository-layout)
  - [API](#api)
  - [Finding clusters](#finding-clusters)
  - [Member JobSets](#member-jobsets)
  - [Networking](#networking)
  - [Indexes in Split mode](#indexes-in-split-mode)
  - [Startup](#startup)
  - [Status and failure handling](#status-and-failure-handling)
  - [Deletion](#deletion)
  - [Interaction with Kueue MultiKueue](#interaction-with-kueue-multikueue)
  - [Open Questions](#open-questions)
  - [Test Plan](#test-plan)
    - [Unit Tests](#unit-tests)
    - [Integration tests](#integration-tests)
    - [E2E tests](#e2e-tests)
  - [Graduation Criteria](#graduation-criteria)
- [Implementation History](#implementation-history)
- [Drawbacks](#drawbacks)
- [Alternatives](#alternatives)
<!-- /toc -->

## Summary

This KEP adds an experimental `MultiClusterJobSet` API and controller. The
controller runs on a manager cluster, finds worker clusters through SIG
Multicluster [ClusterProfiles], and creates member JobSets in those clusters.
It supports three ways to distribute work: independent copies, one run made of
several whole JobSets, and one JobSet whose Jobs are split across clusters.

The JobSet API and the JobSet controller stay unchanged, except for one small
change behind a feature gate that Split mode needs for job indexes (see
[Indexes in Split mode](#indexes-in-split-mode)). The new code lives in its own
folder, with its own build, deployment and tests, so it is clearly marked as
experimental.

[ClusterProfiles]: https://github.com/kubernetes/enhancements/tree/master/keps/sig-multicluster/4322-cluster-inventory

## Motivation

Users increasingly want to run one training workload across several clusters,
because no single cluster has enough accelerators, or because capacity is spread
across regions or providers ([#1436]). Today JobSet runs in a single cluster:

- Pods find each other through a headless Service in the JobSet's own cluster
  and namespace ([jobset_controller.go#L1135-L1165]), and the coordinator address
  has the in-cluster form `<jobset>-<rjob>-<jobIdx>-<podIdx>.<subdomain>`
  ([jobset_controller.go#L1756-L1760]).
- Job indexes such as `jobset.sigs.k8s.io/job-global-index` are computed from
  the JobSet's own `replicatedJobs` ([jobset_controller.go#L1405-L1409],
  [jobset_controller.go#L1762-L1788]).

Kueue MultiKueue can already send a whole JobSet to one worker cluster, using
`spec.managedBy` ([jobset_multikueue_adapter.go#L63-L74]). Running one job across
several clusters is an explicit non-goal of MultiKueue ([KEP-693#L75-L77]).
Volcano's HyperJob covers a similar need for Volcano Jobs
([hyperjob-multi-cluster-job-splitting.md]).

[#1436]: https://github.com/kubernetes-sigs/jobset/issues/1436
[jobset_controller.go#L1135-L1165]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/pkg/controllers/jobset_controller.go#L1135-L1165
[jobset_controller.go#L1756-L1760]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/pkg/controllers/jobset_controller.go#L1756-L1760
[jobset_controller.go#L1405-L1409]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/pkg/controllers/jobset_controller.go#L1405-L1409
[jobset_controller.go#L1762-L1788]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/pkg/controllers/jobset_controller.go#L1762-L1788
[jobset_multikueue_adapter.go#L63-L74]: https://github.com/kubernetes-sigs/kueue/blob/db45dea75cf111cdbadedb98326109bf0ad32d28/pkg/controller/jobs/jobset/jobset_multikueue_adapter.go#L63-L74
[KEP-693#L75-L77]: https://github.com/kubernetes-sigs/kueue/blob/db45dea75cf111cdbadedb98326109bf0ad32d28/keps/693-multikueue/README.md#L75-L77
[hyperjob-multi-cluster-job-splitting.md]: https://github.com/volcano-sh/volcano/blob/ad94316f0c420614c3e0108453148d271d79407e/docs/design/hyperjob-multi-cluster-job-splitting.md

### Goals

- A new namespaced `MultiClusterJobSet` API, served by a controller that runs on
  a manager cluster and is deployed separately from the JobSet controller.
- Find worker clusters through SIG-MC ClusterProfiles with
  [multicluster-runtime], so it works on any platform that publishes them
  (for example OCM, behind its alpha `ClusterProfile` feature gate
  ([lifecycle_controller.go#L429])).
- Support three distribution modes: `Independent`, `Coupled` and `Split`
  (see [Distribution modes](#distribution-modes)).
- Give every member pod the information it needs to join the run: the
  coordinator address, its member index, and (in Split mode) correct global
  job indexes.
- Report one combined status on the `MultiClusterJobSet`, and apply one failure
  policy across all members.
- Keep the code in its own folder with its own `go.mod`, build, image,
  manifests and tests.

[multicluster-runtime]: https://github.com/kubernetes-sigs/multicluster-runtime
[lifecycle_controller.go#L429]: https://github.com/open-cluster-management-io/ocm/blob/c820cd0d57a2be51f74da4bf37cbdeb0ecc2e625/pkg/registration/hub/clusterprofile/lifecycle_controller.go#L429

### Non-Goals

- Setting up cross-cluster networking. `Coupled` and `Split` require users to
  bring routable pod IPs and a way to resolve names across clusters (for
  example a Multi-Cluster Services implementation or Submariner). The controller
  documents and checks these requirements, but does not install them.
- Gang scheduling across clusters (all members admitted and started at the same
  instant). See [Startup](#startup).
- Choosing clusters based on free capacity or quota. That is the job of the
  platform (ClusterProfile selection, OCM Placement, Karmada) or of Kueue.
  Automatic splitting based on free capacity can be a follow-up.
- Splitting a single Job across clusters. The smallest unit placed in a cluster
  is one Job of a replicatedJob.
- Changing the JobSet API, beyond the Split-mode index change described below.

## Proposal

### Distribution modes

| Mode | Each cluster runs | Traffic between clusters | Needs from the user |
|---|---|---|---|
| `Independent` | A full JobSet | None | Nothing extra |
| `Coupled` | One or more full JobSets that form one run (for example one JAX slice each) | Between pods of different members; only the coordinator name has to resolve across clusters | Routable pod IPs; a cross-cluster name for the coordinator |
| `Split` | Some Jobs of one logical JobSet | Between any pods; hostnames may have to resolve across clusters | Routable pod IPs; cross-cluster names for pods |

- In `Independent` mode the members don't talk to each other. This fits running
  separate training jobs (for example a sweep, or sharded data with no
  all-reduce between shards) in several clusters with one object.
- In `Coupled` mode the members form one run. Each member is a complete JobSet,
  so pod hostnames and indexes inside a member stay unchanged. Frameworks such as
  JAX take only the address of process 0 at startup
  ([distributed.py#L310-L314]), so that is the one name that has to resolve
  across clusters. Pods in different slices still talk to each other directly:
  the multislice guide notes that traffic between slices goes over the
  data-center network ([tpu_multislice.md#L11-L13]).
- In `Split` mode one JobSet spec is cut at Job boundaries, and its Jobs are
  placed in several clusters. Job indexes stay global, as if the JobSet ran in
  one cluster. This is the most general mode, and the one asked for in
  [#1436].

`Coupled` is a special case of `Split` where each cluster gets whole copies of
the same JobSet. The two are kept as separate modes because `Coupled` needs no
change to the JobSet controller, so it can ship first.

[distributed.py#L310-L314]: https://github.com/jax-ml/jax/blob/93ee5095e6c9460b464722438bea3283b9bb0c68/jax/_src/distributed.py#L310-L314
[tpu_multislice.md#L11-L13]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/site/content/en/docs/tasks/tpu_multislice.md#L11-L13

### User Stories

#### Story 1: Same training job in several clusters

As an ML engineer, I want to run the same fine-tuning JobSet with different
data shards in three clusters, and see one status. I create a
`MultiClusterJobSet` with `mode: Independent` and `members: 3`. Each pod gets
its member index, which it uses to pick its shard.

#### Story 2: Multi-slice JAX across clusters

As an ML engineer, I want to train on 4 TPU slices, but no single cluster has
4 free slices. I create a `MultiClusterJobSet` with `mode: Coupled`, a JobSet
template for one slice, and `members: 4`. The controller places members in the
clusters, picks member 0's first pod as coordinator, and passes its
cross-cluster address to every pod.

#### Story 3: One JobSet too large for any single cluster

As a platform engineer, I have a JobSet with a `driver` replicatedJob
(1 replica) and a `workers` replicatedJob (64 replicas), and no cluster can run
all 64 workers. I create a `MultiClusterJobSet` with `mode: Split` and say that
`workers` can be spread over up to 4 clusters. Each pod sees the same
`job-global-index` and `global-replicas` values it would see in a single
cluster.

### Notes/Constraints/Caveats

- The Multi-Cluster Services API names the pods of an exported headless Service
  `<hostname>.<clusterid>.<svc>.<ns>.svc.clusterset.local`
  ([KEP-1645#L777-L790]). The name includes the cluster ID, so in-cluster pod
  hostnames can't be reused unchanged across clusters.
- KEP-1645 specifies these records only for ready endpoints. The JobSet headless
  Service publishes records for pods that aren't ready yet, by default
  ([jobset_types.go#L441-L444]). A startup flow that works in one cluster can
  fail across clusters if workers look up the coordinator before it is ready.
  The user guide must say so.
- `spec.managedBy` is immutable and the JobSet controller skips JobSets managed
  by another controller ([jobset_types.go#L166-L180],
  [jobset_controller.go#L1559-L1565]).

[KEP-1645#L777-L790]: https://github.com/kubernetes/enhancements/blob/18a70e7449b40677daa0a50c7bd5dd29aea00855/keps/sig-multicluster/1645-multi-cluster-services-api/README.md#L777-L790
[jobset_types.go#L441-L444]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/api/jobset/v1alpha2/jobset_types.go#L441-L444
[jobset_types.go#L166-L180]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/api/jobset/v1alpha2/jobset_types.go#L166-L180
[jobset_controller.go#L1559-L1565]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/pkg/controllers/jobset_controller.go#L1559-L1565

### Risks and Mitigations

- **Partial starts waste accelerators.** Some members may run while others wait
  for capacity. Mitigation: create members suspended and resume them only when
  all are created (see [Startup](#startup)), plus a `startupTimeout` that
  deletes all members if not all of them start. Real admission across clusters
  can come from Kueue later.
- **Credentials to worker clusters.** The controller needs to create JobSets in
  worker clusters. It gets credentials through multicluster-runtime's
  kubeconfig strategies (ClusterProfile access providers or a Secret)
  ([kubeconfigstrategy]), and its RBAC on workers should be limited to
  JobSets and ServiceExports in the target namespaces.

[kubeconfigstrategy]: https://github.com/kubernetes-sigs/multicluster-runtime/tree/e6043474daf7724528515e45b792c72548225992/providers/cluster-inventory-api/kubeconfigstrategy
- **Users expect networking to just work.** Mitigation: `Coupled` and `Split`
  require an explicit networking setting and are documented with the MCS and
  readiness points above.
- **Experimental code affects JobSet users.** Mitigation: separate folder,
  separate module and image; the only change to the JobSet controller is behind
  a feature gate that is off by default.

## Design Details

### Repository layout

Following the maintainers' guidance in [#1436], the code is kept separate:

```
multicluster/
├── go.mod              # own module; depends on the JobSet API module
├── Makefile            # build, test, image, deploy targets
├── api/v1alpha1/       # MultiClusterJobSet types
├── cmd/                # controller manager
├── pkg/controller/     # reconciler, member builder, status aggregation
├── config/             # kustomize manifests (CRD, RBAC, Deployment)
└── test/
    ├── integration/    # envtest with several API servers
    └── e2e/            # kind: 1 manager + 2 worker clusters
```

The JobSet root module and its release artifacts don't depend on this folder.
CI uses separate jobs.

### API

Group `multicluster.jobset.x-k8s.io`, version `v1alpha1`, namespaced:

```go
type MultiClusterJobSetSpec struct {
    // mode is Independent, Coupled or Split. Immutable.
    Mode DistributionMode `json:"mode"`

    // template is the JobSet spec to run. In Independent and Coupled mode it
    // is the spec of each member. In Split mode it is the spec of the whole
    // logical JobSet.
    Template JobSetTemplate `json:"template"`

    // members is the number of member JobSets. Independent and Coupled only.
    // +optional
    Members *int32 `json:"members,omitempty"`

    // split says how each replicatedJob may be spread. Split mode only.
    // A replicatedJob not listed here is placed in one cluster.
    // +optional
    Split []ReplicatedJobSplit `json:"split,omitempty"`

    // clusterSelector selects ClusterProfiles that may run members.
    // +optional
    ClusterSelector *metav1.LabelSelector `json:"clusterSelector,omitempty"`

    // coordinator selects the pod whose address is passed to all members.
    // Coupled and Split only. Defaults to the first pod of member 0.
    // +optional
    Coordinator *jobsetv1alpha2.Coordinator `json:"coordinator,omitempty"`

    // networking says how cross-cluster names are formed. Required for
    // Coupled and Split. v1alpha1 supports MultiClusterServices.
    // +optional
    Networking *Networking `json:"networking,omitempty"`

    // startupTimeoutSeconds is how long to wait for all members to start
    // before deleting them and marking the MultiClusterJobSet Failed.
    // +optional
    StartupTimeoutSeconds *int32 `json:"startupTimeoutSeconds,omitempty"`
}

type ReplicatedJobSplit struct {
    // name of the replicatedJob in the template.
    Name string `json:"name"`
    // maxClusters is the most clusters this replicatedJob's Jobs may use.
    MaxClusters int32 `json:"maxClusters"`
}

type MultiClusterJobSetStatus struct {
    Conditions []metav1.Condition `json:"conditions,omitempty"`
    // members lists each member JobSet, where it runs, which Jobs it holds,
    // and its last observed phase.
    Members []MemberStatus `json:"members,omitempty"`
    Restarts int32 `json:"restarts,omitempty"`
}
```

`JobSetTemplate` (object metadata plus a `jobsetv1alpha2.JobSetSpec`) is defined
in the new module, so the JobSet API doesn't need a new type.

### Finding clusters

The controller uses multicluster-runtime's Cluster Inventory API provider, which
watches ClusterProfiles and connects to each cluster once its ClusterProfile is
healthy ([provider.go#L178-L224]). `clusterSelector` filters ClusterProfiles by
label. In v1alpha1 the controller places members in the selected clusters in a
stable order (sorted by name), spreading Split-mode Jobs evenly. A placement
hook (for example reading OCM PlacementDecisions) can come later.

[provider.go#L178-L224]: https://github.com/kubernetes-sigs/multicluster-runtime/blob/e6043474daf7724528515e45b792c72548225992/providers/cluster-inventory-api/provider.go#L178-L224

### Member JobSets

For each member the controller creates a JobSet in the worker cluster:

- Name `<mcjs-name>-<memberIdx>` in Independent and Coupled mode. In Split mode
  every member uses the MultiClusterJobSet's name, so pod hostnames match the
  single-cluster form and MCS names differ only by cluster ID.
- Same namespace as the MultiClusterJobSet.
- Labels `multicluster.jobset.x-k8s.io/name`, `.../uid` and `.../member-index`,
  used for watches and cleanup (a namespaced object on the manager can't own
  objects in another cluster).
- `spec.managedBy` unset, so the worker's JobSet controller runs it, as
  MultiKueue does.
- Pod template env vars and annotations added by the controller:
  `JOBSET_MC_MEMBER_INDEX`, `JOBSET_MC_MEMBERS`, and in Coupled and Split mode
  `JOBSET_MC_COORDINATOR` (the cross-cluster address).
- `spec.coordinator` is left unset on members, because the JobSet controller
  would overwrite the coordinator annotation with the in-cluster form
  ([jobset_controller.go#L1438-L1441]).

[jobset_controller.go#L1438-L1441]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/pkg/controllers/jobset_controller.go#L1438-L1441

### Networking

`networking.type: MultiClusterServices` is the only v1alpha1 option. The
controller:

1. Creates a `ServiceExport` for the member's headless Service in each worker
   cluster (Coupled and Split).
2. Builds the coordinator address as
   `<pod-hostname>.<clusterid>.<svc>.<ns>.svc.clusterset.local`, where
   `clusterid` comes from the worker's `cluster.clusterset.k8s.io`
   ClusterProperty ([KEP-2149]).
3. Reports a `NetworkingReady=False` condition if the `ServiceExport` CRD is
   missing in a worker cluster.

[KEP-2149]: https://github.com/kubernetes/enhancements/tree/18a70e7449b40677daa0a50c7bd5dd29aea00855/keps/sig-multicluster/2149-clusterid

Other options from the discussion, such as sending pod IPs through the manager
after scheduling (the approach JesseStutler described), can be added as new
`networking.type` values.

### Indexes in Split mode

In Split mode a member holds only some of the logical JobSet's Jobs. Today the
JobSet controller computes `replicatedjob-replicas`, `global-replicas`,
`job-index` and `job-global-index` from the member's own spec
([jobset_controller.go#L1405-L1409]), so a member
holding workers 32-63 would label them 0-31, with `global-replicas` 32.

This needs a small change in the JobSet controller, behind a new feature gate
`MultiClusterJobSet` (off by default). Two options:

- **A. Index offsets on the member JobSet.** The MultiClusterJobSet controller
  sets, per replicatedJob, the first logical job index held by the member and
  the logical replica count. The JobSet controller adds the offset when it
  computes indexes and uses the logical counts for `global-replicas` and
  `replicatedjob-replicas`. Job names would include the logical index, so
  names in different clusters don't overlap.
- **B. No JobSet change.** The MultiClusterJobSet controller injects the logical
  indexes as extra env vars, and workloads read those instead of the JobSet
  labels. This keeps JobSet untouched but breaks tools that read the existing
  labels.

This KEP proposes A, as a field or annotation to be agreed with the JobSet
maintainers. Split mode ships after Independent and Coupled, because it is the
only mode that needs this change.

### Startup

To avoid most partial starts without cross-cluster gang scheduling:

1. The controller creates all members with `spec.suspend: true`
   ([jobset_types.go#L155-L156]).
2. When every member exists, it resumes them all.
3. If not all members report running pods within `startupTimeoutSeconds`, it
   deletes all members and marks the MultiClusterJobSet `Failed`.

This doesn't guarantee that all pods get scheduled together. Using Kueue for
admission across clusters is left to a follow-up.

[jobset_types.go#L155-L156]: https://github.com/kubernetes-sigs/jobset/blob/9367b72e9fc74777833cb863a3bf8ca84607d86c/api/jobset/v1alpha2/jobset_types.go#L155-L156

### Status and failure handling

- `Completed` when all members complete (Independent and Coupled) or when the
  logical JobSet's success policy is met (Split).
- In Coupled and Split mode, if any member fails, the controller deletes and
  recreates all members, increments `status.restarts`, and stops after the
  template's `failurePolicy.maxRestarts`. Members get `failurePolicy` with
  `maxRestarts: 0`, so the manager controls restarts in one place.
- In Independent mode each member keeps its own failure policy; the
  MultiClusterJobSet is `Failed` only if a member fails for good.

### Deletion

The MultiClusterJobSet has a finalizer. On deletion the controller deletes all
members (found by label) in every cluster, then removes the finalizer. If a
cluster is unreachable, it keeps retrying and reports a condition.

### Interaction with Kueue MultiKueue

MultiKueue copies a JobSet from the manager to one worker and clears
`spec.managedBy` on the copy ([jobset_multikueue_adapter.go#L63-L74]). Member
JobSets of a MultiClusterJobSet are created by the new controller, not by
MultiKueue, so the two paths don't overlap. If a worker runs Kueue, a member
JobSet with a queue name is admitted there like any other JobSet, which can
delay its start; the startup timeout covers that case. Supporting a
`MultiClusterJobSet` as a Kueue workload is a follow-up for the Kueue side.

### Open Questions

1. Option A or B for [Indexes in Split mode](#indexes-in-split-mode), and if A,
   field or annotation.
2. Should `Coupled` stay a separate mode, or be expressed as `Split` with
   whole-JobSet placement once Split is implemented?
3. Should the module import JobSet types from the root module, or from a
   published API module?

### Test Plan

[x] I/we understand the owners of the involved components may require updates to
existing tests to make this code solid enough prior to committing the changes necessary
to implement this enhancement.

#### Unit Tests

- `multicluster/pkg/controller`: member building per mode, placement order,
  coordinator address, status aggregation, restart counting.
- `pkg/controllers` (JobSet): index offsets with the feature gate on and off,
  extending the existing `globalJobIndex` tests.

#### Integration tests

- envtest with one manager and two worker API servers: create, suspend/resume
  ordering, startup timeout, failure and restart, deletion cleanup.

#### E2E tests

- kind: one manager and two worker clusters, ClusterProfiles with kubeconfig
  access. Independent mode with a simple JobSet; Coupled mode checking that
  every pod gets the same coordinator address.

### Graduation Criteria

Alpha:
- Independent and Coupled modes implemented, tested, and documented.
- Separate build, image, manifests and CI jobs.

Beta:
- Split mode with the JobSet index change.
- At least one more networking option, or feedback that MCS is enough.
- Feedback from users running on at least two ClusterProfile providers.

## Implementation History

- 2026-12-16: Discussion in [#1436].
- 2026-12-18: KEP draft opened (provisional).

## Drawbacks

- One more controller and CRD to install, upgrade and secure.
- Cross-cluster training performance depends on the network between clusters,
  which this KEP can't control.

## Alternatives

- **Change the JobSet API to span clusters.** The discussion in [#1436] preferred
  a new API and a separate controller, which keeps the single-cluster API simple.
- **Leave it to Kueue MultiKueue.** MultiKueue places whole workloads in one
  cluster by design ([KEP-693#L75-L77]).
- **One adapter per platform (OCM, Karmada, GKE Fleet).** ClusterProfiles give
  one interface for all of them.
- **Use Volcano HyperJob.** It targets Volcano Jobs, not JobSet.
