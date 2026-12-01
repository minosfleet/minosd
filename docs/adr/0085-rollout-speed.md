# 0085. Rollout speed: node metadata waits for the Node, workers go in batches after the first

Date: 2026-11-29

Status: accepted. Refines [ADR-0066](0066-agent-apply-engine.md),
[ADR-0067](0067-apply-requests.md) and [ADR-0080](0080-apply-log-per-machine.md).

## Context

The engine applies a change one machine at a time, each in Talos's try
mode, then waits a settling time past the controller manager's
node-monitor-grace-period (80 seconds by default) before its gates, so
that a kubelet that a change made NotReady is seen. That is about 90
seconds a machine: a label on 200 machines takes about five hours.

A change of node labels or annotations restarts no kubelet: Talos writes
it to the Node itself, through the Kubernetes API, with the node's own
credential, and the kubelet's arguments do not depend on it. The settling
time guards a window that such a change does not open. And every
comparable system defaults to one machine at a time but lets the owner
take several at once after a first that passed, with control planes always
alone and a failure stopping what follows.

## Decision

- **Node metadata.** When every leaf a machine's change sets or removes is
  a node label or annotation (`machine.nodeLabels`, `machine.nodeAnnotations`,
  `KubeNodeConfig` `labels` and `annotations`), the engine waits after the
  try until the machine's Node shows every value set and none removed, at
  most 30 seconds, then reads the usual gates (three passing reads in a
  row). The Node is read through the Talos API (Talos's `NodeStatus`,
  which Talos keeps from its watch of the Node): no right in Kubernetes is
  added. A Node that does not show it fails the gates (`nodeNotShown`), and
  the window takes the try back. The step log has `nodeShows` in place of
  `settled`. Any other leaf keeps the settling time. Taints are left out:
  `NodeStatus` has none, and reading them from Kubernetes would need a new
  right.
- **Batches.** An apply request may carry `workersAtOnce`: `"1"` to `"50"`,
  or `"1%"` to `"50%"` of the chosen workers, rounded up, never below one,
  at most 50 machines a batch; absent is one at a time. The first machine
  goes alone, every control plane alone, the first worker alone; then the
  workers go in batches, each machine on its own try, gates and log, all
  control planes gated and the hub's take of the last report awaited before
  each batch. A machine of a batch that does not end confirmed (or already
  meeting the intent) lets the rest of its batch end and stops every later
  batch; a call-off stops at the next batch. Each machine of a batch reads
  the workers confirmed in the batch before again after its own gates, as
  a worker reads the one before; one reading made after its gates serves
  the batch.
- **Older agents.** The agent says `apply_batches` in its Hello (manage
  mode only); the hub keeps the epoch, refuses a request with
  `workersAtOnce` at create (409 `agentCannotBatch`) and fails it at the
  offer when the active session did not say it, so that a request is never
  run one at a time while it says batches.
- The console's confirmation offers 1, 5 and 10 % and says the expected
  time before the button.

## Consequences

- A label or annotation change costs about 15 seconds a machine instead of
  about 90; with batches of ten, 200 machines take minutes.
- The gates read Talos and the kubelet: they do not see what a label or
  annotation does to workloads (a DaemonSet whose `nodeSelector` stops
  matching, an annotation that takes the node out of a load balancer, a
  workload that moves), with the wait or with the settle. No soak after the
  first worker is added: a fixed wait would prove nothing the gates cannot
  see. The default stays one worker at a time.
- A label Talos cannot write (a restricted `node-role` label on a worker, a
  key another writer owns, the removal of a label Talos sets by default)
  never shows on the Node: such a change now fails `nodeNotShown` and is
  rolled back, where before it was confirmed and silently not applied.
- "The Node shows the change" is a comparison of states: a value already on
  the Node before the try counts as shown.
- `workersAtOnce: "1"` is one at a time and needs no word of the agent.
- The hub is upgraded before the agents: an earlier hub refuses a report
  with the new step and gate words.
- Within a batch, machines do not read each other: the next batch does.
- A batch of 50 reads the batch before once per reading, through the
  Talos API endpoint the agent holds; the load grows with the batch.
- A store column holds a closed list of a hundred texts; one reason, one
  conflict, one step and one gate join the contract's open lists.
