# 0156. The whole form is edited in the hub, and rendered per machine

Date: 2026-12-14

## Context

ADR 0155 saved a config import as an intent of the whole form and
refused every edit of it but a new import or a delete. An owner who keeps
the whole configuration in minosd edits it, and needs to see what one
machine would hold: the text and the layers that reach it, narrower over
broader.

## Decision

- An intent keeps its form. A text or a layer written over an intent of
  the whole form is checked in that form, `!kept` included, and saved in
  it; only an import makes an intent of the whole form.
- In the whole form a layer may remove what broader parts set:
  `$patch: delete` as a field's value, or a named document written as its
  header and `$patch: delete` alone. Never the identity, an image upgrades
  own, anything above them, an item of a list or the `v1alpha1`
  document. The intent's own text removes nothing.
- A narrower part replaces the broader value at the same path, the value
  under it and the value above it; a list is replaced whole.
- `GET /clusters/{id}/intent/render?machineId=` gives one machine's
  configuration from the intent of the whole form and, for each field,
  the layer that set it and whether it is `!kept`. Layers targeted by
  node labels are not rendered (the hub does not hold the labels); they
  are named. Only operators and admins read it, as they read the text.
- Reverting an apply is still refused on the whole form.

## Consequences

- The hub still sends a whole intent to no agent and applies none: the
  rendering is the hub's view, not what a machine holds.
- A rendering of more than 10,000 fields, or of a text the hub now
  refuses, answers 409.
