# 0156. The whole form is edited, and rendered per machine

Date: 2026-12-14

## Context

ADR 0155 refused every edit of an intent of the whole form but a new
import. An owner edits it, and needs to see what one machine would hold.

## Decision

- An intent keeps its form: a text or layer written over one of the
  whole form is checked and saved in that form, `!kept` included. Only
  an import makes the whole form.
- A layer may remove what broader parts set: `$patch: delete` as a
  field's value, or a document of a kind Talos knows written as its
  header (`apiVersion: v1alpha1`) and the directive alone. Never a field
  Talos redacts, the identity, an image upgrades own or anything above
  them; never a header key, a list item, the `v1alpha1` document or a
  kind holding such a field. No key, kind or name holds a control
  character. The text itself removes nothing and names its `version`.
- A narrower part replaces the broader value at, under and above its
  path, but never a `!kept` value: a value at or under one says nothing;
  an empty map, null, empty list or removal above one, or over a list
  holding one, leaves it; any other value over one is not rendered
  (409). A list with items replaces a list whole; the layer writes its
  own `!kept` items.
- `GET /clusters/{id}/intent/machines/{machineId}/rendering` gives one
  machine's configuration and, per field, the layer that set it and
  whether it is `!kept`. Layers by node labels are named, not rendered.
  Operators and admins read it, as they read the text.
- Reverting an apply is still refused on the whole form.

## Consequences

- No agent is sent a whole intent yet: the rendering is the hub's view.
- A rendering of more than 10,000 fields, of a part the hub now refuses
  or cannot render answers 409.

Later: the agent is given a whole intent and compares it ([0157](0157-the-whole-form-is-compared.md)).
