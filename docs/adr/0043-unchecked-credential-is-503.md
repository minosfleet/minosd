# 0043. A credential the store could not check is answered 503, not 401

Date: 2026-11-24

## Context

When the store failed while looking a credential up or recording its use,
the hub refused it and answered 401, as for an invalid one. That failed
closed but told the caller something untrue: a browser may send a person to
sign in during a database blip, and a CLI or Terraform provider may discard
a good token. A fault-injection sweep showed the 401 at every step of the
check; the agent link already answers 503 there.

## Decision

- When the authenticator could not decide (the store failed reading or
  recording, or the hub has no place to record the caller) it returns an
  error wrapping `httpapi.ErrUnavailable`, answered 503 with a fixed detail;
  why is only in the log.
- A request whose client went away during the check is answered 499 and
  logged at debug.
- Nothing passes on that path; 503 is not acceptance.
- What the store did decide stays: unknown, expired, revoked, disabled is
  401; no right is 403.
- Such requests are not audited and not counted as refusals; they show in
  `minosd_http_requests_total` with 503. 503 is in the contract's common
  errors.

## Consequences

- Clients retry a 503 and re-authenticate only on 401.
- The API's fault sweep and the authenticator's tests require 503 at every
  step of the check.
