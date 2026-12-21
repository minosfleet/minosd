# 0022. Permissions: one table, no access by default, tokens bound to their creator

Date: 2026-11-22

## Context

[0019](0019-sign-in-and-permissions.md) names three roles, a scope, groups
mapped to roles and hub-issued tokens. It did not say which role each
operation needs, what a caller with a partial grant sees, or what a token
may do after its creator's rights change.

## Decision

- One table in the hub's code says what every operation needs; an
  operation not in it is refused for everyone, and a test fails when the
  table and the contract differ. Viewer reads; operator also changes,
  detaches and refreshes clusters (attaching needs the whole fleet); admin
  of the fleet manages users, bindings and the audit log.
- No access by default; one bootstrap admin is named in the configuration.
- A caller sees what its grants cover: a cluster without a grant is 403,
  its objects are answered as absent, lists and events leave it out.
- Tokens: only a person creates one; it is granted no more than its creator
  holds, and at each use allows what both hold then; it reads and revokes
  only itself.
- Groups count while the last sign-in is younger than a setting (12 hours).
- One credential per request; a refusal says nothing, the log says why.

## Consequences

- A person removed from a group keeps its access until the setting runs out.
- The audit write follows the call; if it fails the caller gets 500 and the
  failure is counted. Refusals of people granted nothing are not audited.

Later: `listGroups` ([0052](0052-groups-the-hub-has-seen.md)); `createToken`
for login tokens ([0053](0053-minosctl-login.md)); no self-lockout
([0054](0054-no-self-lockout.md)); admin only on the fleet
([0073](0073-a-users-access-and-where-it-comes-from.md)); checks not audited
([0097](0097-audit-names-and-checks.md)).

Later: groups are read again every hour, so a person removed from a
group loses its access then, not at the next sign-in ([0055](0055-groups-read-again.md)).
