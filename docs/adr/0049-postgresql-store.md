# 0049. The PostgreSQL store: pgx under database/sql, one write lock, a connection string from a file

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0020](0020-storage.md) fixes SQLite as the store of the hub, PostgreSQL
through pgx for high availability, one query set per dialect behind one
interface, and one conformance suite for both. The interface promises that
writes do not overlap and that a read sees one consistent view and cannot
write. SQLite keeps those promises with one writing connection. Replicas of
the hub that share a PostgreSQL database each have their own connections,
so the promise must hold between processes. The leases of the singleton
jobs rely on it: a lease is read, then written, in one write.

As of November 2026, `jackc/pgx` v5 is the PostgreSQL driver most Go
programs use. Its v5.13.0 (2026-11-11) was eleven days old; v5.12.0
(2026-10-30) fixes two high advisories of earlier versions.

## Decision

- **pgx v5.12.0 as the driver of `database/sql`** (`pgx/v5/stdlib`), not
  pgx's own interface. The code sqlc generates then has the same Go types
  as the SQLite dialect's, and both convert to the store's rows without
  code of their own.
- **One write lock for every replica.** A write transaction takes a
  transaction-level advisory lock (`pg_advisory_xact_lock`, one fixed key)
  before its first statement; the server releases it when the transaction
  ends. Writes run at `READ COMMITTED`, whatever the database's default, so
  that each statement after the lock sees what the previous holder
  committed. Within one process, writes wait for each other first, so that
  waiting writes hold no connections. Reads are read-only `REPEATABLE READ`
  transactions.
- **The same schema in both dialects**, checked by a test that compares the
  tables, their classes, their columns, indexes, unique and foreign keys and
  triggers, and the number of their CHECK constraints (SQLite keeps no
  catalog of their conditions). Text the hub orders by is
  declared `COLLATE "C"`, so that PostgreSQL orders it as SQLite does. The
  audit log also refuses `TRUNCATE`.
- **Migrations by goose under its session lock**, so that replicas that
  start together migrate one after the other.
- **The connection string comes from a file** (`--store-dsn-file`), never
  from a flag or the environment: it usually holds a password. No error
  repeats it. With that setting the hub uses PostgreSQL; naming the SQLite
  file as well is refused.
- **The suite runs against a real server** in a container started by `make
  store-postgres-test`, from an image pinned by digest, as part of `make
  check`.

## Consequences

- `make check` needs Docker, on a developer's machine as in CI.
- The writes of all replicas are serialised. That fits an observing hub; a
  hub that must spread writes needs another design.
- A table created outside the first schema of the search path is not seen
  by the table-class check.
- Only PostgreSQL 18 is tested.
- The Helm chart does not offer PostgreSQL yet.

Later (2026-11-24): the hub does not start while `PGPASSWORD` or
`PGSSLPASSWORD` is set in its environment, even empty. pgx fills a missing
password from them, so a password could sit in the process environment,
readable from `/proc/<pid>/environ`, a pod's description or a crash dump,
although the connection string comes from a file for that reason. The
refusal names the variable, never its value, and points to the connection
string file or a password file (`passfile=`, `PGPASSFILE`).

Later (2026-11-24): several replicas share the API, sign-in, the audit log
and the jobs, not the agent link. Its sessions (whether one is live, so
whether a `Hello` is answered `Busy`), the snapshots being assembled, the
memory of the snapshots published last and the link CA's files belong to
one process, so the link is served by one replica until it is designed for
several. All replicas run one version (no rolling upgrade across a change
of the schema); PgBouncer in transaction mode is not supported (the
migrations hold a session lock); the hub sets
`idle_in_transaction_session_timeout` to one minute unless the connection
string sets it, so a replica stuck inside a write does not hold the lock
for good. The scope of an Idempotency-Key is stored as a SHA-256 digest,
because PostgreSQL text cannot hold the NUL byte the scope had. Errors of a
failed connection name no field of the connection string.

Later (2026-11-24): the database is always the owner's own component; the
hub and its chart ship no PostgreSQL, and the PostgreSQL image of the
Makefile serves the tests only. Behind PgBouncer the idle timeout must be
listed in its `ignore_startup_parameters` and set on the role. Changing
the scope of an Idempotency-Key to a digest leaves the scopes stored
before it unmatched: a create retried with the same key across that
upgrade, within the day keys are kept, makes a second object. Nothing was
released with the old form.

Later: the password and the user can come from files of their own, and the
chart takes PostgreSQL by host and an existing Secret
([ADR-0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md)).
