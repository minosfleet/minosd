# 0053. minosctl login: a browser sign-in through the hub that ends in a hub token

Date: 2026-11-24

Status: accepted. Refines [ADR-0019](0019-sign-in-and-permissions.md),
[ADR-0022](0022-permissions.md) and [ADR-0046](0046-console-sign-in.md).

## Context

`minosctl` could reach a hub only with a token file that a person had made
in the browser. A command-line client needs its own way to sign a person in.

RFC 8252 (OAuth 2.0 for native apps) has a native app receive the answer on
the loopback interface: `http`, the literal `127.0.0.1`, any port the app
chose at the time of the request (7.3); the port is opened only while the
sign-in waits and only on the loopback interface (8.3); another program on
the same machine may listen there too, so the authorization server should
refuse a native app without PKCE (8.1). RFC 7636 (PKCE) binds the code to a
verifier of 43 to 128 characters with at least 256 bits of entropy (4.1,
7.1), sent as its S256 challenge (4.2); the server keeps the challenge with
the code (4.4) and checks the verifier at the exchange (4.6); a client never
falls back to `plain` (7.2).

Argo CD (`argocd login --sso`) and Vault (`vault login -method=oidc`) sign in
this way through their own server. kubelogin does the same with the
provider's tokens. Faults others had: pending CLI codes anyone could list
and delete (Rancher, CVE-2025-23387); tokens of a deleted or disabled person
that kept working (Rancher, GHSA-9ghh-mmcq-8phc); tokens in logs.

## Decision

- **The hub stays the only client of the identity provider.** `minosctl
  login --hub-url` listens on `127.0.0.1` at a free port and opens the
  browser at `GET /auth/cli` with the port, an S256 challenge and a state of
  its own; it also prints the address. The hub runs its usual sign-in; the
  provider's tokens never leave the hub.
- **The callback starts no browser session.** It records the sign-in and
  shows a page that names who signed in, with one link to
  `http://127.0.0.1:<port>/callback?code=...&state=...`. The person follows
  it. A link to `/auth/cli` that someone else sent cannot carry a code to a
  listener on the person's machine without the person seeing the page and
  clicking. The link is built from the port alone: no host, scheme or path
  of the request reaches it. One address, `127.0.0.1`, so that `minosctl`
  and the hub never disagree about IPv4 and IPv6. Once `minosctl` has the
  code it sends the browser on to a bare path, so the code and the state
  leave the address bar.
- **`/auth/cli` refuses** a port outside 1024 to 65535 or not written as a
  plain number, any method but S256, a challenge that is not 32 bytes in
  base64url, a state that is not 22 to 128 base64url characters, and any of
  them given twice.
- **The code** is 32 random bytes, kept in the hub's memory only under its
  SHA-256, with the person, the challenge and the port, for two minutes.
  A person has one code at most: a new sign-in replaces the older one; at
  most 1,000 wait at once, and past that a sign-in gets 503. Nothing lists
  or reads them. Every exchange whose body the contract accepts uses the
  code up, whether it succeeds or not; a body the contract refuses is
  answered by the validator first and leaves the code.
- **The exchange is an API operation**, `exchangeLoginCode`
  (`POST /api/v1alpha1/login-tokens`), the one operation of the contract
  without a credential: the code, the verifier and the port are the
  credential. A code that does not work, for any reason, gets 400 with one
  fixed detail (a body the contract refuses gets the contract's 400); why is in the hub's log, never the code. The answer is the
  only place the token's value appears, with `Cache-Control: no-store`.
- **A token of the kind `login`.** Tokens get a `kind`: `api` for those made
  with `createToken`, `login` for those of `minosctl login`. A login token
  stands for the person, as a session does: its role reads `admin` and its
  scope `fleet`, and at every use it grants what the person holds then,
  never more; it may create tokens of the kind `api` and manages the
  person's tokens; it ends `--session-lifetime` (12 h) after it was issued
  and has no idle limit, unlike a browser session; it stops at once when the
  person is disabled or deleted. A token of the kind `api` still cannot create tokens.
- **What `minosctl` keeps:** one file, `login.json`, mode 0600, that holds
  the token together with the hub's address, written with one rename, so a
  token is never paired with another hub. It is in a directory of mode
  0700: `MINOSCTL_CONFIG_DIR`, or `minosctl` under Go's `os.UserConfigDir`.
  A directory or file others can read is refused, not repaired, and so is a
  file without both the hub and the token. Other commands use the token
  when they get no `--token-file`, and only with the hub it came from. A
  new login tries to revoke the previous login's token on the same hub; a
  person with no role binding cannot, and that token runs to its end.
- **The browser** is opened with the platform's own program (`open`,
  `xdg-open`), the address as one argument and never through a shell; no
  new dependency. `minosctl login` refuses to run on Windows, whose files
  have no Unix modes to check.

## Consequences

- A sign-in on the command line costs one click more than in Argo CD or
  Vault: the page with the link.
- A machine without a browser signs in only by opening the printed address
  in a browser on the same machine. The device flow (RFC 8628) is not
  built.
- Codes do not survive a restart of the hub and are not shared between hub
  processes: a code issued by one process is refused by another.
- Another program on the same machine can listen on the loopback and see
  a code, as RFC 8252 says. Without the verifier, which never left
  `minosctl`, it cannot exchange the code of someone else's `minosctl
  login`. But on a shared machine another user can start their own
  sign-in request, send its link to a person, and listen on its port: if
  the person signs in and clicks **Continue**, that user gets a token of
  the person. The page, which names the port and asks whether the person
  started `minosctl login`, is the only barrier.
- A hub with tokens from before this version shows them as `api`.
