# 0158. The whole form is applied

Date: 2026-12-15

## Context

ADR 0157 compared an intent of the whole form and applied none. Its
text is the machine's configuration, so an apply must make the machine
run that text, removed lines and documents included, without the hub
ever holding a secret.

## Decision

- The agent builds each machine's configuration from the rendering of
  the parts that reach it. A `!kept` value is taken from the machine at
  the same path, and left out where the machine has none. The images
  upgrades own are taken from the machine. A document the text does
  not hold is not sent.
- A `!kept` value inside a list element is taken only from the element
  with the same name, VLAN id or peer key; a moved element is refused.
- A document the comparison names no path of is neither added nor
  removed, and one holding an image upgrades own is never removed.
- The result passes the checks of every apply: the classes of each
  changed field, the acknowledged warnings, no secret changed, added or
  removed. Compared again, it must match the rendering.
- The hub takes a request only from an agent whose Hello says it takes
  the form, and only for machines whose comparison of this version
  named everything it found. The warnings are those of the paths the
  comparison names.

## Consequences

- Removing a line or a document from the text removes it from the
  machines.
- A request waits until each chosen machine has been compared.
- Removing a secret, a registry password included, is refused.
- The Hello that says an agent compares the whole form also says it
  applies it: the two are released together.

Later: a request is bound to the differences it was judged on, and
documents on one side only are named
([0159](0159-a-whole-form-apply-is-bound-to-what-was-shown.md)).

Later (2026-12-15): a document removed carries its own warning,
`removesDocument`, raised by the hub and checked by the agent.
