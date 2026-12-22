# 0198. The import sends each machine's settings

Date: 2026-12-19

## Context

ADR 0197 makes settings the difference between Talos's generated base and
what a machine runs. The config import has to carry them from the agent
to the hub without carrying a cluster secret.

## Decision

- A config import sends, per machine, the settings beside the text, with
  the contract they were made for. Where it cannot, it sends a reason
  word from a closed list instead: no control plane in the read, no
  contract whose settings are clean, an unknown contract, a secret, the
  identity, not a fixpoint, too large, unreadable.
- The agent drops the image fields upgrades own from both sides first.
  A contract whose base cannot be turned into the machine is no choice.
  The agent checks that the settings render the machine back.
- The settings are judged before they leave the agent and again in the
  hub, by one check: no private key anywhere; no field of the identity,
  and nothing Talos redacts, set, replaced or removed; a document removed
  whole is its header and the directive alone. The hub keeps the text as
  its check wrote it, never as received.
- A failure in the settings never fails the machine's read.

## Consequences

- A machine with a value Talos redacts (a registry password, a WireGuard
  key, a disk passphrase) gives no settings yet.
- The link guard bounds the text and the settings together.

Later: 2026-12-20. A value Talos redacts that the owner wrote is kept
on the machine (ADR 0200), so such a machine has settings.

Later: a machine of an old cluster, etcd's settings on a worker and accepted
authorities give settings too ([0230](0230-settings-of-a-cluster-made-long-ago.md)).
