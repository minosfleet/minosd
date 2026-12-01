# 0052. The groups the hub has seen, and a user's groups in the user read

Date: 2026-11-24

Status: accepted. Refines [ADR-0045](0045-who-am-i.md) and
[ADR-0050](0050-why-no-groups.md).

## Context

A role binding names a group by the string the identity provider puts in
the groups claim, compared exactly, and the hub does not search the
provider's directory. An admin who writes a group's name has nothing to
check it against: a typing error, or a provider that sends paths or object
ids instead of names, gives a binding that grants nothing, without a word.
An admin who removes a person's binding cannot see what that person keeps
through their groups either: the groups of a sign-in were shown only to the
person themselves, in "who am I".

The hub already keeps, for each user, the groups of their last sign-in and
its time (the groups are replaced at each sign-in, in the same transaction
that writes the time). It believes them for `groups-max-age` after the
sign-in, and a disabled user is granted nothing.

## Decision

- `GET /api/v1alpha1/groups` lists the groups carried by users' last
  sign-ins: the name as the provider sent it, `users`, and `lastSignInAt`,
  the latest sign-in that carried it. It is built from the users and their
  groups in one read and is stored nowhere; no column or table was added.
- `users` counts what the group grants now: users who carry it, are not
  disabled, and signed in within `groups-max-age`. A group carried only by
  users who are disabled or signed in longer ago is still listed, with 0,
  so that a binding to it is not taken for a typing error.
- The list is read only. Groups belong to the provider; the hub learns of
  them only at a sign-in and has nothing to create, change or delete. A
  role binding may name a group that is not listed.
- The user read (one user, and the list) gains `groups`, `groupsClaim` and
  `groupsLeftOut`, read only and optional, with the meaning they have in
  "who am I": the groups of the last sign-in while it is younger than
  `groups-max-age`, an empty list after: the groups the hub would believe.
  A disabled user keeps the list, so that an admin sees what enabling the
  user would restore; until then those groups grant nothing.
- One function decides whether a sign-in's groups still count, for the
  credential check and for both reads, so that the API cannot show a group
  as granting what it does not. The API server takes `groups-max-age` from
  the credential check's settings and refuses to start without it.
- Both reads are for admins of the whole fleet only, as users are. Other
  people see their own groups in "who am I" and nobody else's.
- `namePrefix` is a filter of one value, like `pathPrefix`.

## Consequences

- The interface can suggest groups when a binding is written and warn when
  its group was never seen, and a user's page can say what stays through
  groups when a binding is removed.
- The hub keeps only each user's last sign-in, so a group dropped from
  every user's latest sign-in disappears from the list, and the time shown
  is the latest of the current carriers, not the last time it was ever
  seen.
- The list is computed at each read over every user's groups: bounded by
  the users of the hub times the 200 groups a sign-in keeps at most.
- Fields added to a response are not a break for clients; the gate on
  breaking changes says so.

Later: 2026-11-25. Groups are also read again through the provider's
refresh token, and the age that `groups-max-age` bounds is counted from
when the groups were last read, at a sign-in or a refresh; a refresh
replaces the groups this list and the user read show, while `lastSignInAt`
stays the time of the last sign-in
([ADR-0055](0055-groups-read-again.md)).

Later: 2026-11-27. A role binding grants admin only on the whole fleet, and the user read carries what the user holds and from where: [ADR-0073](0073-a-users-access-and-where-it-comes-from.md).
