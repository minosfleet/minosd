# 0071. Who saved an intent or asked for an apply is named by the user's e-mail or display name

Date: 2026-11-27

Status: accepted. Refines [ADR-0022](0022-permissions.md),
[ADR-0057](0057-cluster-intent.md) and [ADR-0067](0067-apply-requests.md).

## Context

An intent's `savedBy` and an apply request's `requestedBy` and
`canceledBy` carry an actor's kind and id only. The console showed them as
`user us-…`, which tells a person nothing. The user's e-mail address and
display name are in the hub's record of the user, but users are read
through the API only by an admin of the whole fleet
([ADR-0022](0022-permissions.md)), so a viewer or operator of a cluster
cannot turn the id into a name.

Weighed: letting every signed-in caller read users (shows every person of
the hub to anyone, with their groups); a name copied into the intent or the
request when it is made (stored with the object, stale when the record
changes, and outliving a deleted user).

## Decision

- `Actor` gains a read-only `name`: the user's e-mail address from their
  last sign-in, else their display name, read from the hub's record of the
  user at the read. It is given on an intent's `savedBy` and an apply
  request's `requestedBy` and `canceledBy`, to whoever may read that
  object.
- It is never stored, neither with the object nor in an Idempotency-Key
  record: a replay reads it again. A changed record is read anew; a user
  the hub no longer has, a user with neither field, a token, the hub
  itself and an anonymous caller get none, and a client shows the id.
- It is as the identity provider sent it; the hub does not check
  `email_verified`. A client shows the id beside the name, so that a person
  who set another's e-mail at their provider is still told apart.
- Audit entries keep the id only, as before.

## Consequences

- A reader of a cluster's intent or apply requests learns the e-mail
  address or display name of the people who saved or applied it there,
  and nothing else of them. Everyone who can read those objects already
  works on that cluster.
- A request made with a token is still shown by the token's id.
- An Idempotency-Key replay answers with the name as it is at the replay;
  the rest of the answer is the first one.
