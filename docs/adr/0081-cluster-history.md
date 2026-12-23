# 0081. A cluster's history: versions, applies and observed changes in one read-only feed, in words, without old values

Date: 2026-11-29

## Context

Owners read three records together to answer "what changed, where, when and
by whom": kept intent versions ([0075](0075-intent-versions.md)), apply
requests ([0067](0067-apply-requests.md)) and the changes the agent
observed. Each had its own list; none said what changed between versions or
whether a change came through the hub. Talos's schema, already embedded
([0077](0077-intent-validation.md)), describes each field.

## Decision

- `GET /clusters/{clusterId}/history` lists newest first, paged, filtered by
  kind (`version`, `apply`, `change`). It is built from the three records at
  each read and stored nowhere; readers are the cluster's viewers.
- A version lists the paths added, removed or changed against the one
  before, with the new value when at most 200 bytes; nothing when the one
  before is gone or either text is refused.
- An observed change groups one machine's changed paths, without values.
  `throughMinosd` is true when an apply request sent that machine a
  configuration from one minute before its step to five minutes after: a
  request could have made it, not proof that it did.
- A path is named by the first sentence of its schema description (the
  newest line among the machines), at most 160 characters. Nothing else is
  taken from the schema.
- At most 100 paths per entry. The console shows a History tab with links
  to the kept texts and a line diff made in the browser.

## Consequences

- No old values yet: which may leave the agent is not decided.
- "Not through minosd" is a judgement in time, not proof.
- The cost per read is bounded by the kept records.

Later: 2026-12-08, upgrade requests are entries too and own the image
changes they made ([ADR-0122](0122-upgrades-in-the-history.md)).

Later: 2026-12-22: the logs of apply requests are read for the page alone;
of the others the machines and their times.

Later: 2026-12-23: the console calls a change explained by an apply alone
"Changed around an apply", by the apply or by hand: a label changed by hand
three minutes after one was called minosd's. Judging by path was weighed: the
log of an apply does not name every path it changes.
