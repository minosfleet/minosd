# 0050. Why a person has no groups

Date: 2026-11-24

Status: accepted. Refines [ADR-0019](0019-sign-in-and-permissions.md) and
[ADR-0045](0045-who-am-i.md).

## Context

The hub reads a person's groups from one claim of the ID token, named by
`oidc-groups-claim`. A claim that was missing or had an unexpected shape
gave no groups, silently: a role binding to a group then granted nothing,
and neither the person nor the operator could see why.

`groups` is not a standard claim of OpenID Connect: its name and the scope
that brings it are settings of each provider. The standard does define
aggregated and distributed claims (OpenID Connect Core 1.0, section
5.6.2): the token names a claim in `_claim_names` and says in
`_claim_sources` where to fetch it. Microsoft Entra ID does this for groups
when a person is in more groups than fit in a token. Fetching such a claim
would need the hub to hold a credential to the provider's API and to call
it at each sign-in. For the UserInfo response the standard says a claim
that is not returned is omitted, not sent as null (5.3.2); the hub applies
the same reading to the ID token.

## Decision

- At each sign-in the hub classes the configured claim:
  - `present`: a list of strings or one string. Values that are not text,
    are empty, longer than 255 bytes, or past the first 200 are left out
    and counted.
  - `absent`: no such claim, or the claim is null.
  - `distributed`: `_claim_names` names the claim. The hub never fetches
    it, and takes no value of the claim from the token itself either: it
    cannot tell which of the two is the provider's list, and fewer groups
    can only take access away.
  - `malformed`: anything else.
- Only `present` gives groups. The state and the count are kept with the
  user, replaced at each sign-in, and held by the database to the four
  states and a count of zero or more.
- A sign-in whose claim was not plainly present is logged at info with the
  claim's name, the state and the counts: never a group's name and never
  the token.
- `GET /api/v1alpha1/me` gives them as `person.groupsClaim` and
  `person.groupsLeftOut`. Both are absent for a person who has not signed
  in since the hub began to keep them. The enum is open, as every enum of
  a response.
- The installation guide says what each state means and what to change at
  the provider. Providers are documented, never special-cased in code.

## Consequences

- A person, or an admin reading the log, can tell a missing scope from a
  token too large for its groups without reading the token.
- The state describes the last sign-in. When its groups stop counting
  (`groups-max-age`) the state stays `present` while the list is empty.
- People in too many Entra groups get no groups until the provider sends
  fewer: the hub does not call Microsoft Graph.

Later (2026-11-24): the user read carries `groupsClaim` and `groupsLeftOut`
too, for admins of the fleet: [ADR-0052](0052-groups-the-hub-has-seen.md).

Later: 2026-11-25. A refresh of the groups through the provider's refresh
token also replaces the state and the count, so they describe the last
read of the groups, at a sign-in or a refresh
([ADR-0055](0055-groups-read-again.md)).
