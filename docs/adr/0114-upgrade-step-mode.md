# 0114. Upgrade requests in steps: a pause after each step, held by the hub, never while a node is cordoned or a change is tried

Date: 2026-12-06

Status: accepted. Builds on [ADR-0104](0104-upgrade-engine.md),
[ADR-0107](0107-upgrade-wiring.md), [ADR-0111](0111-kubernetes-upgrade-requests.md)
and [ADR-0113](0113-kubernetes-upgrade-engine.md).

## Context

An upgrade request could pause once, after its first worker
(`pauseAfterFirstWorker`). An owner who wants to look at each machine
before the next one, or to stop a running request without canceling it,
had no way to do so. A pause must not leave the cluster in a worse state
than between two machines: a node cordoned, a drain under way, a Talos
try pending that Talos would take back, a machine installed and not
rebooted.

## Decision

- **A step** is one machine taken whole for kind `talos`. For kind
  `kubernetes` it is one machine's kubelet with its drain and uncordon,
  and, where the engine moves every control plane's static pods before any
  kubelet (several control planes, or the agent on a control plane), one
  step per control plane for its API server, controller manager, scheduler
  and kube-proxy field. A control plane whose static pods do not move first
  is one step (`machine`).
- **Step mode** (`pauseAfterEachStep`, at creation or by
  `POST .../pause`) pauses after every step that ended done, before the
  next; the first step of a run is not preceded by a pause. Workers go one
  at a time whatever `workersAtOnce` says. The agent's own machine stays
  last. `POST .../resume` lets exactly one next step run.
  `POST .../run-without-pauses` ends step mode and the pause after the
  first worker (`runsWithoutPauses`); a paused request goes on at once.
  Cancel is unchanged. A pause asked while a step (or a batch of workers)
  is under way lets it end whole first.
- **Where the run pauses is the hub's word.** The hub sends it in the offer
  and in the answer to every report it takes (as with a stop). The agent
  reads it once at each step's boundary, after a report it made there,
  once the step before ended, was taken: a pause asked while that step ran
  is seen before the next step or batch begins, and the next batch of
  workers is sized on that word. A word the agent does not know keeps the
  last one.
- **The pause names its step.** A paused report names the next step
  (machine and part); the hub keeps it, shows it as `nextStep`, and gives
  it back in the resume. The agent takes a resume only for the step it
  waits before; in step mode a resume that names no step is dropped, so a
  resume given for one pause never ends another.
- **A pause holds nothing.** Before it pauses the agent checks that no try
  of a configuration is pending, no node it cordoned is still cordoned
  (nor a cordon it could not give back, `nodeReplaced` or `cordonKept`, nor
  a node found cordoned after a takeover from a report that said
  `cordoning`, when the cordon's answer was not heard),
  and no machine is in a step, a control plane between its static pods and
  its kubelet excepted. If anything is held, it does not pause: the next
  machine is skipped (`unexpected`) and the request ends.
- **Nothing times out while paused.** The hub's ten-minute `agentLost`
  rule skips a paused request unless a caller asked to cancel it; after a
  resume or a run without pauses it counts from that action. A new
  agent session (a new pod, or the Lease taken by another) takes a paused
  request over after the usual two minutes of silence and pauses again
  before its first step, unless a machine is found in a step, which then
  runs to its end first, whatever its place in the order, and the pause
  comes after it; the resume may have to be given again. One exception
  ends the request at the next pause instead (`unexpected`): the machine
  found in a step is the one the new session's own pod runs on, which
  always goes last.
- **Only to an agent that says so.** The manage agent says
  `upgrade_steps` in its Hello. Step mode at creation, a pause of a
  request not in step mode yet and a run without pauses of a request that
  is not paused need that word in the agent's current session (409 `agentCannotStep` otherwise); an agent
  without it is never offered a request in step mode. A pause after the
  first worker needs no new word and is offered to every agent; an agent
  of this release holds it to the same rule as every pause (below).

## Consequences

- No new right, object or read in the cluster: the agent's calls, its
  cordons and drains are those of a request without pauses.
- A paused request holds its cluster without an end in time: no other
  upgrade request, apply request or agent update is made on that cluster
  until it is resumed to its end or canceled.
- A request whose agent finds a cordon it cannot give back (another Node
  at the address, a cordon an earlier agent did not name, or a node found
  cordoned after a cordon whose answer the earlier session did not hear,
  which is left cordoned and now reported `cordonKept`, so that a later
  takeover reads it too; also when the node is not read, on a machine
  found at the version or on the only node that takes pods) ends rather
  than pause, in step mode and at the pause after the first worker alike:
  a machine that ended done with its cordon kept (`cordonKept`,
  `nodeReplaced`) now ends the request at that pause (the next machine is
  skipped, `unexpected`), where an agent of an earlier release paused with
  the node cordoned and went on after the resume. Uncordon the node by
  hand once checked and make the request again.
- A takeover pauses again, so a resume given just before the agent's
  session changed may have to be given once more.
