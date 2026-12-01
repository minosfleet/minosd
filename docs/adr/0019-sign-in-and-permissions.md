# 0019. Sign-in and permissions: OIDC in the hub, a cookie session, roles, hub-issued tokens, audit

Date: 2026-11-21

Status: accepted.

## Context

People sign in to the web interface; `minosctl` and, later, a Terraform
provider need non-interactive access. Owners already run an identity
provider. The interface and the API are served by the same binary from one
origin. RFC 10017 (BCP 212, OAuth 2.0 for Browser-Based Applications,
August 2026) describes a backend-for-frontend: a server component holds the
tokens, and the browser holds only a session cookie.

## Decision

- **OpenID Connect against the owner's identity provider, done in the
  hub** as the backend of the browser application: the authorization code
  flow with PKCE. The browser holds only an opaque session cookie, never a
  token.
- **Libraries:** coreos/go-oidc v3.21.0 with golang.org/x/oauth2. No Dex is
  embedded; an owner may put one in front of their own provider.
- **Roles:** viewer, operator and admin, scoped to all clusters or to some.
  Identity-provider groups map to roles; the default is no access.
- **Hub-issued tokens for `minosctl` and Terraform:** stored hashed, shown
  once, always with an expiry, revocable.
- **An append-only audit log.**

## Consequences

- Requests from the browser rely on the session cookie, so the hub
  protects them against cross-site request forgery; requests with a token
  carry no cookie.
- Reading any resource never returns a token
  ([ADR-0005](0005-api-first.md)).
- Not built yet.

Later: sign-out, the provider's sign-out, request bodies and the return
path of sign-in are settled in [ADR-0044](0044-sign-out-and-cross-site-bodies.md)
(2026-11-24).

Later: a caller reads who it is and what it may do with `GET /api/v1alpha1/me`
([ADR-0045](0045-who-am-i.md)).

Later (2026-11-24): `minosctl login` signs a person in through the browser
and ends in a token of the kind `login` ([ADR-0053](0053-minosctl-login.md)).

Later (2026-11-25): nobody disables or deletes their own user, nobody
disables the bootstrap admin's user, and a start enables a disabled
bootstrap admin ([ADR-0054](0054-no-self-lockout.md)).
