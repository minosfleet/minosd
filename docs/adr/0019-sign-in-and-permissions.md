# 0019. Sign-in and permissions: OIDC in the hub, a cookie session, roles, hub-issued tokens, audit

Date: 2026-11-21

## Context

People sign in to the web interface; `minosctl` and a later Terraform
provider need non-interactive access. Owners already run an identity
provider. The interface and the API share one origin. RFC 10017 (OAuth 2.0
for Browser-Based Applications, August 2026) describes a
backend-for-frontend: the server holds the tokens, the browser a cookie.

## Decision

- OpenID Connect against the owner's provider, done in the hub as the
  browser application's backend: code flow with PKCE; the browser holds only
  an opaque session cookie.
- coreos/go-oidc with golang.org/x/oauth2; no embedded Dex.
- Roles viewer, operator and admin, scoped to all clusters or some;
  provider groups map to roles; the default is no access.
- Hub-issued tokens for `minosctl` and Terraform: stored hashed, shown
  once, always expiring, revocable.
- An append-only audit log.

## Consequences

- Cookie requests are protected against cross-site request forgery; token
  requests carry no cookie. No read returns a token.

Later: sign-out and cross-site bodies ([0044](0044-sign-out-and-cross-site-bodies.md));
`GET /me` ([0045](0045-who-am-i.md)); `minosctl login`
([0053](0053-minosctl-login.md)); no self-lockout
([0054](0054-no-self-lockout.md)).

Later: groups are read again without a new sign-in ([0055](0055-groups-read-again.md)).
