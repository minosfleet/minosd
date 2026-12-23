# 0055. A person's groups are read again through the provider's refresh token, held in memory

Date: 2026-11-25

## Context

The hub learned groups at sign-in only: a person removed from a group kept
its access until they signed in again or `--groups-max-age` (12 h) passed.
Rancher re-reads groups older than an hour; Grafana ends the session when
its refresh fails. OpenID Connect's `offline_access` gives a refresh token,
and a refresh may return a new ID token for the same subject. A refresh
token is a long-lived credential to the person's provider account.

## Decision

- The hub asks for `offline_access` when the provider lists it and
  `--oidc-offline-access` is true (the default). It keeps one refresh token
  per person, in memory only.
- A request whose groups were read `--groups-refresh` (1 h) ago or more
  refreshes them, outside any store write. The new ID token is verified as
  at sign-in and must name the same subject; groups are read by the same
  function and stamped `groups_read_at`, from which their validity now
  counts.
- An `invalid_grant` on an offline token, or an ID token for another
  subject or that does not verify, drops the person's groups and ends their
  sessions; their tokens keep the person's direct bindings.
- A failure (no answer, 5xx, store error) keeps the groups, bounded by the
  maximum age, and backs off from one minute to 15.
- One refresh per person at a time; requests wait at most three seconds.
- Kept ID and refresh tokens share one bounded memory (32 MiB, 20,000
  sessions).
- A refresh token the hub lets go is revoked at the provider's `https`
  revocation endpoint on the issuer's host, in the background.

## Consequences

- A group change reaches the hub at the first request after the refresh
  age while the hub holds a token, otherwise as before.
- On Keycloak since 26.1 an offline sign-in ends the SSO session: people
  type their password at the next sign-in.
- The hub holds, in memory, a credential to each signed-in person's
  provider account; nothing at rest does.

Later: 2026-12-22: an ID token that could not be checked, because the key
set could not be read, is a failure, not a refusal: the groups stay.
2026-12-23: refusing another replica's older sign-in ends nothing.
