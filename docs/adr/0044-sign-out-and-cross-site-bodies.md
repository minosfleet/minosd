# 0044. Sign-out ends the session in the store first and then at the provider; bodies are JSON only

Date: 2026-11-24

Status: accepted. Refines [ADR-0019](0019-sign-in-and-permissions.md).

## Context

Before the API gains a "who am I" read and the interface a sign-in page,
the sign-in of ADR-0019 was checked against faults other projects had:

- A sign-out that removes the browser's cookie but leaves the session
  valid on the server. The hub removed the cookie before it deleted the
  session, and answered 500 when the store failed, with the session left
  valid.
- No sign-out at the identity provider: OpenID Connect RP-Initiated Logout
  1.0 lets a client send the browser to the provider's
  `end_session_endpoint`; with `id_token_hint` the provider need not ask
  the person to confirm. The hub dropped the ID token after sign-in.
- Cross-site request forgery with a body a browser sends without a
  preflight (`text/plain`, a form) from a sibling site under the same
  domain, where a SameSite=Lax cookie is sent. The hub refused requests
  whose `Sec-Fetch-Site` or `Origin` names another origin; a body that
  the contract does not take (a refresh, a delete, sign-out) was not
  checked at all.
- Permission changes at the provider that never reach open sessions, and
  a sign-in return path that leads off the site.

## Decision

- **Sign-out** deletes the session in the store first. Only after the
  delete committed does it remove the cookie. When the store fails, it
  answers 503 and keeps the cookie: the session still works, and the
  person can try again. Then it answers `303 See Other`.
- **At the provider:** when discovery advertises an https
  `end_session_endpoint`, the 303 goes there with `id_token_hint`,
  `client_id` and `post_logout_redirect_uri=<public-url>/`, which the
  owner registers at the provider; otherwise it goes to `/` and the
  sign-out is local. The ID token is kept in the hub's memory only, per
  session, bounded in number and size, and given out once, at that
  sign-out. It is never written to the store, a log or an answer of the
  API. The provider's discovery is read at sign-out when the hub has not
  read it since it started; when it cannot be read, the sign-out is local.
  After a restart the hint is missing and the provider asks the
  person to confirm.
- **Bodies:** every method that changes something refuses, with 415, a
  request with a body that is not `application/json`, before anything
  else reads it. A request without a body may carry any Content-Type, so
  a sign-out by an HTML form works.
- **Return path:** a sign-in returns only to a value that is printable
  ASCII without spaces or backslashes, whose path (before the first `?`
  or `#`) starts with one slash and, at every step of undoing its
  percent-encoding (up to three), still starts with one slash and holds no
  `//`, no `.` or `..` segment, no backslash and no control character;
  anything else goes to `/`. The query and fragment are not decoded.
- **Permissions:** role bindings are read at every request, so removing
  one takes effect at once for open sessions and tokens. Groups come from
  the provider at sign-in only and count for `--groups-max-age` after it;
  that is the stated bound for a change at the provider. The hub drops the
  provider's refresh token, so it does not ask the provider again.

## Consequences

- Sign-out answers 303 instead of 204. A page signs out with a form POST,
  a navigation the browser follows to the provider; a `fetch` would fail
  on the cross-origin redirect after the session had already ended.
- The ID token of a session passes through the browser once, in the
  sign-out redirect, as the specification requires.
- A program that sends a body with another Content-Type, or none, is
  refused with 415.
- With several hub processes (not supported yet), a sign-out served by
  another process than the sign-in goes without the hint.

Later: 2026-11-24, [ADR-0046](0046-console-sign-in.md): a local sign-out goes to
`/signed-out`, not `/`, and the provider's endpoint is followed only on the
issuer's origin.

Later: 2026-11-24: a browser whose sign-out fails is sent with 303 to the
console's `/signed-out` with a fixed word (`sign-out=not-ended` for the
503, the session still working; `sign-out=not-recorded` for the 500, the
session ended without its audit entry), and the console shows that state
with "Sign out" again where the session still works, only in the tab that
sent the sign-out form (a link from elsewhere cannot make it claim a failed
sign-out). A program still gets
problem details with the status.
