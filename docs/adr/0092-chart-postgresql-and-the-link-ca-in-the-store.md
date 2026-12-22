# 0092. The chart takes PostgreSQL by host and Secret; the link CA certificate is in the store

Date: 2026-12-02

## Context

The chart ran SQLite only, so it also refused separate roles and replicas,
though the hub takes PostgreSQL through a connection-string file
([0049](0049-postgresql-store.md)). Charts for external PostgreSQL (Bitnami,
Harbor, keycloakx, GitLab) take host, port, database and user as values and
the password from an existing Secret by key. A process without the agent link read the link CA
from a file only the gateway's volume holds, unchecked against the store.

## Decision

- The hub takes `--store-password-file` and `--store-user-file` beside
  `--store-dsn-file`: one value each, read at start, passed to the driver,
  never into the string; a second password source is refused.
- The chart takes `store.type: postgres` with host, port, database, user, an
  existing Secret by name and key, `sslMode` (`verify-full` by default), the
  server's CA, and other credential-free libpq parameters. It renders a
  password-free string into a ConfigMap and mounts only the chosen Secret
  keys. No PostgreSQL is bundled; nothing migrates SQLite.
- With PostgreSQL the chart runs the roles apart, with more `api` and
  `worker` replicas; `all` and `gateway` stay at one.
- The gateway records the link CA certificate (never the key) in the store
  with its fingerprint. Other processes read it there at each use, checked
  against the fingerprint; a file given to them must match it or they do
  not start.

## Consequences

- A changed password needs a pod restart: the chart cannot follow a Secret
  without `lookup`.
- API pods need no volume; a record changed outside the hub stops the
  gateway's and API processes' start and is not served.
- The database refuses a certificate column that is not a certificate or
  names a key, and any change beyond filling it once.

Later: 2026-12-22: the chart refuses the libpq parameters that pgx does not
act on (keepalives, sslcrl and others): pgx sends such a name to the server,
which refuses the connection.
