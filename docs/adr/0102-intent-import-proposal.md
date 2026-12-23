# 0102. The intent's first version is proposed from what the hub already holds of the cluster

Date: 2026-12-04

## Context

An owner who attaches a running cluster starts with an empty intent. The hub
already holds, from the agent's reports, the manage mode's settings of each
machine: a value in clear where safe by type, a digest otherwise.

## Decision

- `GET /clusters/{clusterId}/intent/import-proposal` answers a proposal and
  stores nothing; the owner saves the parts with the existing operations,
  under every rule of a save.
- It is made from the agent's last settings report only.
- A clear value equal on every machine goes to the text; equal on every
  machine of a role, to a role layer; any other to its machine's layer. A
  test holds, with the agent's own merge, that each machine gets its own
  values and no other's.
- Left out and said: digests, withheld values, the kubelet image (upgrades
  own it), and any part a save would refuse. At most 100 layers.
- A cluster whose last report did not read every machine, or that has an
  intent already, gets 409 with a closed reason word.
- Operators and admins of the cluster read it.

## Consequences

- Only the manage mode's fields with values safe by type are proposed; free
  text, lists and host names stay with the owner.
- The console saves the base, then each ticked layer, one version each; a
  failure part way says how many were saved and retries with the same
  idempotency keys.
- The stored facts are bounded (4096 settings, 1 MiB of clear values), past
  which the import says `tooMany`.
- Not done: Talos's per-line validation of the parts, and the 1 MiB bound
  of all layers.

Later (2026-12-23): nothing is proposed from the report any more, a read of the machines is ([0240](0240-a-configuration-starts-in-settings.md)).
