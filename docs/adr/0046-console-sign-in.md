# 0046. The console signs in through one card and shows who is signed in in its status line

Date: 2026-11-24

## Context

The console read the API without knowing whether anyone was signed in.
Five states needed a face: not signed in, signed in with roles, with no
role, the hub unable to check, signed out. Failures of the sign-in paths
showed as raw problem details, and the policy's `form-action 'none'` kept a
sign-out form from reaching the provider.

## Decision

- The console reads `GET /me` before any screen. 401 shows one card,
  **Continue to sign-in**, with the current address as `return_to`; 503
  shows **Try again**, never sign-in.
- Who is signed in, roles, the session's end and **Sign out** (a form POST
  to `/auth/logout`) live in the status line.
- The policy allows forms to the hub and to the issuer's origin. Sign-out
  goes to the provider's endpoint only on that origin; otherwise the browser
  lands on `/signed-out`, which says the provider may still hold the
  session.
- The sign-in paths answer a browser with a short page, a program with
  problem details.
- The console does not name the provider before sign-in.

## Consequences

- The first screen waits for one small read.
- Providers whose sign-out endpoint is on another origin (Entra ID v1,
  Cognito) are signed out locally only; federated chains beyond the first
  hop may be stopped by Chromium.
- An issuer given as an IP address cannot be in the policy: give it a DNS
  name.

Later: a failed sign-out goes to `/signed-out` with a word
([0044](0044-sign-out-and-cross-site-bodies.md)); `GET /auth/cli` for
`minosctl login` ([0053](0053-minosctl-login.md)).
