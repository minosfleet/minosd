# 0071. Who saved an intent or asked for an apply is named by the user's e-mail or display name

Date: 2026-11-27

## Context

An intent's `savedBy` and an apply request's `requestedBy` and `canceledBy`
carried only an actor's kind and id, shown as `user us-…`. Names are in the
hub's user records, readable only by fleet admins
([0022](0022-permissions.md)). Letting everyone read users, or copying a
name into each object (stale, outliving a deleted user), were weighed and
refused.

## Decision

- `Actor` gains a read-only `name`: the user's e-mail from their last
  sign-in, else their display name, read from the user record at each read,
  on those three fields, to whoever may read the object.
- It is never stored, not even in an Idempotency-Key record. A gone user, a
  token, the hub and anonymous callers get none; clients show the id.
- It is as the provider sent it, unverified; clients show the id beside it.
- Audit entries keep the id only.

## Consequences

- Readers of a cluster's intent and requests learn the e-mail or name of
  the people who saved or applied there, and nothing else of them.
- A request made with a token is shown by the token's id.

Later: audit entries carry names too
([0097](0097-audit-names-and-checks.md)).
