# 0172. Talos fields complete in the editor, from a read of the hub's schemas

Date: 2026-12-15

## Context

The YAML editor (0170) knows YAML, not Talos: a misspelled field shows
only when the hub's validation (0077) answers. The only CodeMirror 6
package that completes YAML from a JSON schema has had no commit since
April 2025, weighs 187 kB compressed against about 20 kB of room in the
editor's chunk, and reads a text of several documents as nothing.

## Decision

- `GET /api/v1alpha1/talos-lines/{line}/fields` returns, for each
  document kind of the schema the hub embeds for that Talos line
  ("v1alpha1" for the machine configuration), its fields:
  - a dotted path, with `[]` for a list's items;
  - a type, and the enum values where the schema lists them;
  - the first sentence of the field's description.

  It is Talos's published schema, not a cluster's: anyone signed in
  reads it. A line the hub has no schema for answers 404.
- The editor offers the keys of the mapping at the cursor, found from
  the indentation of the lines above, in the kind its document names.
  After a key it offers that key's enum values. Each offer shows its type
  and its sentence. A key comes with its colon.
- The fields are those of the cluster's newest Talos line among its
  machines. They are read at the first completion, not when the editor
  opens, and kept for the page's life.
- Nothing is offered unasked at an empty place; Ctrl+Space asks.
- The code is our own source for `@codemirror/autocomplete`, which the
  editor already loads. Validation stays in the hub.

## Consequences

- A cluster whose machines run more than one line completes from the
  newest; the hub's validation still judges the text for each line.
- Flow collections (`{ }`, `[ ]`), quoted strings and block scalars
  are not completed.
- A field the schema omits (a deprecated one Talos still takes) is not
  offered.
