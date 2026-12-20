# 0209. The agent renders each machine in a config import

Date: 2026-12-21

## Context

ADR 0208 shows the settings that reach a machine. A person also asks what
the machine's whole configuration will be: Talos's base with those
settings. Only the agent can make the base, from the cluster's secrets.

## Decision

- When the cluster's intent is of the settings form, an agent's config
  import read also renders each machine read from the intent's current
  version, as its comparison renders it, in the form of the machine's
  own read: Talos's redaction, every secret `!kept`, the image fields
  upgrades own left out. A machine it cannot render says why, from a
  closed list (no control plane gave the secrets, the parts do not merge,
  and so on).
- The rendering rides beside the read within the read's bounds; past
  them it is dropped and said `tooLarge`. The hub keeps it only when the
  check that holds the machine's read takes it.
- A rendering asked with `configImport` answers that whole configuration
  for the intent's current version, each field marked as set by a part
  or as Talos's base. An intent with layers targeted by node labels gets
  409: the hub cannot tell which reached the machine.

## Consequences

- "What will this machine run" is answered without applying anything,
  with no secret leaving the cluster.
- The answer is as old as the import; a later version needs a new one.
