# 0076. The intent is a text for every machine and targeted layers for a role, node labels or one machine

Date: 2026-11-27

Status: accepted. Refines [ADR-0057](0057-cluster-intent.md) and
[ADR-0075](0075-intent-versions.md).

## Context

The intent of a cluster ([ADR-0057](0057-cluster-intent.md)) is one text
that reaches every machine. Owners need patches for fewer machines: a
setting for the workers only, for the nodes of one pool, or a value that
belongs to one machine (its hostname, an address, a disk). Put into the
one text, such a patch either reaches machines it should not, or is left
out of the intent, and the cluster reads as different from it for good.

Tools that patch Talos configuration layer it by scope: the configuration
generators for Talos apply patches for all nodes, then per role, then per
node, and the narrower one wins; Kustomize selects what a patch reaches by
label. Talos's own merge appends lists, and a per-machine value set at a
broad layer is the common mistake these tools warn of.

## Decision

- **Shape.** The intent's text stays the layer that reaches every
  machine, and becomes optional: an intent may hold only targeted layers.
  Targeted layers are a sub-resource,
  `/clusters/{clusterId}/intent/layers` and `.../{layerId}`, with create
  (with `Idempotency-Key`), read, replace (with `If-Match`) and delete, so a
  Terraform provider can manage each one. A layer has a server-given id,
  never given again, a target, its own text, a position, who saved it and
  when, an etag, and the refused parts as the intent's read has them.
- **Targets.** A role (`controlplane` or `worker`); Kubernetes node
  labels, every key given equal to its value, as the agent reads the Node;
  one machine, by its minosd machine id, which must name a machine of the
  cluster when the layer is saved (422 otherwise).
- **Order.** Layers take effect after the text, by rank, so a narrower one
  wins on the same field: roles, then labels, then a machine; inside one
  rank by position, then by id. The list is in that order.
- **One version.** Every write of the text or of a layer gives the intent
  its next version and a new etag, in the transaction of the write. A
  report, an apply request and a kept version name one whole set. A kept
  version ([ADR-0075](0075-intent-versions.md)) holds the layers it had,
  read with the version. A layer cannot exist without the intent:
  creating one on a cluster without an intent creates the intent with no
  text, and deleting the intent deletes its layers.
- **Labels are read before, never chased.** A label target matches
  machines by the labels the agent read before a comparison or a rollout
  began. A layer never selects machines by labels the same rollout sets.
- **The same rules.** Every rule on the intent's text, its refusals, the
  refusal of a kept text a later hub refuses, who may read and write it,
  applies to each layer's text. Layers are minosd-owned, as the intent is,
  and add nothing to a cluster.
- **Bounds.** At most 100 layers per cluster, whose texts hold at most 1
  MiB together (409 beyond).

Later: 2026-11-27, [ADR-0078](0078-agent-takes-layers.md): the agent
compares and applies each machine on the text and the layers that reach
it; the first paragraph of the consequences no longer holds.

## Consequences

- The agent does not read the layers yet: it compares and applies only
  the intent's text, as before. Comparison and apply per machine, on the
  layers that reach each machine, follow in a later change; until then the
  layers are kept, versioned and served, and change no comparison. This is
  stated in the API's known limits and in the hub's limits.
- A write of a layer gives the intent a new version even though the text
  the agent compares is unchanged: reports made against the version before
  read as outdated until the agent compares again, and an apply request
  running on that version stops as when the text changes.
- An intent without a text has no paths and no reports, reaches no agent,
  and takes no apply request (409 `intentRefused`, with a detail that says
  why).
- A kept version holds up to 100 layers: the store holds at most 256 KiB
  of text and 1 MiB of layers for each of a cluster's 100 kept versions,
  about 125 MiB per cluster at worst, far less in practice.
- Label targets name only what a Kubernetes label selector can name; a
  label key is held to the contract's rule for keys.
