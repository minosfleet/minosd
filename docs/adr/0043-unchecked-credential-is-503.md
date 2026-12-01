# 0043. A credential the store could not check is answered 503, not 401

Date: 2026-11-24

Status: accepted. Refines [ADR-0022](0022-permissions.md).

## Context

Every call of the API presents a bearer token or the session cookie. The
hub looks the credential up in its store and records its use there. When
the store failed in that lookup (busy, full, an I/O error, a cancelled
request), the hub refused the credential, and the API answered 401, the
same as for an unknown, expired or revoked one.

That failed closed, and it told the caller something untrue: that its
credential is not valid. A browser may send a person to sign in again
during a database blip; a command-line client or a future Terraform
provider may discard a good token. A fault-injection sweep of the API
over every step of the store showed the 401 at each step of the
credential check. The agent link already answers `unavailable` (503) in
the same case.

## Decision

- The authenticator returns a distinct error, wrapping
  `httpapi.ErrUnavailable`, when it could not decide: the store failed
  while the credential was read, or while its use was recorded, or the
  request carries no place for the hub to record its caller (a handler
  built without it, a fault of the hub itself). The API
  answers it with 503 in the problem form, with a fixed detail; why it
  failed is only in the hub's log ("credential could not be checked").
- A request whose own client went away during the check is not the
  hub's failure: it is logged at debug level and answered 499, the
  status proxies use for a closed request, which no client reads and
  which is not counted as a 503. It is not let through either.
- Nothing is let through on that path. 503 is not acceptance: the request
  reaches no handler.
- What the store did decide stays as it was: no credential, an unknown,
  malformed, expired or revoked one, a disabled or removed user is 401;
  a valid credential without the right is 403.
- A credential that was revoked or ended between its lookup and the record
  of its use is refused (401), as before.
- A request with no accepted credential is not audited, whatever the
  status: the store is what failed, and the log stays closed to callers
  the hub does not know. It is not counted in
  `minosd_auth_refused_total`; it shows in `minosd_http_requests_total`
  with status 503.
- 503 is declared among the common errors of every operation in the
  contract.

## Consequences

- Clients can tell "try again" from "this credential is bad": retry a 503,
  re-authenticate only on 401.
- A long-lived event stream whose periodic re-check of the credential hits
  a store failure still ends; the client's next request then gets 503 or
  its answer, not a false 401.
- The fault sweep of the API requires 503 at every step of the credential
  check, and a test of the authenticator requires it at every step,
  including the record of use, for tokens and for sessions.
