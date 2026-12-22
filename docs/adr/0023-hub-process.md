# 0023. The hub process: configuration, listeners, sign-in paths, sessions

Date: 2026-11-22

## Context

[0016](0016-roles-and-scaling-seams.md), [0019](0019-sign-in-and-permissions.md)
and [0020](0020-storage.md) fix the binary, sign-in and store. What an
operator sets, and where a browser is sent, were not written down.

## Decision

- Every setting is a flag, a `MINOSD_` variable or a key of a JSON file
  (`--config`), in that order of precedence. No setting takes a secret: the
  client secret and the TLS key are file paths.
- A hub that serves the API always has sign-in; there is no mode without it.
- Two listeners: the public one (API, sign-in) and one for `/healthz`,
  `/readyz` and `/metrics`.
- Sign-in is three paths outside the contract: `GET /auth/login`,
  `GET /auth/callback`, `POST /auth/logout`. The sign-in in progress lives
  in a `__Host-` cookie for ten minutes; the session is a random value in
  `__Host-minosd-session` (HttpOnly, Secure, SameSite=Lax), hashed in the
  store, 12 hours at most and one hour idle.
- Cross-site changing requests are refused by `Sec-Fetch-Site` or `Origin`.
- Hub-issued values are 256 random bits with a kind prefix, stored hashed.
- Table classes are recorded in `table_classes`; the hub refuses a schema
  with an unrecorded table. Identifiers are random and never reused.
- Singleton jobs run under a lease; traces only with an OTLP endpoint.

## Consequences

- The sign-in paths are outside the OpenAPI gates; their own tests cover
  them. Behind a TLS terminator the hub says it serves plain HTTP.
- Observed changes are the hub's own history: a wiped hub starts them anew.

Later: the ID token kept in memory for sign-out
([0044](0044-sign-out-and-cross-site-bodies.md)); ready only when serving
([0065](0065-ready-when-serving.md)).

Later: 2026-12-22: a lease is over when it has not changed for its length,
measured by the replica that waits; the replicas' clocks are not compared.

Later: 2026-12-22: the hub looks at the files of its own TLS certificate
every 10 seconds and serves a renewed pair without a restart; attach links
made from then on carry its pin. A pair that cannot be used leaves the one
before and is logged. The agent link answers through `--drain-delay`, as
the public listener does; it used to stop at the signal.
