# 0076. The intent is a text for every machine and targeted layers for a role, node labels or one machine

Date: 2026-11-27

## Context

The intent ([0057](0057-cluster-intent.md)) was one text for every machine.
Owners need patches for fewer machines: the workers, one pool, or a value of
one machine (hostname, address, disk). Talos configuration generators layer
patches for all nodes, then per role, then per node, the narrower winning;
Kustomize selects by label.

## Decision

- The intent's text stays the layer for every machine, and becomes optional.
  Targeted layers are a sub-resource, `/clusters/{clusterId}/intent/layers`
  and `.../{layerId}`, with full create, read, replace and delete
  (`Idempotency-Key`, `If-Match`), so a Terraform provider can manage each.
- A target is a role, Kubernetes node labels (each key equal to its value,
  as the agent reads the Node), or one machine by its minosd id, which must
  exist when the layer is saved.
- Layers take effect after the text by rank, the narrower winning: roles,
  then labels, then a machine; inside a rank by position, then id.
- Every write of the text or a layer gives the intent its next version; a
  kept version ([0075](0075-intent-versions.md)) holds its layers.
- Labels are read before a comparison or rollout begins, never chased.
- Every rule on the intent's text applies to each layer. At most 100 layers
  and 1 MiB of their text per cluster.

## Consequences

- A layer write makes earlier reports outdated and stops an apply request
  running on the version before.
- An intent without a text and layers reaches no agent and takes no apply.
- Kept versions can hold about 125 MiB per cluster at worst.

Later: 2026-11-27, [0078](0078-agent-takes-layers.md): the agent compares
and applies each machine on what reaches it.
