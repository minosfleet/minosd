# 0189. A description becomes the cluster's intent

Date: 2026-12-18

## Context

A description kept on the hub (0188) changed nothing: the intent, which
the agent compares and the manage mode applies, was written apart. The
description's layers (all, role, group, machine) are not the intent's
targets (role, labels, machine), and the agent reads only those.

## Decision

- Saving a description replaces the intent in the same transaction:
  the patches form, no text of its own, and layers the agent already
  reads:
  - `to: all`: a pair of role layers;
  - `to: role`: a role layer;
  - `to: group`: a match layer for each member;
  - `to: machine`: a match layer by the machine's key.
- Positions put `all` before `role`, and a group before a machine, so
  every machine gets the layers in the order the offline render gives.
  A test holds the two orders equal.
- While a description is kept, every other write of the intent (its
  text, its layers, a revert, a config import's save or resolution)
  gets 409 `describedCluster`. Deleting the description leaves the
  intent as rendered and writable.
- Refused at save, on the hub and in `push`:
  - `replace`, which would need `$patch: delete` beyond node labels and
    taints;
  - a rendering past the intent's limits (100 layers, 1 MiB);
  - a machine key the intent's rule refuses.
- An intent of the whole form is not replaced: 409.

## Consequences

- The agent is unchanged. A described cluster's intent can be read,
  compared and applied as any other.
- `to: all` and each group member copy the layer's text into the
  intent, so a large description reaches the intent's limits sooner
  than its own.
- `replace` stays in the offline render only, until the hub may delete
  more than labels and taints.
