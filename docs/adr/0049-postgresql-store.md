# 0049. The PostgreSQL store: pgx under database/sql, one write lock, a connection string from a file

Date: 2026-11-22

## Context

[0020](0020-storage.md) fixes SQLite, with PostgreSQL through pgx for high
availability. The store promises that writes do not overlap; SQLite keeps
that with one writing connection, but replicas sharing a PostgreSQL
database have connections of their own, and singleton leases rely on it.
pgx v5 is the driver most Go programs use; v5.12.0 fixes two high
advisories of earlier versions.

## Decision

- pgx v5.12.0 behind `database/sql`, so sqlc's code has the same types as
  the SQLite dialect's.
- One write lock for every replica: each write transaction takes
  `pg_advisory_xact_lock` on one key first and runs at `READ COMMITTED`;
  reads are read-only `REPEATABLE READ`.
- The same schema in both dialects, held by a test; ordered text is
  `COLLATE "C"`; the audit log refuses `TRUNCATE`.
- Migrations by goose under its session lock.
- The connection string comes only from a file (`--store-dsn-file`); no
  error repeats it. The hub refuses to start with `PGPASSWORD` or
  `PGSSLPASSWORD` set.
- The suite runs against a real PostgreSQL 18 in a pinned container as part
  of `make check`.

## Consequences

- All writes are serialised, which fits an observing hub.
- Replicas share the API, sign-in, audit and jobs, not the agent link,
  which one replica serves. All replicas run one version; PgBouncer in
  transaction mode is not supported; an idle-in-transaction timeout of one
  minute keeps a stuck replica from holding the lock.
- The database is always the owner's component; the hub ships none.

Later: password and user from files, and the chart's PostgreSQL by host and
Secret ([0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md)).
