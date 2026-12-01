# 0079. A list's search: words found as parts of the row, ignoring case, matched in the hub

Date: 2026-11-29

Status: accepted. Builds on [ADR-0005](0005-api-first.md) and
[ADR-0008](0008-web-interface.md).

## Context

A list's filter took a bare word as the list's own exact field: typing
`13` in the clusters' filter found nothing although `minosd-stand13` was
listed. People type a part of what they see, in whatever case. Comparable
consoles match a part on the server: Rancher's API has a substring
operator, Grafana's search takes "any partial string match" ignoring case,
Argo CD matches a part of the name. Lists are filtered by the server, so
that `minosctl` and a future Terraform provider get the same answer as the
console.

SQL `LIKE` is the obvious tool and a known trap: its wildcards must be
escaped, SQLite folds case for ASCII only, and a trigram index does not
serve a `LIKE` with `ESCAPE`. The lists already read their whole
collection and filter, sort and page in the hub.

## Decision

- Every list a person reads row by row takes `q`, an optional string of at
  most 200 characters: clusters, the machines of the fleet and of a
  cluster, changes, users, groups, role bindings and the audit log. Its
  words, separated by white space, must each be found as a part of one
  text of the row, ignoring case; `q` combines with the other filters by
  AND and is bound into the cursor like them. The contract says per list
  which texts are searched: what the row shows, with the names shown
  beside ids (a cluster's, a user's).
- Case is ignored by Unicode's simple case folding, the folding of Go's
  `strings.EqualFold`: `Ä` finds `ä`, `Σ` finds `ς`. A folding that
  changes the length (`ß` and `ss`) is not made.
- The match is one package, `internal/api/search`, used by the hub and by
  the in-memory server on the rows the list has read, before sorting and
  paging. No SQL `LIKE`, no full-text index until a list is measured slow.
  The names beside ids are read only when there is a `q`.
- The console sends a filter's bare words together as `q`; `key:value`
  words stay filters, with `name:` (clusters) and `host:` (machines) for a
  whole name, and `key=value` in the clusters' filter stays a label
  requirement. A filter that matches nothing says
  `No <things> match "<query>"` with a Clear button. The match is not
  highlighted.
- Measured on the project's test machine (Linux, through the conformance
  harness, the hub with its SQLite store, over HTTP): 1,000 machines in
  five clusters, the first page of 100, median of 21 requests: 5.9 ms
  without a search, 6.1 ms for `q=0-1` and 5.6 ms for
  `q=WORKER fleet-4`, against the interface's budget of 50 ms for a
  filter. `TestASearchOfAThousandMachines` holds the median to 50 ms.

## Consequences

- `minosctl`'s one list, `minosctl token list`, reads a list that takes no
  `q` (tokens are not searched); a list command of a searched list takes
  `--search` for it when one is written.
- Searching a part matches more than an exact word: `ready` finds
  "not ready" too. The exact filters remain for that.
- A list with a search still reads its whole collection; the audit log,
  read in batches until a page is full, walks far when a search matches
  little, as any filter of it does.
