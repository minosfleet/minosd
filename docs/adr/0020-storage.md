# 0020. Storage: SQLite without cgo, goose, sqlc, PostgreSQL later, marked tables

Date: 2026-11-21

Status: accepted.

## Context

The hub keeps a small store of its own
([ADR-0006](0006-one-binary-hub.md)): SQLite by default, PostgreSQL for high
availability. The binary is static, so the SQLite driver must not need cgo.
Every table must belong to one of the classes that minosd may keep
([ADR-0003](0003-a-layer-over-the-clusters.md)).

As of November 2026:
- `mattn/go-sqlite3` needs cgo; `ncruces/go-sqlite3` is cgo-free but
  pre-1.0, with one main author; `modernc.org/sqlite` (BSD-3-Clause) is
  cgo-free, v1.x, with about 6,000 importers listed on pkg.go.dev, but it
  too is maintained in a single-maintainer style.
- Published driver benchmarks use the rollback journal, not WAL; none
  covers our pattern.
- sqlc does not promise that one query set serves both SQLite and
  PostgreSQL; placeholders, upserts, JSON and time types differ.

## Decision

- **modernc.org/sqlite v1.62.0**, with WAL, one write connection and a pool
  of read connections.
- **Migrations with goose v3.29.0**, embedded SQL files, one directory per
  dialect.
- **Queries with sqlc v1.31.1**: one query set per dialect behind one Go
  interface, and one conformance suite run against SQLite and, later,
  PostgreSQL through pgx v5.
- **Every table is marked** "delivery copy", "cache" or "minosd-owned", and
  a schema test fails on a table that is not.

## Consequences

- A small installation needs no database server.
- PostgreSQL comes with high availability; the store interface and the
  shared conformance suite are there from the start.
- The schema test must be seen failing on a migration that adds an
  unmarked table.
- modernc's changelog announces a change to connection locking for its
  next release; the pin is re-read before it is raised.
- Our own write pattern is to be measured under WAL before relying on
  published numbers.
- Not built yet.

Later (2026-11-23): every connection to the SQLite file is opened with
`synchronous=FULL` and `fullfsync`, so a commit is synced to the disk
before it is acknowledged; the store was first built with
`synchronous=NORMAL`, which in WAL mode can lose the last commits in a
power loss. The agent link needs it
([ADR-0033](0033-agent-link-protocol.md)): a detached binding must not
come back after a crash. Measured on the development machine (macOS,
APFS, internal drive), commits of one row through the store, three
separate runs that did not agree closely: 4.4 to 9 ms a commit with both
settings, 0.08 to 2 ms with `synchronous=FULL` alone, 0.04 to 0.7 ms as
before. Nearly all of it is `fullfsync`, because the plain sync of macOS
does not wait for the drive. With one writing connection commits are not
grouped, so the store takes about one commit per sync: about 200 a second
there with both settings. The cost on Linux, where `fullfsync` does
nothing and the plain sync does wait, was not measured.

Later (2026-11-23): measured on Linux (ext4 on the virtual disk of a WSL2
machine): 1.1 ms a commit of one row, 4.9 ms a commit of 6.4 MiB; the
figures and what follows from them for the agent's reports are in
[ADR-0039](0039-snapshot-commits.md). `make commit-cost` measures it on
any disk.

Later (2026-11-24): the store's times are metrics,
`minosd_store_writer_wait_duration_seconds` and
`minosd_store_commit_duration_seconds`, and `make publish-load` measures
many clusters publishing at once. On the same Linux machine, clusters of
20 machines, 5 snapshots each, all agents at once: 1 cluster 153
publications a second; 10, 50 and 200 clusters 317, 313 and 311 a second,
a publication taking 35, 166 and 661 ms at the 95th percentile. The wait
for the writer stayed under 0.3 ms and a write transaction took 1.8 to
2.1 ms at the median, 4.7 ms at the 95th percentile with 200 clusters.
The queue forms before the store: the hub derives and writes the view of
one snapshot at a time ([ADR-0039](0039-snapshot-commits.md)), about
3.2 ms each there. Commits are not grouped; that is reconsidered when the
writer's wait passes 50 ms at the 95th percentile.

Later (2026-11-24): the queue before the store is measured as the wait
for a publication's turn ([ADR-0039](0039-snapshot-commits.md)). Grouping
commits is considered only when that wait passes its limit and the turns
held are then mostly the commit.

Later: the PostgreSQL dialect, its write lock and its connection string are
decided in [ADR-0049](0049-postgresql-store.md).
