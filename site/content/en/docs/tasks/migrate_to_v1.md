---
title: "Migrating to the v1 API"
linktitle: "Migrating to v1"
weight: 40
date: 2026-12-29
description: >
    Moving JobSets from jobset.x-k8s.io/v1alpha2 to jobset.x-k8s.io/v1
no_list: true
---

JobSet serves two API versions: `jobset.x-k8s.io/v1` and `jobset.x-k8s.io/v1alpha2`. Both read
and write the same objects, so a JobSet created through one version can be read and updated
through the other. `v1alpha2` is still the storage version, and the JobSet controller converts
between the two through its conversion webhook.

`kubectl` uses the newest served version, so `kubectl get jobsets` now returns `v1` objects.
Clients that ask for `v1alpha2`, such as controllers built against the `v1alpha2` Go types, keep
working unchanged.

## What changes in v1

| v1alpha2 | v1 |
|---|---|
| `spec.startupPolicy.startupPolicyOrder: InOrder` | Removed. Use `dependsOn` on each ReplicatedJob instead (see below). |
| `spec.failurePolicy.restartStrategy` | `spec.failurePolicy.restartPolicy`, with the same values. |
| `spec.failurePolicy.maxRestarts` | Same field, now defaults to `0` when unset. |
| `spec.replicatedJobs` optional | Required, with at least one entry. |
| `status.replicatedJobsStatus[].succeeded` | `status.replicatedJobsStatus[].complete` |
| Condition type `Completed` and `status.terminalState: Completed` | `Complete` |
| Names without a length limit in the schema | `maxLength` in the schema: 63 for `managedBy`, `network.subdomain`, ReplicatedJob names, `groupName` and every reference to a ReplicatedJob name, and 128 for failure policy rule names. The webhook already enforced these limits. |

Everything else keeps its name and meaning.

### Replacing `startupPolicy: InOrder`

`startupPolicy` was deprecated in favor of `dependsOn`. An `InOrder` JobSet starts each
ReplicatedJob once the previous one is Ready. The closest `dependsOn` setup is every ReplicatedJob
after the first depending on the previous one with `status: Ready`:

```yaml
# v1alpha2
spec:
  startupPolicy:
    startupPolicyOrder: InOrder
  replicatedJobs:
  - name: leader
    ...
  - name: workers
    ...
```

```yaml
# v1
spec:
  replicatedJobs:
  - name: leader
    ...
  - name: workers
    dependsOn:
    - name: leader
      status: Ready
    ...
```

The two are not identical. `InOrder` waits until every earlier ReplicatedJob is Ready, while each
`dependsOn` entry only checks the ReplicatedJob it names. For ReplicatedJobs `a`, `b` and `c`, if
`a` and `b` are Ready and `a` then loses readiness before `c` starts, `InOrder` waits for `a`
again, but the chain starts `c` because `b` is still Ready. To make a ReplicatedJob wait for all
earlier ones, list each of them in its `dependsOn` when you create the JobSet. `dependsOn` can't
be changed on an existing JobSet, so an existing JobSet keeps the chain, and you need to create a
new one to change it. `dependsOn` takes at most 5 entries, so this only works for up to 6
ReplicatedJobs.

When you read an `InOrder` JobSet through `v1`, it is shown with this `dependsOn` chain. If you then
write it back through `v1`, even to change only a label, it is stored as an `AnyOrder` JobSet with
that `dependsOn` chain, and the startup gating changes as described above. The controller also
stops updating the startup conditions: it no longer adds `StartupPolicyInProgress` or
`StartupPolicyCompleted`, and a `StartupPolicyInProgress` condition that is already set stays as it
is, even after every ReplicatedJob has started.

## How to migrate

1. Upgrade JobSet to a release that serves `v1`. See
   [Upgrading to a release that serves v1](/docs/installation/#upgrading-to-a-release-that-serves-v1).
2. Update manifests to `apiVersion: jobset.x-k8s.io/v1` and apply the renames in the table above.
3. Update clients and controllers that use the Go types to `sigs.k8s.io/jobset/api/jobset/v1`, or
   the `v1` clientset in `sigs.k8s.io/jobset/client-go`. Besides the renames, some Go fields are
   now pointers: `ReplicatedJob.Replicas` and `FailurePolicy.MaxRestarts` are `*int32`, and
   `FailurePolicy.RestartPolicy` is a pointer, so `Replicas: 2` becomes `Replicas: ptr.To[int32](2)`
   (`k8s.io/utils/ptr`). In the Python SDK, the `v1` models are `JobsetV1JobSet` and friends, next
   to the existing `JobsetV1alpha2` models.
4. Watch for code that matches on the old names: the `Completed` condition, the `Completed`
   terminal state, and `replicatedJobsStatus[].succeeded`.

You do not need to migrate stored objects. They stay in `v1alpha2` until a later release switches
the storage version to `v1`, and `v1alpha2` keeps being served until then, following the
Kubernetes deprecation policy.
