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
  `$patch: delete` as a field's value, or a document of a kind Talos
  knows written as its header (`apiVersion: v1alpha1`) and
  `$patch: delete` alone. Never a field Talos redacts, the identity or an
  image upgrades own, nor anything above them; never a header key, an
  item of a list, the `v1alpha1` document or a kind that holds such a
  field. No key, kind or name holds a control character. The intent's
  own text removes nothing, and its machine configuration names its
  `version`.
- A narrower part replaces the broader value at the same path, the value
  under it and the value above it, but never a `!kept` value: a narrower
  value at or under one says nothing, and an empty map, null, empty list
  or removal above one, or over a list that holds one, leaves it; any
  other value over one is not rendered (409). A list written with items
  replaces a list whole: a value the machine keeps inside it is the
  layer's to write `!kept`.
- `GET /clusters/{id}/intent/machines/{machineId}/rendering` gives one machine's
  configuration from the intent of the whole form and, for each field,
  the layer that set it and whether it is `!kept`. Layers targeted by
  node labels are not rendered (the hub does not hold the labels); they
  are named. Only operators and admins read it, as they read the text.
- Reverting an apply is still refused on the whole form.

## Consequences

- The hub still sends a whole intent to no agent and applies none: the
  rendering is the hub's view, not what a machine holds.
- A rendering of more than 10,000 fields, of a text the hub now
  refuses or of a part it cannot render, answers 409.
