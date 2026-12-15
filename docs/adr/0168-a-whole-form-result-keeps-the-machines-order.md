# 0168. A whole-form result keeps the machine's order

Date: 2026-12-15

## Context

An import puts a document or a field that only some machines hold in
their role or machine layer. Rendered, the base's documents and fields
come first, so a machine's configuration came out in another order: the
Apply preview showed lines moved on machines the comparison found
matching, and the agent wrote the reordered text to a machine it changed.

## Decision

- The agent writes a machine's new configuration in the order of the
  machine's stored configuration: its documents first as it holds them,
  then new ones; each mapping's keys as the machine's same mapping runs,
  new keys after. Lists are one value and stay as written.
- The preview diffs in the order of the machine's read (Talos's own
  encoding order).
- A machine the comparison finds matching previews no diff: the agent
  passes it over. An unmanaged Talos line is still refused.
- A text with an anchor or an alias is not reordered.

## Consequences

- Talos gives no meaning to the order of documents or keys (checked on
  1.14); the result is still checked against the rendering leaf by leaf.
- The owner cannot set document order through the hub.
- The text is still written anew: comments and quoting styles are the
  rendering's.
