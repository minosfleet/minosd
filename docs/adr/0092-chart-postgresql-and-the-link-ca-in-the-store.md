# 0092. The chart takes PostgreSQL by host and Secret; the link CA certificate is in the store

Date: 2026-12-02

Status: accepted. Builds on [ADR-0049](0049-postgresql-store.md),
[ADR-0037](0037-link-ca-on-the-data-volume.md) and
[ADR-0091](0091-link-ca-read.md).

## Context

The chart is the main way to install the hub, and every setting of the hub
was a value of it except the store: it ran SQLite only, so it also refused
separate roles and more replicas. The hub already takes PostgreSQL through
a file with a connection string (ADR-0049), and refuses a password in its
environment.

Charts that connect to an external PostgreSQL (Bitnami's `externalDatabase`,
Harbor, keycloakx, Nextcloud, GitLab) take the host, port, database and user
as values and the password from an existing Secret by key, often the user
too; the Secrets PostgreSQL operators create hold the user under `username`
(CloudNativePG, Zalando) or `user` (Crunchy PGO). A password written into a
connection string by a template breaks on quotes, slashes and spaces.

A process that does not serve the agent link read the link CA certificate,
for attach links and `GET /link-ca`, from a file that only the gateway's
volume holds, and nothing compared a file it was given with the CA the
store records.

## Decision

- The hub takes `--store-password-file` and `--store-user-file`, with
  `--store-dsn-file` only: each file holds that one value, read once at
  start; one line end is taken off. The values go to the driver's
  configuration, not into the text of the string. A password file is
  refused when the string already gives a password, in its text or through
  a password file. No value is in an error or a log line.
- The chart takes `store.type: postgres` and `store.postgres`: host, port,
  database, user, an existing Secret by name with a password key and an
  optional user key, `sslMode` (`verify-full` by default), the server's CA
  from one key of a Secret or a ConfigMap, and other libpq parameters that
  carry no credential. It renders a connection string without a password,
  every value quoted as libpq reads it, into a ConfigMap with its checksum on
  the pods, and mounts only the chosen keys of the Secrets, mode 0440. No
  password is a value; no PostgreSQL is bundled; nothing moves a SQLite
  store into PostgreSQL.
- With PostgreSQL the chart runs the roles apart and more replicas of `api`
  and `worker`; `all` and `gateway` run one replica (the link is one
  process). Only a pod that serves the link gets the data volume. The
  strategy stays `Recreate`: there is no rolling upgrade across a change of
  the schema.
- The gateway records the link CA certificate (public, never the key) in
  the store beside its fingerprint, and fills it once in a record of an
  earlier version. A process without the gateway reads it from there at
  each use, checked against the fingerprint, and waits for it while it is
  not there;
  a certificate file given to such a process must be exactly one plain CA
  certificate with the recorded fingerprint, or it does not start.

## Consequences

- An install names a database the way other charts do, and the operator's
  own Secret works as it is.
- A changed password takes a restart of the pods: the chart cannot follow a
  Secret it does not render without `lookup`, which `helm template` and
  GitOps tools cannot run. The notes give the commands.
- API pods need no volume and no file of the link CA. They read the
  record at each use and serve only what it holds then, so a link CA
  started over on purpose is never served in its old form; a file given to
  one is served only while the record names it. A record changed outside
  the hub to hold another certificate stops the gateway's start and an API
  process's start, and API processes already running refuse to serve it;
  the worker never reads it.
- The API pods are given the link's public address too: they name it in
  every attach link.
- The database refuses a certificate column that is not PEM of a
  certificate or that names a private key, and any change of the record
  besides filling an empty certificate once.
