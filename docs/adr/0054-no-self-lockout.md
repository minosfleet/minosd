# 0054. Nobody disables or deletes themselves; the bootstrap admin is the way back

Date: 2026-11-25

## Context

A disabled user is refused at every use, before the bootstrap admin's grant
is added. So a lone fleet admin could disable themselves and shut everyone
out, and a disabled bootstrap admin was shut out too; the only way back was
editing the database. Rancher and Gitea refuse such self-actions; recovery
elsewhere is an operator's act outside the API (Keycloak's
`bootstrap-admin`, Grafana's reset).

## Decision

- Disabling or deleting one's own user is refused with 409; a token counts
  as its creator. Changing one's own name stays allowed.
- Disabling the configured bootstrap admin's user, or creating it disabled,
  is refused with 409, naming the configuration as the place to remove it.
  Deleting it is allowed: it returns at the next sign-in.
- At start, a disabled bootstrap admin is enabled in one transaction with an
  audit entry (`enableBootstrapAdmin`, actor `system`) and a warning; its
  unexpired tokens work again, which the warning says.
- Removing the last fleet-admin binding stays allowed: groups make "last"
  uncertain; the bootstrap setting and a restart are the way back.
- 409 is added to `replaceUser` and `deleteUser`.

## Consequences

- A lone admin cannot lock everyone out through the API; removing their own
  binding still needs the configuration to recover.
- The hub does not let the API outvote its configuration.
