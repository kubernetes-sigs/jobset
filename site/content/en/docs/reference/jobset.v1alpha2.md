---
title: JobSet API
content_type: tool-reference
package: jobset.x-k8s.io/v1alpha2
auto_generated: true
description: Generated API reference documentation for jobset.x-k8s.io/v1alpha2.
---


## Resource Types 


- [JobSet](#jobset-x-k8s-io-v1alpha2-JobSet)
  

## `JobSet`     {#jobset-x-k8s-io-v1alpha2-JobSet}
    

**Appears in:**



<p>JobSet is the Schema for the jobsets API</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
<tr><td><code>apiVersion</code><br/>string</td><td><code>jobset.x-k8s.io/v1alpha2</code></td></tr>
<tr><td><code>kind</code><br/>string</td><td><code>JobSet</code></td></tr>
    
  
<tr><td><code>spec</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-JobSetSpec"><code>JobSetSpec</code></a>
</td>
<td>
   <p>spec is the specification for jobset</p>
</td>
</tr>
<tr><td><code>status</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-JobSetStatus"><code>JobSetStatus</code></a>
</td>
<td>
   <p>status is the status of the jobset</p>
</td>
</tr>
</tbody>
</table>

## `Coordinator`     {#jobset-x-k8s-io-v1alpha2-Coordinator}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)


<p>Coordinator defines which pod can be marked as the coordinator for the JobSet workload.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>replicatedJob</code> <B>[Required]</B><br/>
<code>string</code>
</td>
<td>
   <p>replicatedJob is the name of the ReplicatedJob which contains
the coordinator pod.</p>
</td>
</tr>
<tr><td><code>jobIndex</code> <B>[Required]</B><br/>
<code>int</code>
</td>
<td>
   <p>jobIndex is the index of Job which contains the coordinator pod
(i.e., for a ReplicatedJob with N replicas, there are Job indexes 0 to N-1).</p>
</td>
</tr>
<tr><td><code>podIndex</code> <B>[Required]</B><br/>
<code>int</code>
</td>
<td>
   <p>podIndex is the Job completion index of the coordinator pod.</p>
</td>
</tr>
</tbody>
</table>

## `DependsOn`     {#jobset-x-k8s-io-v1alpha2-DependsOn}
    

**Appears in:**

- [ReplicatedJob](#jobset-x-k8s-io-v1alpha2-ReplicatedJob)


<p>DependsOn defines the dependency on the previous ReplicatedJob status.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>name</code> <B>[Required]</B><br/>
<code>string</code>
</td>
<td>
   <p>name of the previous ReplicatedJob.</p>
</td>
</tr>
<tr><td><code>status</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-DependsOnStatus"><code>DependsOnStatus</code></a>
</td>
<td>
   <p>status defines the condition for the ReplicatedJob. Only Ready or Complete status can be set.</p>
</td>
</tr>
</tbody>
</table>

## `DependsOnStatus`     {#jobset-x-k8s-io-v1alpha2-DependsOnStatus}
    
(Alias of `string`)

**Appears in:**

- [DependsOn](#jobset-x-k8s-io-v1alpha2-DependsOn)





## `FailurePolicy`     {#jobset-x-k8s-io-v1alpha2-FailurePolicy}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)



<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>maxRestarts</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>maxRestarts defines the limit on the number of JobSet restarts.
If the restart strategy &quot;InPlaceRestart&quot; is used, this field
also defines the limit on the number of container restarts of
any child container. This is required to handle the edge case
in which a container keeps failing too fast to complete a JobSet
restart.</p>
</td>
</tr>
<tr><td><code>restartStrategy</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-JobSetRestartStrategy"><code>JobSetRestartStrategy</code></a>
</td>
<td>
   <p>restartStrategy defines the strategy to use when restarting the JobSet.
Defaults to Recreate.</p>
</td>
</tr>
<tr><td><code>rules</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-FailurePolicyRule"><code>[]FailurePolicyRule</code></a>
</td>
<td>
   <p>rules is a list of failure policy rules for this JobSet.
For a given Job failure, the rules will be evaluated in order,
and only the first matching rule will be executed.
If no matching rule is found, the RestartJobSet action is applied.</p>
</td>
</tr>
</tbody>
</table>

## `FailurePolicyAction`     {#jobset-x-k8s-io-v1alpha2-FailurePolicyAction}
    
(Alias of `string`)

**Appears in:**

- [FailurePolicyRule](#jobset-x-k8s-io-v1alpha2-FailurePolicyRule)


<p>FailurePolicyAction defines the action the JobSet controller will take for
a given FailurePolicyRule.</p>




## `FailurePolicyRule`     {#jobset-x-k8s-io-v1alpha2-FailurePolicyRule}
    

**Appears in:**

- [FailurePolicy](#jobset-x-k8s-io-v1alpha2-FailurePolicy)


<p>FailurePolicyRule defines a FailurePolicyAction to be executed if a child job
fails due to a reason listed in OnJobFailureReasons and a message pattern
listed in OnJobFailureMessagePatterns. The rule must match both the job
failure reason and the job failure message. The rules are evaluated in
order and the first matching rule is executed.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>name</code> <B>[Required]</B><br/>
<code>string</code>
</td>
<td>
   <p>name of the failure policy rule.
The name is defaulted to 'failurePolicyRuleN' where N is the index of the failure policy rule.
The name must match the regular expression <code>^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$</code>.</p>
</td>
</tr>
<tr><td><code>action</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-FailurePolicyAction"><code>FailurePolicyAction</code></a>
</td>
<td>
   <p>action to take if the rule is matched.
Valid values are FailJobSet, RestartJobSet, RestartJobSetAndIgnoreMaxRestarts, RestartJob, RestartJobAndIgnoreMaxRestarts.</p>
</td>
</tr>
<tr><td><code>onJobFailureReasons</code> <B>[Required]</B><br/>
<code>[]string</code>
</td>
<td>
   <p>onJobFailureReasons is a list of job failures reasons.
The requirement is satisfied
if at least one reason matches the list. An empty list matches any job
failure reason.</p>
</td>
</tr>
<tr><td><code>onJobFailureMessagePatterns</code> <B>[Required]</B><br/>
<code>[]string</code>
</td>
<td>
   <p>onJobFailureMessagePatterns is a requirement on the job failure messages.
The requirement is satisfied
if at least one pattern (regex) matches the job failure message. An
empty list matches any job failure message.
The syntax of the regular expressions accepted is the same general
syntax used by Perl, Python, and other languages. More precisely, it is
the syntax accepted by RE2 and described at https://golang.org/s/re2syntax,
except for \C. For an overview of the syntax, see
https://pkg.go.dev/regexp/syntax.</p>
</td>
</tr>
<tr><td><code>targetReplicatedJobs</code><br/>
<code>[]string</code>
</td>
<td>
   <p>targetReplicatedJobs are the names of the replicated jobs the operator applies to.
An empty list will apply to all replicatedJobs.</p>
</td>
</tr>
</tbody>
</table>

## `JobScheduling`     {#jobset-x-k8s-io-v1alpha2-JobScheduling}
    

**Appears in:**

- [ReplicatedJobScheduling](#jobset-x-k8s-io-v1alpha2-ReplicatedJobScheduling)


<p>JobScheduling defines scheduling configuration applied at the individual
Job (ReplicatedJob replica) level, enabling each replica to be scheduled as its
own independent gang. This is part of the Gang-of-Gangs model: the JobSet
controller compiles one PodGroupTemplate/PodGroup per Job (replica) of the
targeted ReplicatedJob, sized to that Job's own parallelism, rather than one
PodGroup shared across all of the ReplicatedJob's replicas.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>schedulingPolicy</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadPodGroupSchedulingPolicy</code>
</td>
<td>
   <p>schedulingPolicy defines the scheduling policy (basic or gang) applied to each
replica of the targeted ReplicatedJobs.</p>
</td>
</tr>
<tr><td><code>schedulingConstraints</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadPodGroupSchedulingConstraints</code>
</td>
<td>
   <p>schedulingConstraints defines topology constraints applied to each replica of
the targeted ReplicatedJobs.</p>
</td>
</tr>
<tr><td><code>disruptionMode</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadPodGroupDisruptionMode</code>
</td>
<td>
   <p>disruptionMode defines how pods within a single replica can be disrupted.</p>
</td>
</tr>
<tr><td><code>resourceClaims</code><br/>
<code>[]k8s.io/api/scheduling/v1alpha3.WorkloadPodGroupResourceClaim</code>
</td>
<td>
   <p>resourceClaims defines claims shared by all pods in each Job's PodGroup.</p>
</td>
</tr>
</tbody>
</table>

## `JobSetRestartStrategy`     {#jobset-x-k8s-io-v1alpha2-JobSetRestartStrategy}
    
(Alias of `string`)

**Appears in:**

- [FailurePolicy](#jobset-x-k8s-io-v1alpha2-FailurePolicy)





## `JobSetScheduling`     {#jobset-x-k8s-io-v1alpha2-JobSetScheduling}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)


<p>JobSetScheduling defines the Workload-Aware Scheduling configuration for a JobSet.
With the JobSetGangOfGangs feature gate disabled (alpha default), a JobSet must
configure scheduling using exactly one of two mutually exclusive models:</p>
<ul>
<li>the top-level (composite) model: set schedulingPolicy,
schedulingConstraints, and/or disruptionMode to configure a single PodGroup
covering the whole JobSet, and leave replicatedJobs unset.</li>
<li>the per-ReplicatedJob (composite) model: set replicatedJobs and leave
schedulingPolicy, schedulingConstraints, and disruptionMode unset at the top
level. Every ReplicatedJob must then be targeted by exactly one
replicatedJobs entry, since there is no top-level policy for an
untargeted ReplicatedJob to fall back to.</li>
</ul>
<p>Sequenced startup (DependsOn or an InOrder StartupPolicy) creates Jobs
sequentially, so a single top-level PodGroup could never reach its minCount. A
JobSet using sequenced startup must therefore use the per-ReplicatedJob model;
top-level scheduling (including the defaulted top-level gang) is rejected with
sequenced startup.</p>
<p>With JobSetGangOfGangs enabled, every JobSet that sets spec.scheduling compiles
into one CompositePodGroup tree: a root CompositePodGroup from the top-level
fields, one CompositePodGroup per replicatedJobs entry plus one per
ReplicatedJob no entry targets, and beneath them one leaf PodGroup per
ReplicatedJob, or per Job when the entry sets job. The two models may then be
combined, and untargeted ReplicatedJobs are allowed.
Because CEL cannot read feature gates, these gate-aware rules are enforced in
the validating webhook (validateScheduling) rather than as type-level CEL rules.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>schedulingPolicy</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadCompositePodGroupSchedulingPolicy</code>
</td>
<td>
   <p>schedulingPolicy defines the composite-level scheduling policy for the entire JobSet.
Defaults to Gang when spec.scheduling is set but schedulingPolicy is nil and
replicatedJobs is not set.
Top-level scheduling, including this defaulted top-level gang, is forbidden with
sequenced startup (DependsOn or an InOrder StartupPolicy), since a single PodGroup
spanning the whole JobSet could never reach its minCount while Jobs are created
sequentially. Configure Gang policies under replicatedJobs instead in that case.
Mutually exclusive with replicatedJobs unless JobSetGangOfGangs is enabled:
see the type-level comment. With JobSetGangOfGangs enabled it configures the
root CompositePodGroup and, when nil, defaults to Basic if only replicatedJobs
is set and to Gang otherwise.
gang.minGroupCount requires JobSetGangOfGangs and cannot exceed the number of
groups under the root; it is otherwise rejected by the validating webhook.</p>
</td>
</tr>
<tr><td><code>schedulingConstraints</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadCompositePodGroupSchedulingConstraints</code>
</td>
<td>
   <p>schedulingConstraints defines composite-level topology constraints for the entire JobSet.
Mutually exclusive with replicatedJobs unless JobSetGangOfGangs is enabled:
see the type-level comment.</p>
</td>
</tr>
<tr><td><code>disruptionMode</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadCompositePodGroupDisruptionMode</code>
</td>
<td>
   <p>disruptionMode defines how the entire composite group can be disrupted.
Mutually exclusive with replicatedJobs unless JobSetGangOfGangs is enabled:
see the type-level comment.</p>
</td>
</tr>
<tr><td><code>replicatedJobs</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-ReplicatedJobScheduling"><code>[]ReplicatedJobScheduling</code></a>
</td>
<td>
   <p>replicatedJobs specifies per-ReplicatedJob composite-level scheduling overrides.
Each entry targets one or more named ReplicatedJobs. With JobSetGangOfGangs
disabled, mutually exclusive with the top-level schedulingPolicy,
schedulingConstraints, and disruptionMode fields, and every ReplicatedJob in the
JobSet must be targeted by exactly one entry: see the type-level comment. With
JobSetGangOfGangs enabled, may be combined with the top-level fields, and
each untargeted ReplicatedJob forms its own group under the root.
The list is limited to a maximum of 8 entries, since each entry compiles into
at least one PodGroupTemplate and the Workload API allows at most 8 templates.</p>
</td>
</tr>
</tbody>
</table>

## `JobSetSpec`     {#jobset-x-k8s-io-v1alpha2-JobSetSpec}
    

**Appears in:**

- [JobSet](#jobset-x-k8s-io-v1alpha2-JobSet)


<p>JobSetSpec defines the desired state of JobSet</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>replicatedJobs</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-ReplicatedJob"><code>[]ReplicatedJob</code></a>
</td>
<td>
   <p>replicatedJobs is the group of jobs that will form the set.</p>
</td>
</tr>
<tr><td><code>network</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-Network"><code>Network</code></a>
</td>
<td>
   <p>network defines the networking options for the jobset.</p>
</td>
</tr>
<tr><td><code>successPolicy</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-SuccessPolicy"><code>SuccessPolicy</code></a>
</td>
<td>
   <p>successPolicy configures when to declare the JobSet as
succeeded.
The JobSet is always declared succeeded if all jobs in the set
finished with status complete.</p>
</td>
</tr>
<tr><td><code>failurePolicy</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-FailurePolicy"><code>FailurePolicy</code></a>
</td>
<td>
   <p>failurePolicy configures when to declare the JobSet as
failed.
The JobSet is always declared failed if any job in the set
finished with status failed.</p>
</td>
</tr>
<tr><td><code>startupPolicy</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-StartupPolicy"><code>StartupPolicy</code></a>
</td>
<td>
   <p>startupPolicy configures in what order jobs must be started
Deprecated: StartupPolicy is deprecated, please use the DependsOn API.</p>
</td>
</tr>
<tr><td><code>suspend</code> <B>[Required]</B><br/>
<code>bool</code>
</td>
<td>
   <p>suspend suspends all running child Jobs when set to true.</p>
</td>
</tr>
<tr><td><code>coordinator</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-Coordinator"><code>Coordinator</code></a>
</td>
<td>
   <p>coordinator can be used to assign a specific pod as the coordinator for
the JobSet. If defined, an annotation will be added to all Jobs and pods with
coordinator pod, which contains the stable network endpoint where the
coordinator pod can be reached.
jobset.sigs.k8s.io/coordinator=<!-- raw HTML omitted -->.<!-- raw HTML omitted --></p>
</td>
</tr>
<tr><td><code>managedBy</code><br/>
<code>string</code>
</td>
<td>
   <p>managedBy is used to indicate the controller or entity that manages a JobSet.
The built-in JobSet controller reconciles JobSets which don't have this
field at all or the field value is the reserved string
<code>jobset.sigs.k8s.io/jobset-controller</code>, but skips reconciling JobSets
with a custom value for this field. Note that ttlSecondsAfterFinished
cleanup still applies to externally managed JobSets once the managing
controller has recorded a terminal condition.</p>
<p>The value must be a valid domain-prefixed path (e.g. acme.io/foo) -
all characters before the first &quot;/&quot; must be a valid subdomain as defined
by RFC 1123. All characters trailing the first &quot;/&quot; must be valid HTTP Path
characters as defined by RFC 3986. The value cannot exceed 63 characters.
The field is immutable.</p>
</td>
</tr>
<tr><td><code>ttlSecondsAfterFinished</code><br/>
<code>int32</code>
</td>
<td>
   <p>ttlSecondsAfterFinished limits the lifetime of a JobSet that has finished
execution (either Complete or Failed). If this field is set,
TTLSecondsAfterFinished after the JobSet finishes, it is eligible to be
automatically deleted. When the JobSet is being deleted, its lifecycle
guarantees (e.g. finalizers) will be honored. If this field is unset,
the JobSet won't be automatically deleted. If this field is set to zero,
the JobSet becomes eligible to be deleted immediately after it finishes.
For JobSets that set managedBy to an external controller, TTL cleanup
becomes eligible only after that controller records a terminal
(Completed or Failed) condition.</p>
</td>
</tr>
<tr><td><code>activeDeadlineSeconds</code><br/>
<code>int64</code>
</td>
<td>
   <p>activeDeadlineSeconds is the maximum duration in seconds, relative to
status.startTime, that the JobSet may be continuously active before the
JobSet controller marks it Failed and deletes its active Jobs.</p>
<p>The timer does not accrue while the JobSet is suspended: startTime is
cleared on suspend and reset when the JobSet resumes. The value must be a
positive integer. The field is mutable: operators may raise or lower the
deadline on a running JobSet, matching batch/v1.Job. The controller
recomputes the remaining time from status.startTime on the next reconcile,
so no timer state is reset on update.</p>
</td>
</tr>
<tr><td><code>volumeClaimPolicies</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-VolumeClaimPolicy"><code>[]VolumeClaimPolicy</code></a>
</td>
<td>
   <p>volumeClaimPolicies is a list of policies for persistent volume claims that pods are allowed
to reference. JobSet controller automatically adds the required volume claims to the
pod template. Every claim in this list must have at least one matching (by name)
volumeMount in one container in the template.</p>
</td>
</tr>
<tr><td><code>scheduling</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-JobSetScheduling"><code>JobSetScheduling</code></a>
</td>
<td>
   <p>scheduling defines the Workload-Aware Scheduling configuration for this JobSet.
When nil, no scheduling objects are created and behavior is unchanged.
When set (even to {}), the controller compiles a Workload resource
(containing PodGroupTemplates) and materializes the corresponding
PodGroup objects for the scheduler.
Requires the JobSetWorkloadAwareSchedulingAPI feature gate.</p>
</td>
</tr>
</tbody>
</table>

## `JobSetStatus`     {#jobset-x-k8s-io-v1alpha2-JobSetStatus}
    

**Appears in:**

- [JobSet](#jobset-x-k8s-io-v1alpha2-JobSet)


<p>JobSetStatus defines the observed state of JobSet</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>conditions</code><br/>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#condition-v1-meta"><code>[]k8s.io/apimachinery/pkg/apis/meta/v1.Condition</code></a>
</td>
<td>
   <p>conditions track status</p>
</td>
</tr>
<tr><td><code>startTime</code><br/>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#time-v1-meta"><code>k8s.io/apimachinery/pkg/apis/meta/v1.Time</code></a>
</td>
<td>
   <p>startTime is the timestamp from which activeDeadlineSeconds is measured, and
also serves as the JobSet's active-start time. It is set when the JobSet
first becomes active (unsuspended), cleared when the JobSet is suspended, and
reset to the current time when the JobSet resumes, matching
batch/v1.Job.status.startTime. It is maintained only while the
JobSetActiveDeadlineSeconds feature gate is enabled (and cleared while the
gate is off), independent of whether activeDeadlineSeconds is set.</p>
</td>
</tr>
<tr><td><code>restarts</code><br/>
<code>int32</code>
</td>
<td>
   <p>restarts tracks the number of times the JobSet has been globally restarted.
That is, restarts is the number of times the restart action RestartJobSet or RestartJobSetAndIgnoreMaxRestarts have been executed and led to the recreation of all Jobs.</p>
</td>
</tr>
<tr><td><code>restartsCountTowardsMax</code><br/>
<code>int32</code>
</td>
<td>
   <p>restartsCountTowardsMax tracks the number of times the JobSet has been globally restarted that counts towards the maximum allowed number of restarts.
That is, restartsCountTowardsMax is the number of times the restart action RestartJobSet has been executed and led to the recreation of all Jobs.</p>
</td>
</tr>
<tr><td><code>executionAttempts</code><br/>
<code>int32</code>
</td>
<td>
   <p>executionAttempts tracks the number of execution lifecycles of the JobSet.
A value of nil indicates the JobSet has not yet executed (e.g. created suspended).
A value of 0 indicates the initial execution attempt, and values &gt; 0 indicate
subsequent execution attempts triggered by failure policy restarts or suspend/resume cycles.</p>
</td>
</tr>
<tr><td><code>terminalState</code><br/>
<code>string</code>
</td>
<td>
   <p>terminalState tracks the state of the JobSet when it finishes execution.
It can be either Completed or Failed. Otherwise, it is empty by default.</p>
</td>
</tr>
<tr><td><code>replicatedJobsStatus</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-ReplicatedJobStatus"><code>[]ReplicatedJobStatus</code></a>
</td>
<td>
   <p>replicatedJobsStatus tracks the number of JobsReady for each replicatedJob.</p>
</td>
</tr>
<tr><td><code>previousInPlaceRestartAttempt</code><br/>
<code>int32</code>
</td>
<td>
   <p>previousInPlaceRestartAttempt tracks the previous in-place restart attempt
of the JobSet. It is read by the agent. If the in-place restart
attempt of the Pod is smaller than or equal to previousInPlaceRestartAttempt,
the agent should restart its Pod in-place.</p>
</td>
</tr>
<tr><td><code>currentInPlaceRestartAttempt</code><br/>
<code>int32</code>
</td>
<td>
   <p>currentInPlaceRestartAttempt tracks the current in-place restart attempt
of the JobSet. It is read by the agent. If the in-place restart
attempt of the Pod is equal to currentInPlaceRestartAttempt, the agent
should lift its barrier to allow the worker container to
start running.</p>
</td>
</tr>
</tbody>
</table>

## `Network`     {#jobset-x-k8s-io-v1alpha2-Network}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)



<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>enableDNSHostnames</code><br/>
<code>bool</code>
</td>
<td>
   <p>enableDNSHostnames allows pods to be reached via their hostnames.
Pods will be reachable using the fully qualified pod hostname:
&lt;jobSet.name&gt;-&lt;spec.replicatedJob.name&gt;-<!-- raw HTML omitted -->-<!-- raw HTML omitted -->.<!-- raw HTML omitted --></p>
</td>
</tr>
<tr><td><code>subdomain</code><br/>
<code>string</code>
</td>
<td>
   <p>subdomain is an explicit choice for a network subdomain name
When set, any replicated job in the set is added to this network.
Defaults to &lt;jobSet.name&gt; if not set.</p>
</td>
</tr>
<tr><td><code>publishNotReadyAddresses</code><br/>
<code>bool</code>
</td>
<td>
   <p>publishNotReadyAddresses indicates if DNS records of pods should be published before the pods are ready.
Defaults to True.</p>
</td>
</tr>
</tbody>
</table>

## `Operator`     {#jobset-x-k8s-io-v1alpha2-Operator}
    
(Alias of `string`)

**Appears in:**

- [SuccessPolicy](#jobset-x-k8s-io-v1alpha2-SuccessPolicy)


<p>Operator defines the target of a SuccessPolicy or FailurePolicy.</p>




## `ReplicatedJob`     {#jobset-x-k8s-io-v1alpha2-ReplicatedJob}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)



<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>name</code> <B>[Required]</B><br/>
<code>string</code>
</td>
<td>
   <p>name is the name of the entry and will be used as a suffix
for the Job name.</p>
</td>
</tr>
<tr><td><code>groupName</code> <B>[Required]</B><br/>
<code>string</code>
</td>
<td>
   <p>groupName defines the name of the group this ReplicatedJob belongs to. Defaults to &quot;default&quot;</p>
</td>
</tr>
<tr><td><code>template</code> <B>[Required]</B><br/>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#jobtemplatespec-v1-batch"><code>k8s.io/api/batch/v1.JobTemplateSpec</code></a>
</td>
<td>
   <p>template defines the template of the Job that will be created.</p>
</td>
</tr>
<tr><td><code>replicas</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>replicas is the number of jobs that will be created from this ReplicatedJob's template.
Jobs names will be in the format: &lt;jobSet.name&gt;-&lt;spec.replicatedJob.name&gt;-<!-- raw HTML omitted --></p>
</td>
</tr>
<tr><td><code>dependsOn</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-DependsOn"><code>[]DependsOn</code></a>
</td>
<td>
   <p>dependsOn is an optional list that specifies the preceding ReplicatedJobs upon which
the current ReplicatedJob depends. If specified, the ReplicatedJob will be created
only after the referenced ReplicatedJobs reach their desired state.
The Order of ReplicatedJobs is defined by their enumeration in the slice.
Note, that the first ReplicatedJob in the slice cannot use the DependsOn API.
Currently, only a single item is supported in the DependsOn list.
If JobSet is suspended the all active ReplicatedJobs will be suspended. When JobSet is
resumed the Job sequence starts again.
This API is mutually exclusive with the StartupPolicy API.</p>
</td>
</tr>
</tbody>
</table>

## `ReplicatedJobScheduling`     {#jobset-x-k8s-io-v1alpha2-ReplicatedJobScheduling}
    

**Appears in:**

- [JobSetScheduling](#jobset-x-k8s-io-v1alpha2-JobSetScheduling)


<p>ReplicatedJobScheduling targets one or more named ReplicatedJobs with
composite-level scheduling configuration.</p>
<p>When job is set, schedulingPolicy, schedulingConstraints, and disruptionMode
cannot be set unless the JobSetGangOfGangs feature gate is enabled. Because
CEL cannot read feature gates, that rule is enforced in the validating
webhook; only the gate-independent single-target rule is a CEL rule here.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>targetReplicatedJobs</code> <B>[Required]</B><br/>
<code>[]string</code>
</td>
<td>
   <p>targetReplicatedJobs is the list of ReplicatedJob names this policy applies to.
When more than one name is listed, the targeted ReplicatedJobs share a single
PodGroup, or, with JobSetGangOfGangs enabled, each gets its own PodGroup under
the entry's CompositePodGroup (at most 8 targets then).
Every name must be unique across all replicatedJobs entries.
The list is limited to a maximum of 50 jobs
and the length of each replicatedJobName can not exceed 256 characters.</p>
</td>
</tr>
<tr><td><code>schedulingPolicy</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadCompositePodGroupSchedulingPolicy</code>
</td>
<td>
   <p>schedulingPolicy defines the composite-level scheduling policy (basic or gang) for
jobs created by the targeted ReplicatedJobs.
Defaults to Gang when not specified.
gang.minGroupCount requires JobSetGangOfGangs and counts the entry's children:
one per targeted ReplicatedJob, or one per Job replica when job is set. It
cannot exceed that number. When unset, it defaults to the targeted
ReplicatedJobs that no other target of the entry defers through DependsOn or
an InOrder StartupPolicy, or to the replicas when job is set.</p>
</td>
</tr>
<tr><td><code>schedulingConstraints</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadCompositePodGroupSchedulingConstraints</code>
</td>
<td>
   <p>schedulingConstraints defines composite-level topology constraints for the targeted
ReplicatedJobs' pods.</p>
</td>
</tr>
<tr><td><code>disruptionMode</code><br/>
<code>k8s.io/api/scheduling/v1alpha3.WorkloadCompositePodGroupDisruptionMode</code>
</td>
<td>
   <p>disruptionMode defines how pods within the targeted ReplicatedJobs can be disrupted.</p>
</td>
</tr>
<tr><td><code>job</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-JobScheduling"><code>JobScheduling</code></a>
</td>
<td>
   <p>job defines job-level (replica-level) scheduling configuration,
where each replica of the targeted ReplicatedJobs forms its own independent gang
(i.e. one PodGroup per Job) instead of sharing a single PodGroup across every
replica of the targeted ReplicatedJobs. This is part of the Gang-of-Gangs model.
When set, targetReplicatedJobs must contain exactly one ReplicatedJob name, and
the targeted ReplicatedJob may have at most 8 replicas (one PodGroupTemplate
each). With JobSetGangOfGangs disabled, the composite-level schedulingPolicy,
schedulingConstraints, and disruptionMode fields on this
ReplicatedJobScheduling must not be set, since there is no CompositePodGroup to
hold them above the per-Job PodGroups. With JobSetGangOfGangs enabled they
configure the entry's CompositePodGroup above the per-Job PodGroups.</p>
</td>
</tr>
</tbody>
</table>

## `ReplicatedJobStatus`     {#jobset-x-k8s-io-v1alpha2-ReplicatedJobStatus}
    

**Appears in:**

- [JobSetStatus](#jobset-x-k8s-io-v1alpha2-JobSetStatus)


<p>ReplicatedJobStatus defines the observed ReplicatedJobs Readiness.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>name</code> <B>[Required]</B><br/>
<code>string</code>
</td>
<td>
   <p>name of the ReplicatedJob.</p>
</td>
</tr>
<tr><td><code>ready</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>ready is the number of child Jobs where the number of ready pods and completed pods
is greater than or equal to the total expected pod count for the Job (i.e., the minimum
of job.spec.parallelism and job.spec.completions).</p>
</td>
</tr>
<tr><td><code>succeeded</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>succeeded is the number of successfully completed child Jobs.</p>
</td>
</tr>
<tr><td><code>failed</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>failed is the number of failed child Jobs.</p>
</td>
</tr>
<tr><td><code>active</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>active is the number of child Jobs with at least 1 pod in a running or pending state
which are not marked for deletion.</p>
</td>
</tr>
<tr><td><code>suspended</code> <B>[Required]</B><br/>
<code>int32</code>
</td>
<td>
   <p>suspended is the number of child Jobs which are in a suspended state.</p>
</td>
</tr>
<tr><td><code>jobRestarts</code><br/>
<code>[]int32</code>
</td>
<td>
   <p>jobRestarts tracks the number of times the Jobs have been individually restarted.
That is, jobRestarts[jobIndex] is the number of times the restart action RestartJob or RestartJobAndIgnoreMaxRestarts have been executed for the Job with index jobIndex and led to its recreation without affecting the other Jobs.</p>
</td>
</tr>
<tr><td><code>jobRestartsCountTowardsMax</code><br/>
<code>[]int32</code>
</td>
<td>
   <p>jobRestartsCountTowardsMax tracks the number of times the Jobs have been individually restarted that count towards the maximum allowed number of restarts.
That is, jobRestartsCountTowardsMax[jobIndex] is the number of times the restart action RestartJob has been executed for the Job with index jobIndex and led to its recreation without affecting the other Jobs.</p>
</td>
</tr>
</tbody>
</table>

## `RetentionPolicyType`     {#jobset-x-k8s-io-v1alpha2-RetentionPolicyType}
    
(Alias of `string`)

**Appears in:**

- [VolumeRetentionPolicy](#jobset-x-k8s-io-v1alpha2-VolumeRetentionPolicy)


<p>retentionPolicyType defines the retention policy for PVCs.</p>




## `StartupPolicy`     {#jobset-x-k8s-io-v1alpha2-StartupPolicy}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)



<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>startupPolicyOrder</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-StartupPolicyOptions"><code>StartupPolicyOptions</code></a>
</td>
<td>
   <p>startupPolicyOrder determines the startup order of the ReplicatedJobs.
AnyOrder means to start replicated jobs in any order.
InOrder means to start them as they are listed in the JobSet. A ReplicatedJob is started only
when all the jobs of the previous one are ready.</p>
</td>
</tr>
</tbody>
</table>

## `StartupPolicyOptions`     {#jobset-x-k8s-io-v1alpha2-StartupPolicyOptions}
    
(Alias of `string`)

**Appears in:**

- [StartupPolicy](#jobset-x-k8s-io-v1alpha2-StartupPolicy)





## `SuccessPolicy`     {#jobset-x-k8s-io-v1alpha2-SuccessPolicy}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)



<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>operator</code> <B>[Required]</B><br/>
<a href="#jobset-x-k8s-io-v1alpha2-Operator"><code>Operator</code></a>
</td>
<td>
   <p>operator determines either All or Any of the selected jobs should succeed to consider the JobSet successful</p>
</td>
</tr>
<tr><td><code>targetReplicatedJobs</code><br/>
<code>[]string</code>
</td>
<td>
   <p>targetReplicatedJobs are the names of the replicated jobs the operator will apply to.
A null or empty list will apply to all replicatedJobs.</p>
</td>
</tr>
</tbody>
</table>

## `VolumeClaimPolicy`     {#jobset-x-k8s-io-v1alpha2-VolumeClaimPolicy}
    

**Appears in:**

- [JobSetSpec](#jobset-x-k8s-io-v1alpha2-JobSetSpec)


<p>volumeClaimPolicy defines volume claim templates and lifecycle management for shared PVCs.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>templates</code><br/>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#persistentvolumeclaim-v1-core"><code>[]k8s.io/api/core/v1.PersistentVolumeClaim</code></a>
</td>
<td>
   <p>templates is a list of shared PVC claims that ReplicatedJobs are allowed to reference.
The JobSet controller is responsible for creating shared PVCs that can be mounted by
multiple ReplicatedJobs. Every claim in this list must have a matching (by name)
volumeMount in one container or initContainer in at least one ReplicatedJob template.
ReplicatedJob template must not have volumes with the same name as defined in this template.
PVC template must not have the namespace parameter.
Generated PVC naming convention: <!-- raw HTML omitted -->-<!-- raw HTML omitted -->
Example: &quot;model-cache-trainjob&quot; (shared volume across all ReplicatedJobs).</p>
</td>
</tr>
<tr><td><code>retentionPolicy</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-VolumeRetentionPolicy"><code>VolumeRetentionPolicy</code></a>
</td>
<td>
   <p>retentionPolicy describes the lifecycle of persistent volume claims created from the template.
By default, all persistent volume claims are deleted once JobSet is deleted.</p>
</td>
</tr>
</tbody>
</table>

## `VolumeRetentionPolicy`     {#jobset-x-k8s-io-v1alpha2-VolumeRetentionPolicy}
    

**Appears in:**

- [VolumeClaimPolicy](#jobset-x-k8s-io-v1alpha2-VolumeClaimPolicy)


<p>volumeRetentionPolicy defines the retention policy used for PVCs created from the JobSet VolumeClaimPolicies.</p>


<table class="table">
<thead><tr><th width="30%">Field</th><th>Description</th></tr></thead>
<tbody>
    
  
<tr><td><code>whenDeleted</code><br/>
<a href="#jobset-x-k8s-io-v1alpha2-RetentionPolicyType"><code>RetentionPolicyType</code></a>
</td>
<td>
   <p>whenDeleted specifies what happens to PVCs when JobSet is deleted.</p>
</td>
</tr>
</tbody>
</table>
  