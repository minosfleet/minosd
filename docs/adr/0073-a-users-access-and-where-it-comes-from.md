# 0073. A user's access and where it comes from; admin only on the fleet

Date: 2026-11-27

Status: accepted. Refines [ADR-0022](0022-permissions.md),
[ADR-0052](0052-groups-the-hub-has-seen.md) and
[ADR-0054](0054-no-self-lockout.md).

## Context

The console told one person's rights three ways. For a bootstrap admin
with no role binding, the status line (from `/me`) said "admin on all
clusters", the user's page said "No access: no binding of their own or of
their groups", and the Access tab counted 0 admins of the fleet.

- The user read carried the user's groups but nothing of what they were
  granted, and the API did not say who the bootstrap admin was. The
  console worked the access out from the role bindings it read, so it
  could not see the bootstrap grant, and it could differ from the hub's
  own rule in other ways (groups no longer believed, bindings the hub
  ignores).
- The API accepted a role binding of `admin` with the scope `clusters`,
  while the console's form said admin is "on all clusters only". Such a
  binding gave nothing beyond `operator` on those clusters: every
  operation that needs admin (users, role bindings, groups, the audit log)
  needs it on the whole fleet. It read as more than it gave.

## Decision

- The user read (`getUser`, `listUsers`, and the answers of `createUser`
  and `replaceUser`) carries `access`: what the user holds now, each part
  with its `source` (`user`, `group` with the group's name, or
  `bootstrap`) and, for the first two, the role binding. It is computed by
  the same function that decides the user's requests, from the same
  believed groups, so the two cannot differ. It is empty for a disabled
  user. Unlike `/me`, a grant covered by another is listed too, so that a
  removal can be seen to leave the rest.
- A call reads the role bindings once and works out every user it shows
  from that read; a request's own credential check reads only the
  bindings of its caller and their groups.
- The user read also carries `bootstrapAdmin`. Both are visible to whoever
  may read users today (admins of the fleet), never to anyone else.
- A role binding grants `admin` only with the scope `fleet`. Creating or
  replacing one of `admin` on chosen clusters is refused with 422 and a
  detail that says to grant `operator` there.
- A binding of `admin` on chosen clusters already in the store grants
  nothing from now on. It is kept until removed or replaced, its read says
  `notInEffect: adminOnClusters`, the user's `access` leaves it out, and
  the hub logs it at warning once per process: at its start for every
  such binding in the store, with its subject and clusters. The caption is kept; the
  binding is what changes.
- The console's user page shows the access as a table (role, where, from
  where), with the bootstrap admin as a row that cannot be removed and a
  binding not in effect marked with its remove action. "No access" is said
  only when `access` is empty. The Access tab counts the bootstrap admin
  among the admins of the fleet, once, and says so.

## Options weighed

- Correct the caption instead (admin on chosen clusters is allowed). It
  would keep a binding whose name promises access management on a cluster
  and gives none; nothing in the roles needs it.
- Keep a stored admin-on-clusters binding working as operator there. It
  would silently reinterpret a stored grant, and the binding would gain
  rights the day a cluster-scoped admin right is added. Granting nothing
  is the stricter reading: whatever the hub does not accept it does not
  decide on, and the owner sees and removes it.
- Compute access in the console from the bindings and a new
  "who is the bootstrap admin" field. Two copies of the rule; the console
  is a client of the API and shows what the hub decides.

## Consequences

- A person whose only binding was `admin` on chosen clusters loses that
  access when the hub is upgraded. Their user page and the Access tab show
  the binding as not in effect. Replace it with `operator` on the same
  clusters to keep what it gave.
- Tokens are not changed: a token's own grant may still read `admin` on
  chosen clusters. It never allows more than its creator holds now, which
  for a role that needs the whole fleet is nothing extra.
- A bootstrap admin who has never signed in has no user, so the Access tab
  does not count them; `/me` and their first sign-in are unchanged.
- The fields are added to responses only: not a break of the contract.
