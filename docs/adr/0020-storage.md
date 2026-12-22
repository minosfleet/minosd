# 0020. Storage: SQLite without cgo, goose, sqlc, PostgreSQL later, marked tables

Date: 2026-11-21

## Context

The hub keeps a small store of its own ([0006](0006-one-binary-hub.md)):
SQLite by default, PostgreSQL for high availability. The binary is static,
so the SQLite driver must not need cgo, and every table must belong to a
class minosd may keep ([0003](0003-a-layer-over-the-clusters.md)).
`modernc.org/sqlite` is cgo-free, v1.x and widely imported, though kept in a
single-maintainer style; sqlc does not promise one query set for both
dialects.

## Decision

- modernc.org/sqlite with WAL, one write connection and a pool of readers.
- Migrations with goose, embedded, one directory per dialect.
- Queries with sqlc, one query set per dialect behind one Go interface, and
  one conformance suite run against every dialect.
- Every table is marked "delivery copy", "cache" or "minosd-owned"; a
  schema test fails on a table that is not.

## Consequences

- A small installation needs no database server.
- Commits use `synchronous=FULL` and `fullfsync`, so a detached binding
  cannot come back after a crash ([0033](0033-agent-link-protocol.md)).
  Measured: 4-9 ms a commit on macOS, 1.1 ms on Linux ext4; `make
  commit-cost` measures any disk.
- The store's times are metrics; `make publish-load` measured about 310
  publications a second from 10 to 200 clusters, the queue forming before
  the store. Commits are grouped only when the wait for a publication's
  turn passes its limit ([0039](0039-snapshot-commits.md)).

Later: the PostgreSQL dialect ([0049](0049-postgresql-store.md)).

Later: 2026-12-22: a hub does not start on a database whose schema is
newer than it knows, and changes nothing in it. A replica of the old
version that restarts during a rolling upgrade on PostgreSQL waits, by
restarts, for its replacement.
