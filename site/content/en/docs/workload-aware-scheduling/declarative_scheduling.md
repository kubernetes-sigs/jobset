---
title: "Declarative Scheduling"
linkTitle: "Declarative Scheduling"
weight: 5
date: 2026-08-06
description: >
    Configure Workload-Aware Scheduling declaratively through the JobSet spec, with JobSet managing the Workload and PodGroup objects for you
no_list: true
---

JobSet supports a **declarative** integration with Kubernetes Workload-Aware Scheduling: you describe the scheduling behavior you want directly on the JobSet with `spec.scheduling`, and the JobSet controller creates, updates, and deletes the matching `Workload`/`PodGroup` objects for you. You do not need to manage those objects or set `schedulingGroup.podGroupName` on pods yourself.

This page walks through that `spec.scheduling` field using the example manifests in [`site/static/examples/scheduling`](https://github.com/kubernetes-sigs/jobset/tree/main/site/static/examples/scheduling), one use case at a time.

## Prerequisites

This feature is alpha and off by default, gated by two independent switches:

1. **The JobSet controller-manager feature gate** `JobSetWorkloadAwareSchedulingAPI`, enabled via the manager's `Configuration` (the `jobset-manager-config` ConfigMap consumed through `--config`):

   ```yaml
   apiVersion: config.jobset.x-k8s.io/v1alpha1
   kind: Configuration
   featureGates:
     JobSetWorkloadAwareSchedulingAPI: true
   ```

2. **The Kubernetes cluster's own WAS feature gates and runtime-config**, as described in the [general Workload Aware Scheduling prerequisites](/docs/workload-aware-scheduling/):

   - `GenericWorkload`
   - `TopologyAwareWorkloadScheduling` — required for the topology-constrained examples
   - `DRAWorkloadResourceClaims` — required for the shared DRA claim example
   - API server `--runtime-config=scheduling.k8s.io/v1beta1=true`

   JobSet does not require `WorkloadWithJob`: the JobSet controller manages the scheduling objects and injects each pod's scheduling group directly.

   The local and E2E Kind setup uses Kubernetes `v1.37.0` release binaries, which include the required `scheduling.k8s.io` APIs. See [`hack/kind-config-scheduling.yaml`](https://github.com/kubernetes-sigs/jobset/blob/main/hack/kind-config-scheduling.yaml) and [`hack/e2e-scheduling-cluster.sh`](https://github.com/kubernetes-sigs/jobset/blob/main/hack/e2e-scheduling-cluster.sh) for the cluster setup, or run `make kind-cluster-scheduling` to create one locally.

## How It Works

`spec.scheduling` is optional and immutable once a JobSet is created. If it is left unset, nothing changes: no `Workload` or `PodGroup` objects are created, and existing JobSets are unaffected. Setting it — even to an empty `{}` when startup is not sequenced — tells the controller to compile exactly one `Workload`, owned by the JobSet, containing one or more `PodGroupTemplates`, and to keep matching `PodGroup` objects in sync with it.

`spec.scheduling` supports two mutually exclusive models — a JobSet must use exactly one, since composite Gang-of-Gangs PodGroup hierarchies linking a parent PodGroup to leaf PodGroups aren't implemented in alpha:

- **`schedulingPolicy`**, **`schedulingConstraints`**, and **`disruptionMode`** at the top level of `spec.scheduling` configure a single PodGroup covering the whole JobSet. Leave `replicatedJobs` unset when using this model. Top-level scheduling, including an empty `scheduling: {}`, cannot be combined with sequenced startup (`dependsOn` or `InOrder`); use `replicatedJobs` instead.
- **`replicatedJobs`** lets you target one or more `ReplicatedJobs` by name with their own leaf-level policy, producing one `PodGroup` per policy entry. Every `ReplicatedJob` in the JobSet must be targeted by exactly one entry, since there's no top-level policy for an untargeted `ReplicatedJob` to fall back to. Leave the top-level `schedulingPolicy`, `schedulingConstraints`, and `disruptionMode` unset when using this model.
- **`job`** nested inside a `replicatedJobs` entry goes one level deeper still, giving each Job *replica* of a `ReplicatedJob` its own `PodGroup` ("gang-of-gangs").

Child Jobs are annotated with `scheduling.k8s.io/workload-name` and `scheduling.k8s.io/group-template-name` so you can trace which `Workload` and `PodGroupTemplate` each Job belongs to.

## Use Case: Whole-JobSet Gang Scheduling

The most common pattern: every pod across every `ReplicatedJob` must be schedulable before any of them are admitted. Set a top-level `gang` policy and no `replicatedJobs` — the controller creates a single `PodGroup` sized to every pod in the JobSet.

{{< include file="/examples/scheduling/gang-scheduling.yaml" lang="yaml" >}}

A single-`ReplicatedJob` variant of the same idea:

{{< include file="/examples/scheduling/single-gang.yaml" lang="yaml" >}}

```bash
kubectl get workloads,podgroups,jobs -n default
kubectl describe workload -n default -l jobset.sigs.k8s.io/jobset-name=gang-training
```

## Use Case: No Scheduling (Backward Compatibility)

Existing JobSets that don't set `spec.scheduling` must keep working exactly as before: no `Workload`, no `PodGroup`, no scheduling annotations on child Jobs.

{{< include file="/examples/scheduling/no-scheduling-baseline.yaml" lang="yaml" >}}

```bash
kubectl get workloads -n default   # should not list no-sched-baseline
kubectl get podgroups -n default   # should not list no-sched-baseline
```

## Use Case: Independent PodGroups per ReplicatedJob

Sometimes different `ReplicatedJobs` should be scheduled independently of one another rather than as one giant gang — for example, a driver that can start on its own while workers are gang-scheduled among themselves. Give each `ReplicatedJob` its own entry in `replicatedJobs`, and each gets its own `PodGroup`, sized from its own parallelism × replicas.

{{< include file="/examples/scheduling/per-rj-independent.yaml" lang="yaml" >}}

```bash
kubectl get podgroups -n default -o custom-columns=NAME:.metadata.name,MINCOUNT:.spec.schedulingPolicy.gang.minCount
```

## Use Case: One Shared PodGroup Across Multiple ReplicatedJobs

The opposite grouping: multiple `ReplicatedJobs` that must be admitted together as a single gang. List them all in one `targetReplicatedJobs` entry, and the controller creates one `PodGroup` whose `minCount` is the sum of both `ReplicatedJobs'` pod counts.

{{< include file="/examples/scheduling/per-rj-grouped.yaml" lang="yaml" >}}

```bash
kubectl get podgroups -n default -l jobset.sigs.k8s.io/jobset-name=per-rj-grouped -o jsonpath='{.items[0].spec.schedulingPolicy.gang.minCount}{"\n"}'
```

## Use Case: Gang-of-Gangs — Independent PodGroup per Job Replica

`job` goes one level finer than `replicatedJobs`: instead of one `PodGroup` covering every replica of a `ReplicatedJob`, each Job replica gets its **own** `PodGroup`, sized to just that Job's own parallelism. This suits workloads where each replica is an independently-schedulable gang, such as per-replica launcher/worker sets.

{{< include file="/examples/scheduling/per-ij-job-independent.yaml" lang="yaml" >}}

```bash
kubectl get workloads,podgroups,jobs -n default
```

## Use Case: Topology-Aware Placement

Combine gang scheduling with `schedulingConstraints.topology` to require that all pods in a gang land in the same topology domain — for example, co-locating pods on the same rack for RDMA-sensitive training, or coordinating placement across TPU slices. `topology-constrained.yaml` below uses `replicatedJobs` to give the driver an independent `basic` policy while workers get a `gang` policy with the rack constraint — every `ReplicatedJob` is targeted by its own entry since no top-level `schedulingPolicy` is set.

{{< include file="/examples/scheduling/topology-constrained.yaml" lang="yaml" >}}

{{< include file="/examples/scheduling/tpu-topology-gang.yaml" lang="yaml" >}}

Both examples require the `TopologyAwareWorkloadScheduling` feature gate; without it the API server silently drops the constraint on write, so topology-aware placement is not enforced. The controller ignores absent, server-dropped constraints when checking for drift, avoiding a reconcile loop.

```bash
kubectl get podgroups -n default -l jobset.sigs.k8s.io/jobset-name=topo-training -o yaml
```

## Exclusive Placement and Gang Scheduling

The [`alpha.jobset.sigs.k8s.io/exclusive-topology`](/docs/concepts/#exclusive-job-to-topology-placement) annotation is not supported together with `spec.scheduling`, and JobSet rejects the combination at admission. For example, with the default placement strategy and a Gang policy the Job would never start: follower pods are admitted only after the leader pod is scheduled, while the gang does not schedule the leader until the followers exist.

To keep each Job's pods in one topology domain under a gang, set `schedulingConstraints.topology` under a `job` entry (see the Gang-of-Gangs use case above). This requires the `TopologyAwareWorkloadScheduling` feature gate. It keeps each gang inside one domain, but unlike exclusive placement it does not keep other Jobs out of that domain.

## Use Case: Sequenced Startup

When `ReplicatedJobs` use `dependsOn` (or an `InOrder` `StartupPolicy`) to create Jobs sequentially, not all pods exist at the same time — so a single JobSet-wide gang could never be satisfied. Top-level scheduling, including an empty `scheduling: {}`, is therefore rejected at admission. Configure Gang policies under `spec.scheduling.replicatedJobs`, targeting each `ReplicatedJob` separately, and leave the top-level scheduling fields unset. This creates independent PodGroups whose `minCount` values are computed from their own `ReplicatedJobs`.

{{< include file="/examples/scheduling/sequenced-startup-gang.yaml" lang="yaml" >}}

```bash
kubectl get jobs -n default   # worker's Job appears only after leader is Ready
```

## Use Case: Suspend and Resume

Suspending a JobSet (`spec.suspend: true`) shouldn't hold a scheduling reservation for pods that don't exist. While suspended, the controller deletes the `Workload`/`PodGroup`; resuming recreates them under the same names.

{{< include file="/examples/scheduling/suspend-resume.yaml" lang="yaml" >}}

```bash
kubectl patch jobset gang-suspend -n default --type=merge -p '{"spec":{"suspend":true}}'
kubectl get workloads,podgroups -n default   # gone
kubectl patch jobset gang-suspend -n default --type=merge -p '{"spec":{"suspend":false}}'
kubectl get workloads,podgroups -n default   # recreated
```

## Use Case: Elastic Scaling

For an [ElasticJobSet](/docs/tasks/), scaling a `ReplicatedJob`'s parallelism/completions patches the corresponding `PodGroup`'s `Gang.minCount` in place rather than deleting and recreating the `Workload`.

{{< include file="/examples/scheduling/elastic-gang.yaml" lang="yaml" >}}

{{< include file="/examples/scheduling/elastic-gang-scale-patch.yaml" lang="yaml" >}}

The generated leaf `Gang.minCount` field is required. Rather than persisting a derived value in the immutable `spec.scheduling`, the controller computes it from the live represented pod count whenever it compiles the scheduling objects. It recomputes that value on every reconcile and patches the `Workload`/`PodGroup` in place when scaling changes it. An explicit non-zero `minCount` under `replicatedJobs[].job.schedulingPolicy.gang` remains a user-selected fixed quorum instead.

Because `spec.scheduling` is immutable, scale by patching only `spec.replicatedJobs` rather than re-applying a JobSet whose `spec.scheduling` differs even incidentally (e.g. a missing field) from what's already stored — that fails with `spec.scheduling: Invalid value: Value is immutable`, since the API server can't tell that the rest of `spec.scheduling` was meant to stay the same.

```bash
kubectl get podgroups -n default -l jobset.sigs.k8s.io/jobset-name=gang-elastic -o jsonpath='{.items[0].spec.schedulingPolicy.gang.minCount}{"\n"}'
# after applying elastic-gang-scale-patch.yaml, or an equivalent patch to
# spec.replicatedJobs, this reflects the new pod count (2 -> 4)
```

## Use Case: Shared DRA Resource Claims

`replicatedJobs[].job.resourceClaims` attaches a PodGroup-level DRA `ResourceClaimTemplate` reference to each Job replica's PodGroup, so all pods in that Job share a single allocated claim (for example, an NVLink/IMEX channel) instead of each pod claiming its own device.

{{< include file="/examples/scheduling/dra-resource-claims.yaml" lang="yaml" >}}

This requires the `DRAWorkloadResourceClaims` feature gate and a real DRA driver/`DeviceClass` to fully allocate; without one, the PodGroup-to-claim wiring can still be verified directly even if the pods stay `Pending`.

```bash
kubectl get podgroups -n default -l jobset.sigs.k8s.io/jobset-name=dra-shared-claim -o jsonpath='{.items[0].spec.resourceClaims}{"\n"}'
```

## Use Case: Preemption

`disruptionMode: {all: {}}` (set on several examples above, such as `gang-scheduling.yaml`) tells the scheduler to preempt the entire gang together rather than individual pods, so a higher-priority JobSet doesn't leave a lower-priority one half-evicted. Pair it with a `PriorityClass` on the pod template.

