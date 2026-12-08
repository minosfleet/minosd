# 0079. A list's search: words found as parts of the row, ignoring case, matched in the hub

Date: 2026-11-29

## Context

A list's filter took a bare word as an exact field: `13` did not find
`minosd-stand13`. Rancher, Grafana and Argo CD match a part on the server.
Lists are filtered by the server so that `minosctl` and a provider get the
console's answer. SQL `LIKE` is a trap (escaping, ASCII-only case folding in
SQLite), and the lists already filter in the hub.

## Decision

- Every list a person reads takes `q`, at most 200 characters: clusters,
  machines, changes, users, groups, role bindings, the audit log. Each
  white-space separated word must be a part of one text of the row, case
  ignored; `q` combines with other filters by AND and is bound into the
  cursor. The contract says per list which texts are searched, names shown
  beside ids included.
- Case is ignored by Unicode simple folding (`strings.EqualFold`); no
  length-changing folding (`ß`).
- One package, `internal/api/search`, used by the hub and the in-memory
  server before sorting and paging. No SQL `LIKE` or index until a list is
  measured slow.
- The console sends bare words as `q`; `key:value` words stay filters. An
  empty result says what matched nothing, with a Clear button.
- Measured: 1,000 machines, first page of 100, median 5.6-6.1 ms against the
  50 ms budget; a test holds the median to 50 ms.

## Consequences

- A part matches more than a word: `ready` finds "not ready".
- A searched list still reads its whole collection; the audit log walks far
  when a search matches little.
