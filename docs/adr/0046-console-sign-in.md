# 0046. The console signs in through one card and shows who is signed in in its status line

Date: 2026-11-24

Status: accepted. Refines [ADR-0044](0044-sign-out-and-cross-site-bodies.md)
and [ADR-0045](0045-who-am-i.md).

## Context

The console read the API without knowing whether anyone was signed in: a
hub without a session showed every screen with its reads failed. Five
states need a face: not signed in, signed in with roles, signed in with no
role, the hub unable to check, and signed out. Sign-in and sign-out are
top-level navigations, so a failure of either was shown by the browser as
raw problem details. The console's policy refused every form
(`form-action 'none'`), and a browser checks each redirect of a form
against that directive, so a sign-out form could not reach the provider.

## Decision

- The console reads `GET /me` before any screen. `401` shows one card with
  **Continue to sign-in**, a link to `/auth/login` with the current address
  as `return_to`. `503`, or no answer, shows **Try again** and never the
  sign-in. A `401` of any later read asks `/me` again.
- Who is signed in, the roles with scope (two clusters, then "and N
  more"), the session's end and **Sign out** live in the status line at
  every width. **Sign out** is a form that POSTs `/auth/logout` with no
  field.
- The console's policy allows forms to the hub (`form-action 'self'`) and
  to the issuer's origin, which the hub adds. Sign-out goes to the
  provider's `end_session_endpoint` only when it is on that origin;
  otherwise, and when the sign-out stays local, the browser goes to
  `/signed-out`, which says the provider may still have the person signed
  in. After the provider's own sign-out the browser comes back to `/`, and
  the console shows "Signed out" without that sentence.
- `/auth/login`, `/auth/callback` and `/auth/logout` answer a browser
  (`Accept: text/html`) with a short page of the same status and detail;
  a program still gets problem details.
- The console does not name the identity provider before sign-in: no read
  of the API says which it is to a caller without a session.

## Consequences

- No screen reads the API before the hub has said who the caller is; the
  first screen waits for that one small read.
- A provider whose sign-out endpoint is on another origin than its issuer
  is signed out of locally only: from their published configuration, not
  tried, Entra ID v1 issuers (`sts.windows.net`, sign-out on
  `login.microsoftonline.com`) and Amazon Cognito.
- Only the first hop is checked. A provider that sends the browser on from
  its own sign-out to a third origin (federated sign-out through Keycloak
  brokering, ADFS or Entra ID federation) is stopped by Chromium's
  `form-action` check on redirects (other browsers may not check them): the hub's session has ended, the
  upstream provider's may not have.
- An issuer given as an IPv6 address is not a valid host in a content
  security policy, so its sign-out redirect is refused; an IPv4 address
  may be refused too. Give the issuer a DNS name.
- The console tells "signed out at the provider too" from the page the
  browser comes back to, with a mark in the tab's session storage; where
  that storage is unavailable, the person sees the sign-in card instead.

Later: 2026-11-24, [ADR-0044](0044-sign-out-and-cross-site-bodies.md): a
failed `/auth/logout` no longer answers a browser with the short page; it
sends the browser to `/signed-out` with a word that names the failure, and
the console shows it.

Later (2026-11-24): `GET /auth/cli` starts a sign-in for `minosctl`, whose
callback shows a page with a link to the loopback and starts no session
([ADR-0053](0053-minosctl-login.md)).
