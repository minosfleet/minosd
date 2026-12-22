# 0044. Sign-out ends the session in the store first and then at the provider; bodies are JSON only

Date: 2026-11-24

## Context

The sign-in of [0019](0019-sign-in-and-permissions.md) was checked against
faults other projects had: a sign-out that removes the cookie but leaves the
session valid (the hub did this when its store failed); no sign-out at the
provider (OpenID Connect RP-Initiated Logout); cross-site requests with
bodies a browser sends without a preflight; and a sign-in return path that
leads off the site.

## Decision

- Sign-out deletes the session in the store first and only then removes the
  cookie; if the store fails it answers 503 and keeps the cookie.
- When discovery advertises an https `end_session_endpoint`, sign-out
  redirects there with `id_token_hint` and the hub's public URL as the
  return; otherwise it is local. The ID token is kept in memory only,
  bounded, and given out once, at sign-out.
- Every changing method refuses with 415 a body that is not
  `application/json`, before reading it; a request without a body may carry
  any type, so an HTML form can sign out.
- A sign-in returns only to a local path that stays one slash, without `//`,
  dot segments, backslashes or control characters at every step of undoing
  its percent-encoding; anything else goes to `/`.
- Role bindings are read at every request; groups count for
  `--groups-max-age` after a sign-in.

## Consequences

- Sign-out answers 303; a page signs out with a form POST.
- The ID token passes through the browser once, as the specification needs.
- After a restart, or on another hub process, the provider asks the person
  to confirm.

Later: a local sign-out goes to `/signed-out`, the provider's endpoint only
on the issuer's origin ([0046](0046-console-sign-in.md)); a failed sign-out
is shown there with a fixed word.

Later (2026-12-13): without the ID token (after a restart, or on another
hub process) the hub sends `client_id` alone, without the return: Dex
answers a return without `id_token_hint` with an error page when it
holds no session. The provider keeps the browser on its own page.

Later: 2026-12-22, a body that is not UTF-8 or goes on after its JSON
value is a 400 before the sign-in, not kept changed or in part.
