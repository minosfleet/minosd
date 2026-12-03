# 0022. Permissions: one table, no access by default, tokens bound to their creator

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0019](0019-sign-in-and-permissions.md) names three roles, a scope of
all clusters or some, groups of the identity provider mapped to roles, and
hub-issued tokens. It does not say which role an operation of the API
needs, what a caller with a grant on some clusters is shown, or what a
token may do after its creator's rights have changed. The contract says in
one sentence what the roles are: viewer reads, operator also attaches,
detaches and refreshes, admin also manages access.

## Decision

- **One table** in the hub's code says what every operation of the
  contract needs. An operation that is not in it is refused for everyone,
  and a test fails when the table and the contract name different
  operations.
  - **Viewer** reads clusters, machines, health, differences, changes,
    operations, join tokens (which show no secret) and the event stream.
  - **Operator** also replaces, detaches and refreshes a cluster and
    manages its join tokens. Attaching a new cluster needs the role on the
    whole fleet, because a new cluster is in nobody's list yet.
  - **Admin of the whole fleet** manages users and role bindings and reads
    the audit log. An admin of some clusters is an operator of them and
    manages no access.
- **No access by default.** A person the identity provider signs in is made
  known to the hub and can do nothing until a role binding names them or a
  group they were in at their last sign-in.
- **One bootstrap admin** is named in the configuration by their subject at
  the issuer. The grant exists only while the setting does and is in no
  table.
- **A caller sees what its grants cover.** A cluster named in the path that
  the caller has no role on is answered 403, whether it exists or not. A
  machine, a change or an operation of such a cluster, asked for by its own
  id, is answered like one that is not there. Lists and the event stream
  leave such clusters out. Events about users, role bindings, tokens and the
  audit log go to admins of the fleet only.
- **Tokens:**
  - Only a person in a browser session creates a token; a token cannot
    create one, so that a leaked token cannot give itself successors.
  - A token is granted no more than its creator holds when it is made.
  - At every use a token allows what both it and its creator are granted at
    that moment. A removed role binding, a disabled or deleted user, takes
    effect on their tokens at once.
  - A person in a session reads and revokes the tokens they created; an
    admin of the fleet, everyone's. A token reads and revokes itself and no
    other, so that one that leaks cannot list or switch off the rest.
- **Groups are believed for a bounded time.** The role bindings of a
  person's groups count only while their last sign-in is younger than a
  setting (12 hours by default), for their sessions and for their tokens.
- **One credential per request.** A request that carries both a token and
  the session cookie is refused.
- **A refusal says nothing.** A 401 has one fixed detail and a 403 another;
  why is in the hub's log, with the id of the request.

## Consequences

- Terraform cannot yet create tokens with a token: managing tokens as a
  resource needs a decision on how a non-interactive caller may mint them.
- Groups are those of the last sign-in. A person removed from a group at
  the provider keeps the access of that group until they sign in again,
  and at most until that last sign-in is older than the setting; their
  tokens keep it exactly as long. While they hold it they can do what the
  role allows, which for an admin includes binding a role to themselves.
- A token for automation whose owner has access only through a group stops
  working when the owner has not signed in for that time. Automation needs
  a role binding that names its owner.
- A role binding or a token that names a deleted cluster keeps the id and
  grants nothing by it, because an id is never used again.
- The audit log is written after the call it records, as a separate write
  that does not end when the caller disconnects. If that write fails, the
  call may still have taken effect: the caller is answered 500 instead of
  what the call returned, and the failure is logged with the whole entry
  and counted in `minosd_audit_write_failures_total`.
- A refused call of a signed-in person who is granted nothing is not
  written to the audit log: anyone at the identity provider can be that
  person, and the log is never deleted from. It is logged and counted.

Later (2026-11-24): there are no differences to read any more; the
operation `listClusterDifferences` and its rule are gone ([ADR-0051](0051-no-comparison-of-machines-of-a-role.md)).

Later (2026-11-24): `listGroups`, the groups the hub has seen at sign-ins,
needs admin of the whole fleet, as users do ([ADR-0052](0052-groups-the-hub-has-seen.md)).

Later (2026-11-24): `createToken` needs a person, in a session or with a
token of the kind `login`; `exchangeLoginCode` takes no credential
([ADR-0053](0053-minosctl-login.md)).

Later (2026-11-25): nobody disables or deletes their own user, nobody
disables the bootstrap admin's user, and a start enables a disabled
bootstrap admin ([ADR-0054](0054-no-self-lockout.md)).

Later: 2026-12-03. Calls that change nothing (a text's check, format, a
revert's dry run) leave no audit entry, and an entry's actor is named:
[ADR-0097](0097-audit-names-and-checks.md).

Later: 2026-11-27. A role binding grants admin only on the whole fleet, and the user read carries what the user holds and from where: [ADR-0073](0073-a-users-access-and-where-it-comes-from.md).
