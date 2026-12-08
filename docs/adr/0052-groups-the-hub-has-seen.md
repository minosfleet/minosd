# 0052. The groups the hub has seen, and a user's groups in the user read

Date: 2026-11-24

## Context

A role binding names a group by the exact string the provider sends; the
hub searches no directory. An admin had nothing to check a name against (a
typo, or a provider sending ids, grants nothing silently), and could not see
what a person keeps through groups. The hub already keeps each user's groups
of the last sign-in and its time.

## Decision

- `GET /api/v1alpha1/groups` lists the groups carried by users' last
  sign-ins, with `users` (those it grants now: not disabled, within
  `groups-max-age`) and `lastSignInAt`; computed at read, stored nowhere. A
  group whose carriers no longer count is listed with 0.
- The list is read only: groups belong to the provider. A binding may name
  an unlisted group.
- The user read gains `groups`, `groupsClaim` and `groupsLeftOut`, with
  their meaning in "who am I"; a disabled user keeps the list.
- One function decides whether a sign-in's groups count, for the credential
  check and both reads.
- Both reads are for fleet admins only.

## Consequences

- The interface can suggest groups and warn about one never seen.
- A group dropped from every user's latest sign-in disappears from the list.
- The read is bounded by users times 200 groups.

Later: groups are read again through refresh tokens and counted from the
last read ([0055](0055-groups-read-again.md)); admin only on the fleet, and
where a user's access comes from
([0073](0073-a-users-access-and-where-it-comes-from.md)).
