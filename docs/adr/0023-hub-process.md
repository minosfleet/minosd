# 0023. The hub process: configuration, listeners, sign-in paths, sessions

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0016](0016-roles-and-scaling-seams.md) fixes one binary with roles and
"configuration from files and environment, secrets as files only".
[ADR-0019](0019-sign-in-and-permissions.md) fixes OpenID Connect in the hub
and an opaque session cookie, and [ADR-0020](0020-storage.md) the store.
What a person who runs the hub sets, and what a browser is sent to, were
not written down.

## Decision

- **Configuration.** Every setting is a flag, an environment variable
  (`MINOSD_` and the flag's name) or a key of a JSON file named by
  `--config`; a flag wins over the environment, which wins over the file.
  No setting takes a secret: the client secret of the identity provider and
  the TLS key are paths of files. JSON, because the standard library reads
  it strictly and a Helm chart writes it without a template language of its
  own.
- **A hub that serves the API always has sign-in.** Without the issuer, the
  client id and the public URL it does not start. There is no mode without
  authentication.
- **Two listeners.** The public one serves the API and sign-in. The other
  serves `/healthz`, `/readyz` and `/metrics` and is not meant to be
  reachable from outside.
- **Sign-in is three paths outside the API contract**, because a browser is
  sent to them and no program calls them: `GET /auth/login`,
  `GET /auth/callback`, `POST /auth/logout`.
  - A sign-in in progress (state, nonce, PKCE verifier) is kept in a
    `__Host-` cookie of the browser that started it, for ten minutes. The
    hub writes nothing for a caller it does not know.
  - The session is a random value in the cookie
    `__Host-minosd-session` (HttpOnly, Secure, SameSite=Lax); the hub keeps
    its SHA-256 hash. It lasts 12 hours at most and one hour without a
    request; both are settings.
  - The hub keeps no token of the identity provider. It reads who signed in
    from the ID token and drops the rest.
- **Cross-site requests** that would change something are refused by the
  browser's own report of where a request comes from (`Sec-Fetch-Site`, or
  `Origin` for a browser without it), for every path of the public
  listener. No GET changes anything.
- **Hub-issued values** (tokens, join tokens, sessions) are 256 random bits
  with a prefix that names their kind, kept as SHA-256 hashes.
- **The class of every table** ("delivery copy", "cache", "minosd-owned") is
  recorded in the database itself, in the table `table_classes`. The hub
  refuses to start on a schema with a table that is not recorded there.
- **Identifiers and version tags are random.** An identifier is never given
  to another object.
- **Singleton jobs** run under a lease in the store. A lease in Kubernetes
  can replace it behind the same interface.
- **Traces** are off unless an OTLP endpoint is set.

## Consequences

- The interface needs to know who is signed in and what they may do; the
  contract has no operation for that yet.
- The three sign-in paths are not in the OpenAPI document, so its gates do
  not cover them; their tests are those of the sign-in itself.
- Behind something that ends TLS, the hub serves plain HTTP and says so in
  its log: a browser accepts the cookies only over TLS.
- The event log of the stream is in the memory of one process. With the API
  and the jobs in separate processes, the end of an operation is not
  announced on the stream; forwarding between replicas comes with high
  availability.
- Observed changes are the hub's own history, marked "minosd-owned" like the
  audit log: no cluster needs them, and a wiped hub starts them again from
  its first snapshot. The current state is always recoverable; history is
  not.

Later: the hub keeps the ID token of a session in memory, for sign-out at
the provider; it still keeps no access or refresh token
([ADR-0044](0044-sign-out-and-cross-site-bodies.md), 2026-11-24).

Later: `/readyz` says ready only once the listeners serve, and the start's
waits for the store are bounded
([ADR-0065](0065-ready-when-serving.md), 2026-11-26).
