# 0252. A removal counts where the setting is

Date: 2026-12-25

## Context

Talos moves settings out of the machine configuration into documents of
their own, and refuses the old field beside the document that replaced it.
`!remove` of such a field may do three things: turn the setting off, make
room for the document, or nothing, while the settings read as if it was
off. The agent refused all of them once the document was there, so node
labels could not move from `machine.nodeLabels` to a `KubeNodeConfig` on a
cluster first configured on Talos 1.13. The hub said nothing before the
save.

## Decision

- What Talos generates under the configuration's contract, the base, tells
  the three apart, and which document refuses the field is asked of Talos's
  own checks, not kept in a list.
- A removal is refused when the base has the document: the setting is there.
- Otherwise it is taken when the base holds the field and Talos refuses the
  document beside it, or when no part broader than the one that removes the
  field sets a value that stays in the document.
- What is left is refused: a broader part's value stays on, and the removal
  reads as if it did not.
- The agent's comparison, the hub's checks and `minosctl` ask one function.
  A removal it cannot decide is an error, not silence. A check that sees one
  part alone says less: `minosctl` warns there, and refuses nothing.

## Rejected

- To judge by the documents a machine holds now: after the first apply it
  holds the document the settings brought, and the same text would be an
  error the next day.

## Consequences

- A setting moves to its document in one change, on the 1.13 contract too.
- A description file of the 1.13 contract cannot carry a `KubeNodeConfig`:
  its layers are validated for the contract's line.

Later: 2026-12-25, the check before a save judges the whole configuration
with the text in its place. A viewer's text is judged alone, and any text
beside one the hub no longer shows: Talos quotes values of the others. A
description file is validated for the Talos it names.
