# 0078. The agent compares and applies each machine on the text and the layers that reach it

Date: 2026-11-27

Status: accepted. Refines [ADR-0066](0066-agent-apply-engine.md),
[ADR-0074](0074-apply-to-chosen-machines.md) and
[ADR-0076](0076-targeted-intent-layers.md).

## Context

An intent holds a text that reaches every machine and targeted layers for
a role, node labels or one machine ([ADR-0076](0076-targeted-intent-layers.md)).
Until now the agent compared and applied the text alone. An agent of an
earlier version knows nothing of layers: a field it does not know is
dropped when it reads the reply, so layers added to the existing intent
would let it compare the text alone, report that the machines differ where
a layer sets the field otherwise, and apply the text without the layers
while the console says the intent was applied.

A label layer selects machines by their node labels, and an intent can set
node labels: a rollout that read labels as it went could select a machine
by a label it set itself a moment before.

## Decision

- **The capability.** The agent says `intent_layers` in every `Hello`, in
  either mode, and the hub records it with the epoch of the session that
  `Hello` opens. The agent takes layers only while that epoch is the
  cluster's active session: a later `Hello` that does not say it, or one
  through a hub that does not record it, takes the capability back. The
  hub gives an intent that has layers only to such a session; to any other it
  answers that there is no intent, and the cluster's machines show "not
  compared". An intent of the text alone is given to every agent as
  before. An apply request on an intent with layers is refused when the
  cluster's agent has not said it (409 `agentCannotLayer`), and a request
  made before fails at the offer for the same reason when the agent that
  asks has not said it.
- **What the agent is given.** The text, and the layers in the order they
  take effect, each with its id, rank, position, text and the text's
  digest, and its target resolved to what the agent can match: a role;
  node labels; for a machine, the address the agent's snapshots name the
  machine by, which the hub resolves from the machine's id. A machine it
  cannot resolve now (it left the cluster's view, or its address changed)
  gets no address: the comparison goes on without that layer, and an apply
  request on the intent is refused at create (409
  `machineLayerUnresolved`) and fails at the offer for the same reason, so
  that a layer is never left out of a rollout. The digest then names the whole
  set (text, layers, their ids and targets) with the version; it is not
  the intent's own digest, which stays the text's.
- **Per machine.** The agent merges, for each machine, the parts that
  reach it, in their order, as Talos's patcher would apply them one after
  another: a field named by several takes the last one's value; a list
  that Talos's merge appends to holds the elements of each, in order,
  without de-duplication, as Talos's own append does; a field Talos
  replaces whole (the struct tag `merge:"replace"`, such as
  `cluster.network.podSubnets` or `cluster.apiServer.auditPolicy`) takes
  the last part's value, and when a later part names anything under such
  a field, every leaf an earlier part had under it is dropped, siblings
  included. In a rollout, when a layer is for one machine and a member
  with several addresses could not be named by its node IP, the rollout is
  refused before anything is read for a change (`membersUnknown`), also a
  rollout of every machine: the member could be that layer's machine. So is
  a rollout in which a machine layer's address is empty or names no member
  the agent reads (the hub's view older than the machine's address): the
  agent does not leave a layer out of a rollout on the hub's word. A path of
  one part under a path of another is not merged: the machine is not
  compared, and a rollout that reaches it is refused before anything is
  changed. A machine no part reaches is not compared, and in a rollout ends
  `noChange` with nothing read from it for a change and nothing sent to it.
  Every refusal of the engine applies to the merged leaves of each machine,
  in the same safe path: one machine at a time, a try, the gates.
- **Labels are read before.** The agent reads a machine's node labels from
  Talos's own status of the machine's node, through the Talos API it
  already holds, only when a layer selects by labels: before the machine is
  compared, and once for every machine at the start of a rollout, before
  any machine is judged. A layer never selects machines by labels the same
  rollout sets. A chosen machine whose labels cannot be read refuses the
  rollout (`labelsUnknown`), and nothing is changed.
- **Reports.** Each path of a report names the layer whose value the
  machine is held to (absent for the text). The hub holds a report to what
  it can tell: every path of the text, under the text or a later part;
  a layer for one machine only in that machine's report, and always there;
  every path of a layer the report names; nothing else. The list of paths
  shows the paths of the text and then of each layer, and counts a machine
  only for the paths that reach it.

## Consequences

- With mixed versions, an older agent leaves every machine of a cluster
  with layers "not compared" and takes no apply request on it; updating
  the agent, or restarting its pod after the hub's upgrade, ends that.
- The agent reads one more kind of Talos resource, its own node's status,
  for its labels; it holds no new right in Kubernetes and nothing of the
  status leaves the agent.
- A label set by someone else between the reading and the apply is not
  chased: the rollout keeps the selection it began with.
- Merging two parts where one names a map and the other a key under it is
  refused rather than ordered; the owner moves the field to one part.
