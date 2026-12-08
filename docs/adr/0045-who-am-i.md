# 0045. Who am I: one read of the caller's identity, grants and end

Date: 2026-11-24

## Context

A client could not ask who it is: the console needs it to show who is
signed in, `minosctl` to say what a token may do, a future Terraform data
source to check its token. GitHub and GitLab answer `GET /user`; Vault and
GitLab also say what a token allows; Kubernetes keeps a per-action check
apart.

## Decision

- One read, `GET /api/v1alpha1/me` (`getMe`), returns the caller's kind (a
  person with a session or a hub token), user id, for a person issuer,
  subject, name, e-mail and groups that still count, for a token its id and
  description, the grants with their scopes (covered grants left out), and
  when the credential ends. Three roles are small enough to state whole: no
  per-action check until a client needs one.
- A token is not told its creator's name or e-mail.
- Every accepted credential may call it, also one granted nothing; without
  one, 401.
- The answer is built from what the credential check read, in the same
  transaction; a store fault is the check's 503
  ([0043](0043-unchecked-credential-is-503.md)).
- It carries no credential and is not audited.
- `minosctl whoami` prints it, with a token read from an owner-only file,
  over TLS only.

## Consequences

- A token's grants shrink with its creator's.
- A session's end shown may be up to a minute early (use is recorded once
  a minute).

Later: other users' groups and the groups seen at sign-ins
([0052](0052-groups-the-hub-has-seen.md)).
