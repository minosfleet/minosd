# 0189. A description becomes the cluster's intent

Date: 2026-12-18

## Context

A description kept on the hub (0188) changed nothing: the intent, which
the agent compares and applies, was written apart, with other targets
(role, labels, machine) than the description's.

## Decision

- Saving a description replaces the intent in the same transaction:
  the patches form, no text of its own, and layers the agent already
  reads:
  - `to: all`: a pair of role layers;
  - `to: role`: a role layer;
  - `to: group`: a match layer for each member;
  - `to: machine`: a match layer by the machine's key.
- Positions put `all` before `role`, and a group before a machine, so
  every listed machine gets the layers in the order the offline render
  gives; a test holds the two orders equal. `all` and `role` reach every
  machine of the cluster of that role, listed or not, and are validated
  for each role they reach.
- While a description is kept, every other write of the intent (its
  text, its layers, a revert, a config import's save or resolution)
  gets 409 `describedCluster`. Deleting the description leaves the
  intent as rendered and writable.
- Refused at save, on the hub and in `push`:
  - `replace`, not applied yet;
  - a rendering past 100 layers, or whose text with 512 bytes a layer
    passes 256 KiB, what the agent reads of an intent at once;
  - a machine key the intent's rule refuses.
- The hub alone refuses two keys the agent reads as one.
- The first push over an intent written apart needs `--replace-intent`.
  The 409s are of type `described-cluster`.
- An intent of the whole form is not replaced: 409 `whole-intent`.

## Consequences

- The agent is unchanged: a described intent is read, compared and
  applied as any other.
- `to: all` and each group member copy the text, so limits come sooner.
- A machine's `role` in the file is not compared with the cluster's
  yet: a wrong one gives it the other role's layers.
- `replace` stays in the offline render only, until the hub may delete
  more than labels and taints.

Later: roles are held ([0205](0205-a-described-machine-is-held-to-its-role.md)); `base: generated` differs ([0219](0219-a-description-of-base-generated-covers-its-described-machines.md)).
