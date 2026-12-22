# 0053. minosctl login: a browser sign-in through the hub that ends in a hub token

Date: 2026-11-24

## Context

`minosctl` could reach a hub only with a token file made in the browser.
RFC 8252 has native apps receive the answer on `127.0.0.1` at a port chosen
per request, with PKCE (RFC 7636, S256). Argo CD and Vault do the same. Faults others had: pending CLI codes anyone could
list (Rancher, CVE-2025-23387), tokens of disabled people that kept working,
tokens in logs.

## Decision

- The hub stays the only client of the identity provider. `minosctl login`
  listens on `127.0.0.1` at a free port and opens `GET /auth/cli` with the
  port, an S256 challenge and a state.
- The callback starts no browser session: it shows a page naming who
  signed in, with one link to the loopback carrying the code; the person
  clicks it. The link is built from the port alone.
- The code is 32 random bytes kept in memory as a hash for two minutes, one
  per person, at most 1,000 waiting; every accepted exchange uses it up.
- The exchange, `exchangeLoginCode` (`POST /api/v1alpha1/login-tokens`), is
  the one operation without a credential; any failure is one fixed 400.
- Tokens gain a `kind`: `login` stands for the person, grants what the
  person holds at each use, may create `api` tokens, and ends after
  `--session-lifetime` (12 h).
- `minosctl` keeps one `login.json` (token and hub address), mode 0600 in a
  0700 directory, refusing looser modes; a new login revokes the previous
  token. No Windows support.

## Consequences

- One click more than Argo CD or Vault; no device flow.
- Codes do not survive a restart or cross hub processes.
- On a shared machine another user can start a sign-in, send its link and
  listen on its port; the page, which names the port, is the only barrier.

Later: 2026-12-22: a login token that has ended is deleted within a minute,
as a session is; an `api` token stays listed until its owner deletes it.
