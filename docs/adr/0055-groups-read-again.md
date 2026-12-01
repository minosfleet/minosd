# 0055. A person's groups are read again through the provider's refresh token, held in memory

Date: 2026-11-25

Status: accepted. Refines [ADR-0019](0019-sign-in-and-permissions.md) and
[ADR-0022](0022-permissions.md).

## Context

The hub learned a person's groups at sign-in only. A person removed from a
group at the identity provider kept the group's access, by session and by
token, until they signed in again or until `--groups-max-age` (12 hours)
had passed.

Others: Vault and Argo CD read groups again only at the next login or
renewal; Rancher reads them again on a request when they are older than an
hour; Grafana checks at each refresh of its own token and ends the session
when that fails.

OpenID Connect gives the means: the scope `offline_access` asks for a
refresh token (Core 11); a refresh may return a new ID token whose `iss`,
`sub` and `aud` must be those of the sign-in (Core 12.2), and may return
none; a refused refresh is the OAuth error response, `invalid_grant` for a
refresh token that is invalid, expired or revoked (RFC 6749 5.2); a
provider may send a new refresh token, which replaces the old one
(RFC 6749 6). Dex v2.46.1 re-reads the person from its connector at each
refresh, rotates refresh tokens and answers `invalid_grant` for an expired
one.

A refresh token is a long-lived credential to the person's account at the
provider. Kept at rest, every person's would sit in the hub's store.

## Decision

- **What is asked.** The hub adds `offline_access` to the scopes of a
  sign-in when the provider's discovery document lists it in
  `scopes_supported` and `--oidc-offline-access` is true, the default.
  It does not send `prompt=consent`, which OpenID Connect Core 11 asks for
  with `offline_access` unless other conditions permit it: the owner's
  registration of the hub as a client is that condition, and the person
  would otherwise confirm at every sign-in. It keeps whatever refresh token the provider sends,
  for the browser and for `minosctl login` alike: one per person, from
  their newest sign-in. It is held in memory only, never in the store, a
  log, an error, an event or an answer of the API.
- **When.** A request of a person, by session or by token (also the
  periodic check of an open event stream), whose groups were read
  `--groups-refresh` (default 1 hour) or longer ago, refreshes them when
  this process holds a refresh token for the person. `--groups-refresh`
  must be below `--groups-max-age`; the hub refuses to start otherwise.
- **How.** The token endpoint is called outside any write of the store. The
  new ID token is verified as at sign-in (signature, issuer, audience,
  expiry) and must name the same subject. The groups are read from it by
  the same function as at sign-in, so the states of the groups claim stay
  one rule. They are written with a new time, `groups_read_at`; whether
  groups grant access is decided from that time, no longer from the last
  sign-in. A refresh token sent back replaces the one used.
- **The setting off.** With `--oidc-offline-access=false` the hub keeps
  the refresh token the code exchange gives and refreshes with it, and an
  `invalid_grant` on it only forgets it: such a token may be bound to the
  provider's own session (Keycloak's SSO idle time), whose end says nothing
  of the person. The groups then age out by `--groups-max-age`.
- **A refusal ends the sessions.** For a token got with `offline_access`:
  `invalid_grant`, or, for any token, an ID token for
  another subject or issuer, or one that does not verify: the person's
  groups are dropped (`groups_read_at` is cleared), every session of
  theirs ends, the refresh token is forgotten, and the hub logs it at info.
  The person's tokens stay, with the grants of the role bindings that name
  the person directly. The drop is a store write of its own time; when it
  fails, the refusal stays in memory with the token (which is not revoked
  before the drop is stored), and the person's next request, or the
  sweep, records it without asking the provider again.
- **A failure keeps the groups.** No answer, a 5xx, another OAuth error,
  or a store that fails to record new groups: the groups stay, still bounded by
  `--groups-max-age`; the hub logs a warning and does not ask the provider
  for this person again for a pause that doubles from one minute to 15. A
  refresh answered without an ID token keeps the groups and forgets the
  refresh token: the hub reads groups from ID tokens only.
- **Waiting.** At most one refresh per person is in flight. Requests wait
  for it until three seconds after it began, then go on with the groups
  the hub has; the refresh finishes in the background (it is bounded by the
  15-second limit of every request to the provider) for the next request.
  Waiting makes a group removed at the provider stop granting on the very
  request that found it stale; the three-second end keeps a hanging
  provider from holding requests, and it holds each person's requests once,
  not each in turn. A result is dropped when the person signed in again
  while the refresh was in flight, so that a refresh token a provider has
  just replaced cannot end the session being made.
- **The memory is bounded.** The ID tokens kept for sign-out and the
  refresh tokens are one memory: an ID token above 16 KiB or a refresh
  token above 8 KiB is not kept; one person keeps the ID tokens of their
  five newest sessions; all together hold at most 32 MiB and 20,000
  sessions. One person then holds at most 88 KiB, so filling the memory
  takes hundreds of people; when it is full, what comes next is not kept
  (that person signs out without a hint, and their groups end at the
  maximum age), and nobody already held loses anything. A session's entry
  goes at sign-out, when the same browser signs in again, and in a sweep
  every minute that forgets sessions past their lifetime or idle time,
  people deleted or disabled, and the refresh token of a person whom the
  store shows with no live session and no live token. Whether a person
  still needs their refresh token is always read from the store: the
  memory holds only their five newest sessions.
- **Revocation.** When the hub lets an offline refresh token go (a newer
  sign-in replaces it; the store shows no live session and no live token
  of the person, at sign-out or in the sweep), it revokes it at the discovery document's
  `revocation_endpoint` (RFC 7009, `token_type_hint=refresh_token`, the
  client authenticated as at the token endpoint), in the background, at
  most eight at once and 15 seconds each; a failure is a warning. An
  online token is not revoked: Keycloak's revocation removes the client
  from the token's session, and the session with its last client, which
  would end the person's SSO session.
- **No redirect is followed** by the requests that carry a credential in
  their body (the code exchange, a refresh, a revocation): a 307 or 308
  would re-send the code, the refresh token and the client secret to
  wherever it points. A redirect fails the sign-in, counts as an
  unreachable provider at a refresh, and leaves a token unrevoked.
  Discovery and the keys are fetched as before.
- **A waiting `minosctl login`** counts as in use: between the callback and
  the person's click no session and no token exist, and the token the
  click makes needs the refresh token.
- **The client secret** is sent to the token endpoint as the discovery
  document's `token_endpoint_auth_methods_supported` says, by HTTP basic
  authentication when it says nothing (its default): the library would
  otherwise try both ways on each failed request.

## Consequences

- A change of a person's groups reaches the hub at their first request
  after `--groups-refresh`, while the hub runs and holds a refresh token
  for them, with these exceptions, each still bounded by
  `--groups-max-age`: a provider that answers in more than three seconds
  (the change reaches the request after the answer); a provider that
  cannot be reached (the pause after a failure, up to 15 minutes, comes
  on top); a provider that answers without an ID token, or a refused
  token got without `offline_access` (the hub stops refreshing for the
  person). Otherwise (after a restart, on another replica, with a provider
  that gives no refresh token, for a person who signed in before this
  change) it reaches it at their next sign-in and at most
  `--groups-max-age` after the groups were last read, as before.
- Keycloak, `offline_access` on: an offline token for 30 days of quiet;
  since Keycloak 26.1 the SSO session made by such a sign-in is removed
  when the offline token is issued, so the person types their password
  at the next sign-in. A person without the role `offline_access` gets an
  ordinary token, whose refusal then ends their sessions.
- Keycloak, `offline_access` off: the SSO session stays; the ordinary
  refresh token ends with it (30 minutes idle, 10 hours at most, by
  default), so groups mostly age out by `--groups-max-age`, as before.
- An offline session at the provider outlives a restart of the hub, which
  forgets its tokens without revoking them, until the provider's own
  lifetime ends it.
- The hub now holds, in memory, a credential to each signed-in person's
  provider account. A process dump or a debugger attached to the hub can
  read it; nothing at rest can.
- People removed from the provider altogether stop at their next request
  after the refresh age, not after the maximum age.
- A refused refresh does not revoke the person's tokens.

Later: 2026-11-25. Whether a refresh token is held as an offline one (an
`invalid_grant` on it ends the person's sessions, and it is revoked when
the hub lets it go) is decided from the scopes the hub asked for, not
from what the provider granted. `offline_access` written in `oidc-scopes`
counts as asked also with `oidc-offline-access=false`, and a person
whom the provider gives an ordinary refresh token despite the request is
still treated as offline ([the hub](../hub.md#groups-read-again)).

Later (2026-11-26): the hub revokes at the `revocation_endpoint` only
when it is an `https` address, without user information, on the
issuer's host. A provider whose endpoint is on another host gets no
revocation: the token is not revoked, the hub logs a warning, and the
provider's offline session ends by its own lifetime
(`internal/auth/revoke.go`).
