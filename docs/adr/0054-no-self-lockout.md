# 0054. Nobody disables or deletes themselves; the bootstrap admin is the way back

Date: 2026-11-25

Status: accepted. Refines [ADR-0019](0019-sign-in-and-permissions.md) and
[ADR-0022](0022-permissions.md).

## Context

A user marked disabled is refused at sign-in and at every use of a session
or token, before the bootstrap admin's grant is added. So a person could
disable their own user, and a person who was the only admin of the fleet
then shut everyone out; and a disabled bootstrap admin was shut out too.
The only way back was an edit of the database.

Others guard a person against themselves: Rancher refuses deactivating or
deleting oneself, Gitea refuses deleting oneself. A guard on the last admin
is rare and partial elsewhere. Recovery is an operator's act outside the
API: Rancher's `ensure-default-admin`, Keycloak's `kc.sh bootstrap-admin`,
Grafana's command-line reset.

## Decision

- `replaceUser` with `disabled: true` on the caller's own user, and
  `deleteUser` of the caller's own user, are refused with 409 and a detail
  that says why. A token acts for the user who created it and counts as
  that user. Changing one's own display name stays allowed.
- `replaceUser` with `disabled: true` on the user of the configured
  bootstrap admin (the same issuer and subject as the hub's configuration)
  is refused with 409; the detail says to remove the bootstrap admin from
  the hub's configuration instead. So is `createUser` with `disabled:
  true` for that issuer and subject, so that deleting the user and
  creating it again disabled is not a way around it. Deleting that user is
  allowed: it is created again at the next sign-in. When the bootstrap
  admin disables themselves, this is the detail they get.
- When the hub starts with a bootstrap admin whose user is disabled in the
  store, it enables that user before it serves anyone: one transaction
  that changes the user and adds an audit entry (`enableBootstrapAdmin`,
  actor `system`), a warning in the log, and the user's event. Nothing
  happens when the user is absent or enabled. A store that cannot be read
  or written keeps the hub from starting. Disabling a user ends their
  sessions and keeps their tokens, which stop working while the user is
  disabled; enabling the user at start makes that user's unexpired tokens
  work again. The warning says so; revoke them after signing in if the
  user was disabled because a token leaked.
- Removing or demoting the last role binding of a fleet admin stays allowed.
  Groups make "the last" uncertain (a group binding may hold nobody), and a
  refusal would not cover a provider that drops the person. Setting the
  bootstrap admin and restarting is the way back.
- 409 is added to the responses of `replaceUser` and `deleteUser` (`createUser`
  already had it): an added response, not a break of the contract.

## Consequences

- A lone fleet admin cannot shut out everyone through the API. They can
  still remove their own role binding; the way back then needs access to
  the hub's configuration.
- Whoever can change the hub's configuration can make themselves an admin.
  That was already so; the start-up now also undoes a disable.
- A person who wants another admin's user disabled asks that admin to
  remove the bootstrap setting; the hub does not let the API outvote its
  configuration.
- The in-memory development server has one caller whose user is never in
  its store, so it has no self-refusal to make.
