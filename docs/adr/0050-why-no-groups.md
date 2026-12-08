# 0050. Why a person has no groups

Date: 2026-11-24

## Context

The hub reads a person's groups from one ID-token claim
(`oidc-groups-claim`). A missing or oddly shaped claim gave no groups
silently: a group binding granted nothing and nobody could see why.
`groups` is not a standard claim. OpenID Connect defines distributed claims
(`_claim_names`, `_claim_sources`), which Entra ID uses when a person has
too many groups; fetching them would need a provider credential in the hub.

## Decision

- At each sign-in the hub classes the claim: `present` (a list of strings or
  one string; values that are not text, empty, longer than 255 bytes or past
  the first 200 are left out and counted), `absent` (missing or null),
  `distributed` (named in `_claim_names`: never fetched, and no value taken
  from the token either), or `malformed`.
- Only `present` gives groups. The state and the count are kept with the
  user and replaced at each sign-in.
- A sign-in whose claim was not plainly present is logged with the claim's
  name, state and counts, never a group name or the token.
- `GET /me` gives `person.groupsClaim` and `person.groupsLeftOut`.
- The installation guide explains each state; providers are documented,
  never special-cased in code.

## Consequences

- A missing scope can be told from a token too large for its groups without
  reading the token.
- People in too many Entra groups get none: the hub does not call Microsoft
  Graph.

Later: the user read carries them for admins
([0052](0052-groups-the-hub-has-seen.md)); a refresh replaces them too
([0055](0055-groups-read-again.md)).
