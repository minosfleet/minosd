# 0160. A whole-form apply is previewed from an import

Date: 2026-12-15

## Context

Before an apply of the whole form the owner needs to see what changes
on each machine: a removed line, a list rewritten, a document gone.
The comparison sends paths only, never values. A config import already
brings each machine's configuration after Talos's redaction, on an
operator's request, under the cluster's switch.

## Decision

- A preview is a read of a ready import:
  `GET /clusters/{id}/config-imports/{importId}/machines/{machineId}/preview`.
- The hub renders the machine's read and the intent's parts that reach
  the machine through the same writer, and diffs them with Talos's
  `textdiff`, the diff `talosctl` shows. Role and label layers are those
  the machine's current comparison said reached it; the hub keeps them
  with the report.
- A preview is given only while the read and the machine's current
  comparison name the same differences (paths, states, layers): the
  differences a request is bound to (ADR 0159). A machine changed since
  the read answers `machineChanged`: import again.
- The preview gives the warnings and the paths never applied of what
  changes on the machine's Talos line, as a request judges them.
- It is refused when the intent is not of the whole form, when the
  machine has no current comparison, when the import did not read the
  machine, when its Talos line is one the manage mode does not change,
  when the diff is too large, and when the text or a path cannot be
  judged.
- Operators and admins of the cluster read it; it stores nothing.

## Consequences

- Nothing new leaves a cluster: the values are the import's, for the
  import's hour. Where imports are forbidden no new import is made, so
  no new preview; a ready import keeps serving for its hour.
- Nothing binds a request to the preview the owner read: a change the
  agent compares after the preview is applied without being shown, and
  so is a value changed at a path the read already shows as differing
  or extra (ADR 0159). Until a request carries the preview it was
  made after, the owner reads the preview again right before a request.
- A machine whose comparison counted paths it did not name (imports
  forbidden, or a full report) has no preview.
- Fields Talos fills in when it takes a configuration are not in the
  diff.
- `neticdk/go-stdlib` is linked through `textdiff`, under the Talos
  exception.
