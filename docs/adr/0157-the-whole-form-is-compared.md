# 0157. The whole form is compared by the agent

Date: 2026-12-15

## Context

ADR 0155 and 0156 gave no intent of the whole form to an agent: agents
compared texts as patches. An owner needs to see where each machine is
not what the configuration says.

## Decision

- The hub gives an intent of the whole form only to an agent whose Hello
  says it compares that form; an older agent is given none.
- The agent renders each machine from the parts that reach it, reads the
  machine as an import reads it (Talos's redaction first, `!kept`, the
  images upgrades own left out) and compares the two field by field. An
  empty map, a null or an empty list is the same as nothing; a value the
  rendering keeps matches whatever the machine holds there.
- It sends only what does not match, by path, never a value: `differs`,
  `absent`, and `extra` for a field the machine has and the intent does
  not. An `extra` path is named only while the owner allows config
  imports; otherwise it is counted. It also names the role and label
  layers that reached the machine.
- The hub renders the same machine from its texts, refuses a report that
  does not fit that rendering, and keeps it whole, matches included. A
  machine with `extra` fields counts as differing.
- The agent still applies no intent of the whole form.

## Consequences

- The Intent tab and the cluster's counts show whole intents.
- A scalar spelled otherwise than Talos writes it (`0o644` and `420`)
  differs until the owner writes Talos's form.

Later: the agent applies the whole form ([0158](0158-the-whole-form-is-applied.md)).

Later: 2026-12-22: in a list, two elements that each hold an empty map
under a name the other lacks differ: there the name is the choice, as a
disk's key by `tpm: {}` or by `nodeID: {}`.
