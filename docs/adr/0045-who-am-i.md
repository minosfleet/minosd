# 0045. Who am I: one read of the caller's identity, grants and end

Date: 2026-11-24

Status: accepted. Refines [ADR-0019](0019-sign-in-and-permissions.md) and
[ADR-0022](0022-permissions.md).

## Context

A client of the API could not ask who it is. The web interface needs it to
show who is signed in, `minosctl` to tell an owner what a token may do, and
a Terraform data source would need it to check its token. Comparable APIs
answer with the current user (GitHub and GitLab `GET /user`, 401 without a
credential), sometimes with what a token allows (GitLab
`GET /personal_access_tokens/self`, Vault `lookup-self`), and keep a
per-action check apart (Kubernetes `SelfSubjectReview` and
`SelfSubjectAccessReview`, Argo CD `can-i`).

## Decision

- One read, `GET /api/v1alpha1/me` (`getMe`), returns the caller's kind (a
  person with a session, or a hub-issued token), the user id, for a person
  the issuer, subject, name, e-mail and the groups that still count, for a
  token its id and description, the grants with their scopes, and when the
  credential ends. A grant another one covers (a role at least as high on
  every cluster it names) is left out: the list says what the caller may
  do; the role bindings say where it comes from. Three roles with two kinds of scope are small enough to
  state whole, so there is no per-action check until a client needs one.
- A token is not told its creator's name or e-mail: a token that may read
  nothing else must not learn more of its creator than the id that
  `getToken` already shows it.
- Every accepted credential may call it, also one granted nothing, so that
  a person can see they are signed in and hold nothing. Without one: 401;
  there is no anonymous answer.
- The answer is built from what the check of the credential read, in the
  same transaction; the handler reads nothing more. A store fault is
  therefore the check's 503 ([ADR-0043](0043-unchecked-credential-is-503.md)),
  and the answer is exactly what decides that request.
- It carries no credential: no session id, no token value, no token of
  the identity provider. Like every read it is not audited.
- `minosctl whoami` prints it, as text or as the API's JSON, with a token
  read from a file only its owner can read, over TLS only.

## Consequences

- The grants shown for a token are those it holds at that moment: they
  shrink with its creator's, as the check of every call already does.
- A session's idle time is counted from its last recorded use. The hub
  records a use at most once a minute, and a request that records one is
  told the end it gives; between recordings the end shown may be up to a
  minute early.
- The in-memory implementation, which has no sign-in, answers that every
  caller is one developer who is admin of the fleet.

Later (2026-11-24): an admin of the fleet reads the same groups, claim state
and count of other users in the user read, and the groups seen at
sign-ins in a list of their own: [ADR-0052](0052-groups-the-hub-has-seen.md).
