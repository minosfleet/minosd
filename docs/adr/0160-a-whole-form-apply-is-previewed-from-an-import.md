# 0160. A whole-form apply is previewed from an import

Date: 2026-12-15

## Context

Before an apply of the whole form the owner needs to see what changes
on each machine. The comparison sends paths only, never values. A
config import already brings each machine's configuration after
Talos's redaction, on an operator's request, under the cluster's
switch.

## Decision

- A preview is a read of a ready import:
  `GET /clusters/{id}/config-imports/{importId}/machines/{machineId}/preview`.
- The hub renders the machine's read and the intent's parts that reach
  it through the same writer, and diffs them with Talos's `textdiff`.
  Role and label layers are those the machine's current comparison
  said reached it; the hub keeps them with the report.
- A preview is given only while the read and the machine's current
  comparison name the same differences (paths, states, layers), those
  a request is bound to (ADR 0159). Otherwise `machineChanged`: import
  again.
- It gives the warnings and the paths never applied of what changes on
  the machine's Talos line, as a request judges them.
- It is refused for a patches intent, a machine with no current
  comparison or not read, a Talos line the manage mode does not
  change, a diff too large, and a text or path that cannot be judged.
- Operators and admins of the cluster read it; it stores nothing.

## Consequences

- Nothing new leaves a cluster: the values are the import's, for its
  hour. Where imports are forbidden, no new preview.
- Nothing binds a request to the preview: a change compared after it,
  or a value changed at a path it already shows as differing or extra,
  is applied unshown (ADR 0159). Until a request carries its preview,
  the owner reads it again right before a request.
- A machine whose comparison counted paths it did not name has no
  preview.
- Fields Talos fills in when it takes a configuration are not in the
  diff.
- `neticdk/go-stdlib` is linked through `textdiff`, under the Talos
  exception.

Later: a request that names the import is bound to its read; the agent
refuses a machine no longer as read
([0161](0161-a-whole-form-request-is-bound-to-the-read-it-was-shown.md)).

Later (2026-12-15): the agent writes a machine's new configuration in
the machine's own order of documents and mapping keys, new ones after,
lists as written, and the preview diffs in the order of the machine's
read: a document or a field an import put in a role layer no longer
shows as moved. A machine
the comparison finds matching previews no diff: the agent passes it
over.
