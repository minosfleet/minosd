# 0107. The agent runs upgrade requests: said only with its rights, a reboot only after its report was taken, fenced before the hub's takeover

Date: 2026-12-04

Status: accepted. Builds on [ADR-0104](0104-upgrade-engine.md),
[ADR-0105](0105-upgrade-takeover.md) and [ADR-0106](0106-upgrade-drain.md).

## Context

The upgrade engine (ADR 0104) and its drain (ADR 0106) were a library of
the manage build that nothing ran; the hub's side of the link gives a
request to the session that said `upgrade_requests` and takes a run over
in the next session once it heard nothing of it for two minutes
(ADR 0105). Wiring the two together left four questions: when the agent
may say that it runs requests; what makes the engine's Proceed safe; what
happens to the reboot of the agent's own machine, which ends the pod that
reports it; and how the earlier process stops before the hub gives its
run to another one, since the two minutes are a rule on stored state and
not a lock.

## Decision

- **Said only with its rights.** The manage agent says `upgrade_requests`
  in a Hello only when it runs the manage build with `--mode=manage`, its
  container is given its own pod's name, namespace and UID (the Downward
  API of the manage Deployment), and the cluster answers yes, now, to a
  SelfSubjectAccessReview of each right the drain uses (nodes list and
  patch, pods list, pods/eviction create, cluster-wide). Any other answer,
  or none, is no; the reason is logged once. A test holds the rights asked
  equal to the rights of the package's requests and of the ClusterRole.
- **One run, its own session.** An offer starts one run; the same request
  given again is the same run, and nothing else is taken while it runs.
  Proceed, before each machine and batch, returns only after a report of
  the run made after the call was taken without stop in the session the
  request was given in; a stop calls the run off before the report counts
  as taken. The last report is repeated every 15 s. The resume is taken
  from the poll's reply, which the agent sends while it runs, and is kept
  when it comes before the pause.
- **A reboot only after its report was taken.** Every machine is reported
  `rebooting` and waits until the hub took that report (Control.Taken)
  before Reboot is called; the call-off and the fence are read again right
  before each Reboot call. A machine whose report was not taken is
  installed and not rebooted, and its node is given back.
- **The fence.** The run's fence ends 90 s after the last report the hub
  took was sent (the send precedes the hub's take, so at most 90 s after
  the take), at once when its session is over, the hub says it no longer
  gives the request to the session, or the Lease is lost or the process
  ends. After it no call that changes a machine or a node begins, and what
  the engine otherwise runs to its end (an install begun, the reboot's
  wait, the gates, the uncordon, the give-back) is cut. The 30 s left
  before the hub's two minutes are for the cut calls to end; a test holds
  the margin, which rests on the hub replicas' wall clocks (the quiet is
  measured between times the hub's processes read from their clocks). A
  fenced run reports no end. A fresh request fenced before the hub took
  any report of it is dropped and run again in the same session; its fence
  counts from when the agent received it. A run cut by its silence after a
  report was taken, or a takeover, ends the session it was given in (the agent says Hello again, a new epoch):
  the hub refuses an end it did not ask for, and its takeover (two minutes
  of quiet, a later epoch) gives the request to the next session with
  every machine's last step. A run whose session or term ended is dropped
  whether or not its fence was cut before. The reports and the fence's
  timer run on their own, never behind the loop's reads of the cluster; a
  poll or a report answered Fenced fences the run at once, and the engine
  reads the fence's deadline by the clock before every change.
- **The rights are read, not assumed.** A review the API server refuses
  is a no. One it does not answer is asked again, three times ten seconds
  apart, before the Hello goes out, then without `upgrade_requests`; the
  next session asks again. The run asks for the rights once more, the same
  way, before any machine changes; without them it ends refused, and the
  agent's log says `rightsMissing`.
- **No drain where the node has nowhere to send its pods.** A machine
  whose node is the cluster's only one that is Ready and not cordoned is
  neither cordoned nor drained (`notDrainedOnlyNode`): a drain there
  leaves the cluster's DNS and every workload Pending behind a cordon. A
  control plane's taint is not read: a cluster of one tainted control plane
  and one worker drains the worker.

- **The agent comes back to its own machine.** Its own machine goes last,
  with its node cordoned; its reboot ends the agent's pod, and the
  replacement pod must be scheduled somewhere for the next session to take
  the request over. On a stand of one control plane and one worker
  (minosd-q14, 2026-12-04) it could not be: the worker was cordoned, the
  control plane tainted, the pod stayed Pending, and the request ended
  `agentLost` with the node cordoned, although the machine had booted the
  target. The manage mode's Deployment therefore tolerates
  `node.kubernetes.io/unschedulable:NoSchedule`, as Kubernetes gives every
  DaemonSet pod: the pod returns to its cordoned node, and the next
  session checks the machine and gives the node back. The observe
  Deployment tolerates nothing; `minosctl manage off` writes it back
  without the toleration. Uncordoning the node before its reboot was
  weighed and not taken: new pods would land on a machine about to reboot.

## Consequences

- An agent switched to the manage mode by an earlier release, or updated
  from the hub without `minosctl manage on` of this release, does not say
  that it runs upgrade requests until `manage on` is run again.
- A hub that cannot take reports for 90 s (a restart, a network gap)
  fences the run and the agent starts a new session; the hub gives the
  request to it after two minutes of quiet, and it goes on from the last
  report the hub took. Only when no later session takes it over does the
  request end `agentLost`, with a node the run cordoned left cordoned.
- An install that the fence cuts may go on inside Talos; a takeover
  installs the same verified digest again, which Talos may refuse while
  the first runs: the machine then fails. Nothing reboots without a taken
  report that says so.
- The observe build holds none of the engine, its nodes or the registry
  reads (`TestTheEngineIsOnlyInTheManageBuild`, the binary's symbols).

Later: 2026-12-06, [ADR-0109](0109-upgrade-reports-revision-and-node-uid.md): the fence's timer has a generation; a callback of an earlier deadline does nothing.

Later: 2026-12-07, [ADR-0120](0120-two-agent-pods.md): both modes also tolerate `node-role.kubernetes.io/control-plane:NoSchedule` and prefer control planes; the toleration of a cordoned node stays the manage mode's alone. `minosctl manage on` reads both back.
