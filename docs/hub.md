# The hub

`minosd` is one binary. It serves the API of
[the contract](../api/README.md) with sign-in and permissions and the web
interface, runs the background jobs, and keeps a small store of its own: one
SQLite file, or a PostgreSQL database that several replicas can share.
This page describes what is in the tree.

```sh
make build                      # tmp/_store/minosd, built without cgo, with the interface
go run ./cmd/minosd --help
```

## Roles

`--role` says what a process runs. The default, `all`, is everything in one
process.

| Role | What it runs |
|---|---|
| `api` | the public API, sign-in, the event stream |
| `worker` | the background jobs: long-running operations, and deleting what has run out. One replica at a time runs them, chosen by a lease in the store |
| `gateway` | the agent link: the listener agents connect to ([below](#the-agent-link)) |
| `all` | all of them |

## Settings

Every setting is a flag, an environment variable or a key of the JSON file
named by `--config` (or `MINOSD_CONFIG`). A flag wins over the environment,
which wins over the file. The file is an object of strings, and of lists of
strings where a setting is a list:

```json
{
  "public-url": "https://minosd.example.com",
  "oidc-issuer": "https://idp.example.com",
  "oidc-client-id": "minosd",
  "oidc-client-secret-file": "/run/secrets/oidc-client-secret",
  "bootstrap-admin-subject": "248289761001"
}
```

No setting takes a secret. A secret is a file, and the setting is its path.

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `--role` | `MINOSD_ROLE` | `all` | `api`, `gateway`, `worker` or `all` |
| `--listen` | `MINOSD_LISTEN` | `:8080` | address of the public API and of sign-in |
| `--ops-listen` | `MINOSD_OPS_LISTEN` | `:9090` | address of `/healthz`, `/readyz` and `/metrics` |
| `--tls-cert-file`, `--tls-key-file` | `MINOSD_TLS_CERT_FILE`, `MINOSD_TLS_KEY_FILE` | none | serve TLS on the public listener; both or neither |
| `--store-path` | `MINOSD_STORE_PATH` | `minosd.db` | the SQLite file; its directory must exist |
| `--link-listen` | `MINOSD_LINK_LISTEN` | `:8443` | address agents connect to |
| `--link-public-address` | `MINOSD_LINK_PUBLIC_ADDRESS` | none | host and port agents reach the link at; the hub's link certificate is issued for the host |
| `--link-ca-cert-file`, `--link-ca-key-file` | `MINOSD_LINK_CA_CERT_FILE`, `MINOSD_LINK_CA_KEY_FILE` | `link-ca.crt`, `link-ca.key` | the hub's link CA; created at the first start when neither file exists; their directory must exist |
| `--store-dsn-file` | `MINOSD_STORE_DSN_FILE` | none | path of a file with the connection string of a PostgreSQL database; when set, the hub uses that database instead of SQLite, and `--store-path` must not be set as well |
| `--store-password-file` | `MINOSD_STORE_PASSWORD_FILE` | none | path of a file with only the password of the PostgreSQL user; with `--store-dsn-file` only, whose string then gives no password ([PostgreSQL](#postgresql)) |
| `--store-user-file` | `MINOSD_STORE_USER_FILE` | none | path of a file with only the PostgreSQL user name; with `--store-dsn-file` only; it counts over a user in the string |
| `--public-url` | `MINOSD_PUBLIC_URL` | none | the https address people reach the hub at, without a path |
| `--agent-image` | `MINOSD_AGENT_IMAGE` | none: [the hub's own](#the-agents-images) | overrides the agent's image that [attach links](#attach-links) serve, pinned by digest (`registry/name[:tag]@sha256:<64 hex>`) |
| `--agent-manage-image` | `MINOSD_AGENT_MANAGE_IMAGE` | none: [the hub's own](#the-agents-images) | overrides the agent's image of the manage mode, pinned by digest the same way and not the same as `--agent-image`; the console names it in the owner's `minosctl manage on` command, agent updates move an agent to it, and `GET /api/v1alpha1/agent-images` returns both images to anyone signed in |
| `--agent-registry` | `MINOSD_AGENT_REGISTRY` | `ghcr.io/minosfleet` | a mirror that holds the release's agent images under their names (`minosd-agent`, `minosd-agent-manage`) and tags, as `registry/path`; not taken beside both overrides |
| `--agent-manage-image-bundle-file` | `MINOSD_AGENT_MANAGE_IMAGE_BUNDLE_FILE` | none | the path of the Sigstore bundle of the manage image's cosign signature, which an agent update relays to the agent (and the hub checks, for its own manage image); with `--agent-manage-image` or `--agent-registry` only; without it the hub reads the bundle from the image's registry (the OCI referrers of its digest, or the tag `sha256-<hex>` where the registry has no referrers API, as ghcr.io; an anonymous pull, within 30 s). Give it for a registry that serves no referrers, a registry the hub cannot reach, or an offline install: the bundle is the layer of the referrer whose annotation `dev.sigstore.bundle.predicateType` is `https://sigstore.dev/cosign/sign/v1` (fetch that referrer's one layer, its `…sigstore.json`, with any OCI client); at most 48 KiB. It is read at the start, and the hub does not start when it is not a bundle. For an image set by `--agent-manage-image` the hub reads from it only the release it names; the agent verifies it |
| `--public-tls-pin` | `MINOSD_PUBLIC_TLS_PIN` | none | `sha256//` and the base64 SHA-256 of the public key of the certificate at `--public-url`, when TLS ends in front of the hub; without it the hub reads the pin from `--tls-cert-file`, and with both this one counts (an ingress that encrypts again shows its own certificate) |
| `--public-tls-trusted` | `MINOSD_PUBLIC_TLS_TRUSTED` | `false` | `true` when the certificate at `--public-url` is one the default authorities of the machines that fetch attach links trust |
| `--oidc-issuer` | `MINOSD_OIDC_ISSUER` | none | issuer URL of the identity provider, https |
| `--oidc-client-id` | `MINOSD_OIDC_CLIENT_ID` | none | the hub's client id there |
| `--oidc-client-secret-file` | `MINOSD_OIDC_CLIENT_SECRET_FILE` | none | path of the client secret; read at each sign-in, refresh and revocation; leave out for a public client |
| `--oidc-scopes` | `MINOSD_OIDC_SCOPES` | `profile,email` | scopes besides `openid`; add the one your provider needs to list groups (often `groups`) |
| `--oidc-groups-claim` | `MINOSD_OIDC_GROUPS_CLAIM` | `groups` | the claim of the ID token that lists groups |
| `--oidc-offline-access` | `MINOSD_OIDC_OFFLINE_ACCESS` | `true` | ask for `offline_access` when the provider lists it; `false` keeps the provider's own sessions (see [groups read again](#groups-read-again)) |
| `--oidc-ca-file` | `MINOSD_OIDC_CA_FILE` | none | certificate authorities of the provider; when set, the system's are not used |
| `--bootstrap-admin-subject` | `MINOSD_BOOTSTRAP_ADMIN_SUBJECT` | none | the subject, at the issuer, of the one person who is admin without a role binding |
| `--session-lifetime` | `MINOSD_SESSION_LIFETIME` | `12h` | how long a session lasts at most |
| `--session-idle` | `MINOSD_SESSION_IDLE` | `1h` | how long a session lasts without a request |
| `--agent-stale` | `MINOSD_AGENT_STALE` | `2m` | how long an agent may go without a report before its cluster is shown as stale, and what it reported as last known; at least `20s`, below `--agent-silence`, and above the agents' `--snapshot-period` (one minute by default) |
| `--agent-silence` | `MINOSD_AGENT_SILENCE` | `3m` | how long an agent may go without a report before its cluster is shown as disconnected; from `30s` to `24h`, and above `--agent-stale`; when the roles run in separate processes, their clocks must agree to well within `--agent-stale` |
| `--talos-factory-url` | `MINOSD_TALOS_FACTORY_URL` | `https://factory.talos.dev` | the https address of the image factory whose list of Talos versions (`GET <url>/versions`) the [upgrade targets](#upgrade-targets) offer; read at the first read of them and kept for an hour; empty: no list, unless `--talos-versions-file` |
| `--talos-versions-file` | `MINOSD_TALOS_VERSIONS_FILE` | none | the path of a file with a JSON list of Talos versions in the factory's shape (`["v1.14.7", "v1.13.13", ...]`), or an object `{"talos": [...], "kubernetes": [...]}` that also lists Kubernetes versions, read instead of the factory and the Kubernetes release markers, for a hub with no way to them; at most 1 MiB, at least one stable version in each list given; `talos` is required, any other key is refused; a process that serves the API does not start when it is not such a file, and reads it again when it changes. A file without `kubernetes` gives no Kubernetes targets (502 `noSource`) |
| `--kubernetes-release-url` | `MINOSD_KUBERNETES_RELEASE_URL` | `https://dl.k8s.io/release` | the https address under which the Kubernetes project publishes its release markers (`<url>/stable-1.N.txt`, the newest stable patch of a minor) that the [upgrade targets](#upgrade-targets) of kind `kubernetes` offer; each marker read when first needed and kept for an hour; not used when `--talos-versions-file` is set |
| `--groups-max-age` | `MINOSD_GROUPS_MAX_AGE` | `12h` | for how long after they were read from the identity provider a person's groups grant access, to sessions and to tokens |
| `--groups-refresh` | `MINOSD_GROUPS_REFRESH` | `1h` | the age at which a person's groups are read again through the provider's refresh token, at their next request; below `--groups-max-age` |
| `--log-level` | `MINOSD_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `--otlp-endpoint` | `MINOSD_OTLP_ENDPOINT` | none | URL of an OTLP/HTTP collector; traces are off without it |
| `--drain-delay` | `MINOSD_DRAIN_DELAY` | `5s` | how long the hub reports "not ready" before it stops accepting requests |
| `--shutdown-grace` | `MINOSD_SHUTDOWN_GRACE` | `20s` | how long requests in flight get to finish |

A process that serves the API does not start without `--public-url`,
`--oidc-issuer` and `--oidc-client-id`: there is no mode without sign-in.
A process that runs the agent link (`gateway` or `all`) does not start
without `--link-public-address`, nor with a link CA it cannot load.

## Sign-in

Register the hub at the identity provider as a client with the redirect
address `<public-url>/auth/callback` and the authorization code flow.

- `GET /auth/login?return_to=/some/path` sends the browser to the provider.
  Afterwards it goes to that path on the hub, with its query and
  fragment, or to `/` when `return_to` is anything but a plain path of
  the hub: longer than 1,024 bytes; a scheme or another host; a space or
  a character outside printable ASCII as it is written; a path with
  `//`, a `.` or `..` segment, a backslash or a control character, also
  once its percent-encoding is undone (three layers at most: a fourth is
  refused).
- `GET /auth/callback` is where the provider sends it back. The hub checks
  the state, exchanges the code with the PKCE verifier, verifies the ID
  token and its nonce, and starts a session. It keeps no access token of
  the provider; the ID token (for sign-out, below) and the refresh token
  (to read groups again) it keeps in memory only.
- `POST /auth/logout` ends the session (see [Sign-out](#sign-out)).

Every other path and method is a read (`GET`) that changes nothing a
person did not ask for, or a call that changes something and is refused
from another site: a request whose `Sec-Fetch-Site` or `Origin` names
another origin is answered 403, and a request with a body that is not
`application/json` is answered 415.

### Sign-out

`POST /auth/logout` deletes the session in the hub's store first. Only when
that is done does it remove the cookie and answer `303 See Other`:

- **The provider advertises an `end_session_endpoint`** in its discovery
  document (OpenID Connect RP-Initiated Logout 1.0): the browser goes
  there, with `id_token_hint` (the ID token of the session, so that the
  provider can end its own session without asking), `client_id` and
  `post_logout_redirect_uri=<public-url>/`. Register `<public-url>/`
  (for example `https://minosd.example.com/`) at the provider as a
  post-logout redirect address; a provider that does not know it shows
  its own error page, and the person is signed out of the hub all the
  same. For a session that started before the hub last restarted, the hub
  no longer holds the ID token and sends the browser without
  `id_token_hint`: the provider then asks the person to confirm. The hub
  reads the provider's discovery document at sign-out if it has not since
  it started; when the provider cannot be reached, the sign-out stays
  local and the browser goes to `/signed-out`.
- **It advertises none**, or one that is not https, or one on another
  origin than the issuer: the browser goes to `/signed-out`. The person
  is signed out of the hub, not of the provider, and the page says so; the
  next sign-in may go through without a password prompt. (The console's
  policy lets its sign-out form lead to the issuer's origin only.)

If the store cannot delete the session, the answer is `503` and the
cookie stays: the session still works, and the person can try again. If
the session is deleted but the audit entry of the sign-out cannot be
written, the answer is `500` and the cookie is removed; the browser does
not go on to the provider.

A browser (`Accept: text/html`) whose sign-out fails is sent back to the
console with `303 See Other`: to `/signed-out?sign-out=not-ended`, which
says sign-out did not finish and offers it again, or to
`/signed-out?sign-out=not-recorded`, which says the person is signed out
and the sign-out was not recorded. The console shows these two only in
the tab whose sign-out form was sent; opened from a link, the address is
the plain signed-out page. The failures of `/auth/login` and
`/auth/callback` reach a browser as a short page with the same status. A
program that does not ask for `text/html` gets problem details with the
status from all three.

Limits of sign-out at the provider:

- The hub checks only the first hop: the provider's
  `end_session_endpoint` must be on the issuer's host. A provider that
  sends the browser on from its own sign-out to a third origin (a
  federated sign-out: Keycloak brokering to an upstream provider, ADFS or
  Entra ID federation chains) is stopped there by Chromium, which checks
  every redirect of a form against `form-action`. The hub's session has
  ended; the upstream provider's may not have.
- A provider whose `end_session_endpoint` is on another host than its
  issuer gets the local sign-out only. From their published configuration,
  not tried: Entra ID v1 issuers (`sts.windows.net`, sign-out on
  `login.microsoftonline.com`) and Amazon Cognito.
- An issuer given as an IPv6 address is not a host a content security
  policy can name: the browser refuses the redirect to it, and the
  sign-out stays local in effect; an IPv4 address may be refused too.
  Give the issuer a DNS name.

### From the command line

`minosctl login --hub-url https://HOST` signs a person in through the
browser and saves a login token ([ADR-0053](adr/0053-minosctl-login.md)):

- minosctl listens on `127.0.0.1` at a free port and opens
  `GET /auth/cli?port=...&code_challenge=...&code_challenge_method=S256&state=...`
  (and prints the address). The hub refuses a port outside 1024 to 65535,
  any method but S256, a challenge that is not an S256 one, a state that is
  not 22 to 128 base64url characters, or any of them twice.
- The hub signs the person in at the provider as for the console; its
  callback starts no browser session. It shows a page that names who signed
  in and one link to `http://127.0.0.1:<port>/callback` with a one-time code
  and minosctl's state. Follow it only if you started `minosctl login`.
- minosctl sends the code, its PKCE verifier and the port to
  `POST /api/v1alpha1/login-tokens` (`exchangeLoginCode`, the one operation
  without a credential) and gets the token, then sends the browser on to a
  bare path so the code leaves the address bar. A code works once, within
  two minutes, from the same hub process; a person has one code at a time
  (a new sign-in replaces it). Every exchange whose body the contract
  accepts uses the code up, and every such failure is the same 400; a body
  the contract refuses gets the contract's 400 and leaves the code.
- The callback's page and the exchange are audited (`signIn`,
  `exchangeLoginCode`); no log line holds a code or a token.

The identity provider needs nothing more: the hub's callback is the same.

### In the console

- **Not signed in:** the console shows one card with **Continue to
  sign-in**, which opens `/auth/login` with the address the person asked
  for as `return_to`. After sign-in the browser comes back there.
- **Signed in:** the status line at the bottom shows who is signed in
  (the email, else the name, else the subject), their first two roles,
  each with its scope as "all clusters" or a number of clusters (with
  more, a link to Access), when the session ends, and **Sign out**, a
  form that POSTs `/auth/logout` with an empty body.
- **No role:** the card says so, lists the groups the hub took from the
  provider, and asks the person to have an admin map one of them to a
  role (with no group, to give them a role).
- **The hub cannot check** (a failed answer other than `401`, such as
  `503`, or no answer): the card says that signing in again will not
  help and offers **Try again**. It never sends the person to sign-in.
- **Signed out:** a short confirmation. When the hub could not end the
  session at the provider too, it says the provider may still have the
  person signed in.

The console does not name the identity provider: the API does not say
which it is before sign-in.

The browser holds one cookie, `__Host-minosd-session`: a random value,
HttpOnly, Secure, SameSite=Lax. The hub keeps its hash. A session ends
after `--session-idle` without a request (one hour by default), after
`--session-lifetime` at most (12 hours by default), or at once on logout.

A person who signs in for the first time is made known to the hub and may
do nothing. Access comes from a role binding that names them or one of the
groups the provider listed when the hub last read them, for as long as
that is younger than `--groups-max-age`. The role bindings are read at
every request: removing or changing one takes effect at the next request of
every open session and token. The groups are read at sign-in and, when the
provider gave the hub a refresh token, again at the person's first request
after `--groups-refresh` (see [groups read again](#groups-read-again)).
So a change of a person's groups at the provider reaches the hub at most
`--groups-refresh` (1 hour by default) later while the hub runs and holds
a refresh token for them, and otherwise when they sign in again, and at
most `--groups-max-age` (12 hours by default) later.

### Groups read again

The hub asks for the scope `offline_access` when the provider lists it in
its discovery document and `--oidc-offline-access` is `true` (the default),
and keeps the refresh token of each person's newest
sign-in (browser or `minosctl login`) in memory only: never in the store,
a log or an answer. A restart forgets them all. When a request of a person,
by session or by token, finds their groups `--groups-refresh` old or older,
the hub refreshes at the provider's token endpoint, checks the new ID
token as at sign-in, requires the same subject, and reads the groups from
it as at sign-in. One refresh per person runs at a time; a request waits
for it until three seconds after it began, then goes on with the groups it
has. What the provider answers decides:

- **Refused** (`invalid_grant`: the refresh token is invalid, expired or
  revoked), or an ID token for another subject, or one that does not
  verify: the person's groups are dropped and every session of theirs
  ends; they sign in again. When the store fails to record that, the hub
  logs a warning and records it at the person's next request (or in the
  sweep), without asking the provider again; until then the refresh token
  is kept and not revoked. For a refresh token that is not treated as
  offline (below) an `invalid_grant` ends nothing: the refresh token may have ended with the
  provider's own session, which says nothing of the person; the hub stops
  refreshing for them and their groups count until `--groups-max-age`. Their tokens stay, with the grants of role
  bindings that name them directly. The hub logs it at info, "the identity
  provider refused to renew the sign-in", with the OAuth error code and
  the status, never a token.
- **Not reached** (no answer within 15 seconds, a 5xx, another OAuth
  error): the groups stay, still bounded by `--groups-max-age`. The hub
  logs a warning, "the identity provider could not renew the sign-in", and
  does not ask again for this person for a pause that doubles from one
  minute to 15 minutes.
- **No ID token** in the answer: the groups stay, bounded by
  `--groups-max-age`, and the refresh token is forgotten; the hub reads
  groups from ID tokens only.

When the hub lets an offline refresh token go (a newer sign-in of the
person replaces it, or the store shows no live session and no live token
of theirs: at sign-out, or within a minute of a session that ended by its
lifetime or idleness, a disabled or deleted user), it revokes it at the provider's `revocation_endpoint`
(RFC 7009) when discovery lists one, in the background and at most 15
seconds; a failure is a warning, and the token then ends by its own
lifetime at the provider. A refresh token that is not treated as offline
is not revoked: it is bound to the provider's own session, which revoking
it could end. A restart forgets the tokens without revoking them.

Whether a refresh token is treated as offline is decided from the scopes
the hub asked for at the sign-in, not from what the provider granted: it
is offline when `offline_access` was among them. The hub asks for it when
`--oidc-offline-access` is on and the provider lists it, and also when it
is written in `--oidc-scopes`, whatever `--oidc-offline-access` says. A
provider that gives a person an ordinary refresh token despite the
request is not noticed: that token is still treated as offline, so an
`invalid_grant` on it ends the person's sessions, and it is revoked when
the hub lets it go.

The hub follows no redirect from the token endpoint or the revocation
endpoint: those requests carry the code, the refresh token and the client
secret, and a 307 or 308 would send them on. A redirect fails the sign-in
("the token endpoint answered with a redirect"), counts as a provider that
cannot be reached at a refresh, and leaves a token unrevoked, with a
warning each.

OpenID Connect Core 11 says a request for `offline_access` uses
`prompt=consent` unless other conditions permit offline access. The hub
does not send it: the person would confirm at every sign-in, and the
registration of the hub as a client at the provider is the owner's
consent. A provider that wants the person's consent asks for it itself.

Which value to choose, for Keycloak
([installing, Keycloak](install.md#with-keycloak)):

- `true` (the default): Keycloak gives an offline token that lasts 30 days
  of quiet. Since Keycloak 26.1 it then ends the SSO session the sign-in
  made, so the person types their password at the next sign-in, also
  into other applications of the realm in the same browser.
- `false`: the SSO session stays. Keycloak's ordinary refresh token ends
  with it (30 minutes idle, 10 hours at most, by default), so a refresh
  after an hour is mostly refused, and groups age out by
  `--groups-max-age` as without a refresh token.

The first admin and the way back when nobody can manage access any more
both go through `--bootstrap-admin-subject`
([installing, the first admin](install.md#the-first-admin) and
[the way back](install.md#the-way-back)).

## Search in lists

The lists a person reads (clusters, machines, changes, users, groups, role
bindings, the audit log) take `q`, a search: words separated by spaces,
each found as a part of what the row shows, ignoring case. `q=13` finds
`minosd-stand13`, `q=stand 13` finds the clusters whose texts hold both
words, and `q` combines with every other filter of the list. The fields
each list searches are in the contract's description of `q`
([api/README.md](../api/README.md)). The hub matches in its own code on
the rows it has read for the list, never with SQL `LIKE`, and only then
sorts and pages; the names shown beside ids (a cluster's, a user's) are
read for the match only when there is a `q`
([ADR-0079](adr/0079-search-in-lists.md)).

## The web interface

The public listener serves the web interface ([web/README.md](../web/README.md))
on every path outside `/api` and `/auth`, from the same origin as the API:
the interface reads the API with the session cookie and holds no token.

- A file of the build is served by its path. An address of a screen
  (`/`, `/clusters/...`, `/machines/...`, `/changes`,
  `/access/...`, `/settings`, `/signed-out`, and `/attach`, an older address
  that now opens `/clusters`) is answered with `index.html`, so a
  direct link opens that screen; any other address too, with the status
  404, and the interface shows "not found". A missing file under
  `/assets/` is a plain 404, never a page.
- Paths under `/api` and `/auth` are answered by the API and sign-in only:
  an unknown one is problem details with 404, never a page of the
  interface. That holds for a slash sent encoded too (`/api%2Fv1alpha1`):
  what counts is the first segment of the decoded path.
- An address whose decoded path begins with `//` (`/%2F%2Fexample`) is
  outside the screens: 404.
- A value the hub shows once (a join token, a token for a program) is
  shown in a dialog and kept nowhere else by the interface. Copying it puts
  it in the clipboard, and it stays there, and in any clipboard history,
  until you copy something else: the interface does not clear it.
- Only `GET` and `HEAD`; another method is 405.
- Files under `/assets/` have a hash of their content in their name and
  are cached for a year (`immutable`); `index.html` is never cached
  (`no-store`); the other files are asked for again each time (`no-cache`,
  with an `ETag`). Text files are sent with gzip when the browser accepts
  it.
- Every response of the interface carries these headers:

  | Header | Value | Why |
  |---|---|---|
  | `Content-Security-Policy` | `default-src 'none'; script-src 'self'; style-src 'self' 'sha256-38RhXrc7EdReTKsOm23ZPOCUgniTUUcjky8QOOrQx6o=' 'sha256-gYiS/BvZvRcK27JIXTuwhZ3hs2+VJ1X+2gUlE+farlg='; img-src 'self'; connect-src 'self'; worker-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'` | Only the hub's own files and API; no inline script, no remote origin, no font, no frame, no worker. The hub adds the origin of `--oidc-issuer` to `form-action`: the sign-out form may be redirected to the provider's sign-out, and a browser checks each redirect of a form against it. The two hashes are style elements of the interface's component library: one wherever a button or another pressable element is shown, one while a dialog is open on an iPhone or an iPad. Trusted Types keep strings out of HTML and script sinks |
  | `X-Content-Type-Options` | `nosniff` | a file is only what its type says |
  | `Referrer-Policy` | `no-referrer` | no address of the hub (a cluster's id in a path) reaches another site |
  | `X-Frame-Options` | `DENY` | no framing, for browsers that do not read `frame-ancestors` |
  | `Cross-Origin-Opener-Policy` | `same-origin` | a window of another site gets no handle on the interface |
  | `Cross-Origin-Resource-Policy` | `same-origin` | another site cannot load the interface's files |

  `X-Content-Type-Options: nosniff` is on every response of the public
  listener, not only the interface's: the answers of the API, of sign-in
  and every refusal of the hub, so that nothing the origin sends is read as
  a script or a style unless its type says so. A response that the Go HTTP
  server writes before the hub sees the request (a malformed request is
  400) does not carry it.

  The hub sets no `Strict-Transport-Security`: whether a host is https
  only is decided where TLS ends, often a proxy in front of the hub.

What an agent reported (a cluster's health, the readiness and stage of
its machines, their versions) is shown in its colours only while the
cluster is `connected`. When it is `stale` (no report for `--agent-stale`)
or `disconnected` (none for `--agent-silence`), the API still returns the
last values with their `lastSeenAt`, and the interface shows them grey,
never green, marked "last known" with how long ago they were reported.
The Clusters list's "Agent silent" filter finds both states.

The interface is built into the binary by `make build`, the release and
the image (the Go build tag `webui`). A plain `go build` needs no Node and
carries instead a page that says the interface is not built in; the hub's
log says at start which of the two it serves.

## The agent link

Agents connect to a listener of their own (`--link-listen`), apart from the
public API. It speaks TLS 1.3 only, with a certificate that the hub issues
to itself from its link CA for the host of `--link-public-address`, with a
new key at every start and again every ten days while it runs.

`--link-public-address` is `host:port`. A hub of any role does not start
with a value in another form, and its error says what is wrong with it:

- the host is a DNS name (`minosd-link.example.com`), an IPv4 address
  (`192.0.2.7`) or an IPv6 address in brackets (`[2001:db8::7]`);
- a DNS name has labels of letters, digits and hyphens, at most 63
  characters each and 253 in all, with no wildcard, no underscore and no
  final dot. Its last label is not a number, decimal or hexadecimal
  (`0x` and hexadecimal digits): `1.2.3`, `192.0.2.07` and `0x7f.0x1` are
  refused, not read as names;
- brackets hold an IPv6 address and nothing else, without a zone
  (`%eth0`) and not an IPv4 address in IPv6 form (`::ffff:192.0.2.7`);
  an IPv4 address or a name in brackets, and an IPv6 address without
  them, are refused;
- the unspecified addresses `0.0.0.0` and `[::]` are refused: no agent
  can dial them;
- the port is 1 to 65535 in decimal digits, without a sign or a leading
  zero: `8443`, not `08443` or `+8443`.

**The link CA** is two files, a certificate and a key
([ADR-0035](adr/0035-link-ca.md), [ADR-0037](adr/0037-link-ca-on-the-data-volume.md)).
It is the trust root of the whole fleet: every agent trusts it and nothing
else, and whoever has the key can stand for the hub towards every agent. It
is no secret of any cluster and gives no access to one.

- The hub creates both files at its first start, when **neither** exists
  and the store records no CA, and says so in its log at warning level,
  with the certificate's SHA-256 fingerprint. It writes that fingerprint
  (public; not the key) into the store. Every later start logs the same
  fingerprint.
- From then on the store belongs to that CA: the hub starts with those
  two files or not at all. When they are lost, or another CA's files are in
  their place, it creates nothing and says what to restore. A store without
  a record (one from before this rule, or a new store beside a CA you kept)
  records the CA it first loads.
- In every other state it loads the files or does not start. It never
  makes a new CA because the old one failed to load, and it changes no file
  it refuses. The refusals:

  | State | The hub says |
  |---|---|
  | one file without the other | `link CA: the key file … exists and the certificate file … does not; a CA is created only when both are absent. Restore the certificate file, or, to start a new CA, remove the key file too and attach every cluster again` (and the same with the two swapped) |
  | a path it cannot look at | `link CA: cannot tell whether … exists, so it is neither loaded nor created: …` |
  | a key file that is a link or a directory, belongs to another user, or has a mode bit for the group or others | `link CA: … and … were not accepted, and nothing was changed: pki: the CA key file must be a regular file of the hub's own user with mode 0600 or stricter` |
  | a certificate that is not one, is not a CA, is outside its dates or not self-signed; a key that is not a P-256 key in PKCS #8 or not the certificate's | the same beginning, then which of these |
  | the store records a CA, and its files are missing or are another CA's | `link CA: this store was started with the link CA whose certificate has the SHA-256 fingerprint …, and neither file exists (…). Nothing was created or changed. Restore the two files of that CA from their backup. To start over with a new CA on purpose: stop the hub, remove both files and the store's record of the old CA (the one row of the table link_ca: DELETE FROM link_ca), and start the hub; every cluster must then be attached again` |
  | neither file, and the directory is missing or not writable | `link CA: none existed, and creating one failed: …` |
  | a place that does not keep the key file's owner and mode | `link CA: it was created at … and … and does not load back; the files are left as they are, and their directory must keep a file's owner and mode: …` |

- Back the two files up, as carefully as the key is kept
  ([install](install.md#the-store-and-its-backup)). Without them the hub
  does not start on its store; starting over with a new CA means attaching
  every cluster again. The clusters lose nothing.

**Who is let in.** The handshake asks for a client certificate. One that
is shown must be an agent certificate of the link CA, inside its dates, or
the handshake fails. A client that shows none completes the handshake and
reaches one call, the enrolment (below); every other request on such a
connection is answered with status 401 and `{"refused": "certificate"}`.
Every request with a certificate is held against the hub's record again: only the certificate of the
binding that is active for its cluster now is served, so a detach ends an
open connection's access at its next request. A valid certificate of
another binding is answered with status 403 and `{"refused": "revoked"}`
when a new enrolment of its cluster replaced that binding, and with
`{"refused": "unknown"}` when the hub has no record of it. Detaching a
cluster on the hub's side deletes the cluster's record and its bindings
with it, so an agent of a detached cluster is answered `unknown`, not
`revoked`. When the record
cannot be read nobody is served (503, `unavailable`).

`minosd_link_refused_total` counts by `reason`:

| Reason | What was refused | Status |
|---|---|---|
| `handshake` | a certificate that is not an agent certificate of the CA, another TLS version, or no TLS at all (a port scanner counts here) | none: the connection ends |
| `certificate` | any request but the enrolment on a connection without a certificate; a certificate that ended while its connection stayed open | 401 |
| `unknown` | a valid certificate of a binding the hub has no record of: the cluster was detached on the hub's side (its record is deleted), the hub lost its store, or the binding never was | 403 |
| `revoked` | a valid certificate of a binding that a new enrolment of its cluster replaced; final | 403 |
| `join` | an enrolment whose join token does not count: unknown, used, expired, revoked, of a cluster that is gone, or not a join token. One answer for all | 403 |
| `request` | a request that is not in the link's one form (below), a `Hello` whose fields are not in theirs, or a certificate request that is not the one the hub expects for the cluster | 400 |
| `busy` | a `Hello` while a live session belongs to another stream; the answer is `Busy`, not an error | 200 |
| `overload` | a ninth enrolment while eight are at work (a request whose body has not arrived holds none of the eight places), a chunk while the snapshots being assembled hold all the hub keeps, or a second chunk of a cluster while one is being taken | 503 |
| `size` | a snapshot that holds more than the hub takes of one: bytes, machines, fields or paths | 400 |
| `fenced` | a call of the link that is not of the active session of its cluster (a chunk, an apply poll, report or wait, an intent read or report, an update or upgrade report, a `Leave` or a `HandOver`), or any of these but the `HandOver` itself of a session whose hand-over this process took; answered in the call, not as an error | 200 |
| `report` | a chunk that carries what a snapshot may not | 400 |
| `unavailable` | the hub's record could not be read or written, so nothing was decided | 503 |

Every refusal names its reason in the response header
`Minosd-Link-Refused` as well. A refusal on a connection without a
certificate is logged at debug level only, so that a stranger cannot fill
the log; the metric counts it. The exception is an enrolment that fails
because the hub's store could not be read or written (`unavailable`): that
is the hub's fault, not the caller's answer, and is logged as an error.
Only a caller with a join token that counts gets as far as a write. A refused
request is logged with its reason, the cluster its certificate names and
the peer's address; a refused handshake only at debug level, with the
address. Nothing else of a certificate is ever logged, and nothing of the
CA key.

**The calls.** Unary calls of the Connect protocol with protobuf
messages (`proto/minosd/link/v1alpha1/link.proto`). A request has one
form: `POST`, `Content-Type: application/proto`, not compressed, a body of
at most 16 KiB (1 MiB for a chunk of a snapshot). gRPC, gRPC-Web, JSON and compressed requests are refused
(`request`). No call carries a command to an agent
([ADR-0038](adr/0038-enrolment-and-sessions.md)).

- **`Enrol`** (no certificate): a join token and a certificate request.
  The hub answers with a certificate for the token's cluster under a new
  binding. In one transaction the token is spent, every other unused
  join token of the cluster is revoked, the binding the cluster had is
  revoked and the new one becomes active; the agent that held the
  old certificate is answered `revoked` from then on. A certificate
  request for another cluster is refused and does not spend the token. A
  certificate that is lost on its way back costs a new join token.
- **`Renew`** (certificate): a certificate request. The hub answers with a
  new certificate for the caller's own cluster and binding.
- **`Hello`** (certificate): asks for a session, and says the agent's
  version, which the cluster then shows with every snapshot of the
  session; a version that is not in the form of one is taken as none.
  The answer is a session
  with an epoch, or `Busy` while a live session belongs to another stream
  of the same cluster. A session is live for 90 seconds after the hub last
  heard of it; the stream that holds it can take it over at once. Whether
  a session is live is known only to the process that serves the link,
  which is why the link has one process ([PostgreSQL](#several-replicas)). The
  epoch of a cluster only goes up, also across a detach, a new enrolment
  and a restart of the hub; a hub that starts again has no live session.
- `GET /link/v1alpha1/whoami` (certificate) tells an agent the identity
  the hub verified.

- **`SnapshotChunk`** (certificate): one chunk of a full snapshot of what
  the agent observed, in the session of a `Hello`. The answer is
  `ChunkAck`, `NeedSnapshot` (the chunk is out of order, or the snapshot
  is below the hub's mark of its stream, which the answer then tells) or
  `Fenced` (the chunk is not of the active session). Chunks are assembled
  in memory; the last one publishes the snapshot in one synced
  transaction, and only then is it acknowledged
  ([ADR-0039](adr/0039-snapshot-commits.md)). The published snapshot is
  what the API shows of the cluster: its machines and health, and the
  changes against the view before it. The hub checks what a chunk
  carries against the agent's own lists of what may leave a cluster in
  clear, and refuses the chunk whole otherwise (`report`); the refusal
  names the rule and the place, never a value. It checks the form of a
  value, not what an agent put into it.
  - A snapshot has at most 256 chunks and 16 MiB on the wire, 256
    machines, 50000 fields of configuration and 10000 distinct paths, and
    no object twice; beyond the sizes it is refused as `size`. A cluster
    of 200 machines with the configuration Talos generates has about
    18000 fields. The bounds are constants of the code: they are set so
    that the worst snapshot inside them takes the hub 114 MiB of the 256
    MiB the chart gives it, as measured
    ([ADR-0039](adr/0039-snapshot-commits.md)).
  - A decoded chunk takes several times its size on the wire (about six
    and a half times for small fields). All snapshots being assembled
    together hold at most 40 MiB of memory counted decoded, which is 3.5
    to 17 MiB on the wire and five snapshots of 200 machines; a chunk
    there is no room for is refused as `overload` and comes again, and a
    snapshot that would not fit the room by itself as `size`. One view is
    derived at a time in the whole hub. An assembly is dropped by a chunk that is out of order,
    by a new `Hello`, and ten minutes after its first chunk.
  - One chunk of a cluster is taken at a time; a second at the same
    moment is refused as `overload`.
  - The view is derived before the store's write transaction begins, so
    a large snapshot does not hold up the API's writes; the transaction
    is the commit alone.
  - A view belongs to the binding whose agent published it: after a new
    enrolment the first snapshot is compared with nothing.
- **`Leave`** (certificate): the agent's goodbye, sent when it sees its
  own Deployment being deleted. Only the active session of the active
  binding may end itself; any other `Leave` is answered `Fenced` and
  changes nothing. Taken, it ends the session at once, as its timeout
  would, drops a snapshot being assembled, and records the cluster's
  attachment as `detached` in one transaction; the answer is `Left`.
  Nothing else changes: not the epoch, the binding or the view, and
  nothing in any cluster. A later enrolment, a granted `Hello` or a
  published snapshot shows the cluster as connected again. It is a
  courtesy: nothing waits for it, and a goodbye that is lost leaves the
  session to end by its timeout.

Deltas and heartbeats are not built: every report is a full snapshot, a
session is kept alive by a chunk or a new `Hello` and ended at once by a
`Leave` (the goodbye) or a `HandOver` (a pod that gives up the agent's
Lease without one), and `Hello` always
answers "send a snapshot" ([Limits](#limits)).

The rules of `Hello` come from the protocol's model
([the protocol](design/README-link-protocol.md)). Each trace the model
found for them is a test in `internal/link`, seen failing once with its
rule broken:

| Trace of the model | Rule | Test |
|---|---|---|
| `H1-binding` (S7), `S11-revoked` (S11), `S16-refusal` (S16) | `Hello` holds the binding against the record in its own transaction; "revoked" only for a binding the hub ended; a refusal changes nothing | `TestHelloHoldsTheBindingAgainstTheRecordItself` |
| `H1-busy` (S14) | a live session is not given to another stream | `TestALiveSessionIsNotGivenToAnotherStream` |
| `S16-busy` (S16), `H1-busy-refresh` (L1) | `Busy` is no sign of life: a restarted pod that asks more often than the timeout still gets its session | `TestBusyIsNoSignOfLife` |
| `H1-own-stream` (L1) | the stream that holds the session takes it over at once | `TestTheSessionsOwnStreamTakesItOverAtOnce` |
| `H1-epoch` (S1), `H5-epoch-restart` (S1) | every session has an epoch the cluster never had, also after a restart of the hub and a new attach | `TestEverySessionHasANewEpoch` |
| `H1-disclose` (S12) | a `Hello` is told no position (as far as it goes without a view) | `TestHelloTellsNoPosition` |
| `H5-detach`, `H5-detach-epoch`, `H5-new-binding` (S11) | a new enrolment revokes the old binding for good, ends its epoch and session, and makes a new binding | `TestEnrollingAgainReplacesTheBinding` |

The same for `SnapshotChunk`, in `internal/link/snapshot_test.go`:

| Trace of the model | Rule | Test |
|---|---|---|
| `H2-binding` (S7), `S16-refusal` (S16) | a chunk of a binding that is not the active one is refused and changes nothing | `TestAChunkOfABindingThatIsNotActiveIsRefused` |
| `H2-epoch` (S2), `H2-stream` (S12), `S16-fenced` (S16) | only the active session's chunks are taken: another epoch or another stream is `Fenced` and changes nothing; a snapshot begun in an older epoch is not completed | `TestOnlyTheActiveSessionsChunksAreTaken` |
| `H2-last-snap` (S15) | every chunk of the snapshot published last is acknowledged again, and nothing is assembled | `TestTheSnapshotPublishedLastIsAcknowledgedAgain` |
| `H2-asof` (S13) | a snapshot below the mark of its stream is `Stale`, with the mark | `TestASnapshotBelowTheMarkIsStale` |
| `H2-left-stream`, `H2-mark-history`, `H2-mark-left` (S8), `H2-stale-position` (L1) | the mark of the chunk's own stream is read, also for a stream the view has left, and `Stale` tells it | `TestAStreamTheViewHasLeftIsNotTakenBack` |
| `H2-chunk-order` (S4), `H2-snap`, `S3-assembly` (S3) | chunks in order, of one snapshot, with one chunk count | `TestChunksAreTakenInOrderAndOfOneSnapshot` |
| `H2-mark` (S13) | the publication raises the mark; the store refuses a view that does not stand at it | `TestTheLastChunkPublishesTheSnapshot`, and the store's suite |
| `H2-marker-jump`, `H2-marker-key` (S5) | every break has a gap marker with both ends and its reason | `TestEveryBreakHasAMarkerWithItsReason` |
| `H2-compare`, `A7-key-change` (S6) | nothing is held against a view of another key generation, or of another binding | `TestNothingIsComparedAcrossKeyGenerations`, `TestTheViewBelongsToItsBinding` |
| `S4-not-durable`, `S13-not-durable`, as far as the code goes | only a committed publication is acknowledged, heard of and announced; a hub that starts again has no assembly and publishes nothing of it | `TestOnlyACommittedPublicationCounts` |
| `A4-stale` (S9), `H2-stale-position` (L1), the agent's half | the mark the hub tells is held against what the agent sent; a `Stale` without one ends the stream too | `TestTheAnswerToAChunk` in `internal/link/linkclient` |

Not tests yet: the traces that need deltas or a `Violation`
(`H2-window-reset`, `H2-marker-violation`, `S4-view`), `H2-mark-retention`
(nothing deletes a mark), and the traces without durable commits as a
power loss would show them (`S1-not-durable`, `S11-not-durable`,
`S4-not-durable`, `S13-not-durable`), which need the fault-injection test
of the store.

## The agent's images

The hub hands two images of the agent to clusters: the observe image,
which [attach links](#attach-links) serve, and the manage image, which
the console names in `minosctl manage on` and agent updates move an agent
to. A hub of a release brings its own: the images of the same version,
`ghcr.io/minosfleet/minosd-agent:vX.Y.Z` and `minosd-agent-manage:vX.Y.Z`
(or the same names and tags under `--agent-registry`).

- At its start, in the background, the hub resolves each tag to a digest
  and reads the image's cosign signature from the registry (the OCI
  referrers of the digest, or the tag `sha256-<hex>`; an anonymous pull,
  within 30 s; `--agent-manage-image-bundle-file` stands in for the manage
  image's). It hands out `repository:vX.Y.Z@sha256:<digest>` only when the
  signature passes the checks an agent makes before an update, against
  the same Sigstore root built into the binary: made by this project's
  release workflow at the tag `vX.Y.Z`, for exactly that digest, under the
  image's own name, and for the version `vX.Y.Z`, the hub's. A tag moved
  to another image, an unsigned image, or one signed by anyone else is
  refused.
- Until an image passes, the hub has no image of that kind (each kind on its own): it makes no attach
  link, offers no agent update (an update already asked waits), and says
  why in its log and in the refusal; it tries again after 10 s, then
  less often, up to every 5 minutes. A hub that cannot reach the registry
  (or a mirror) has no images of its own: set the two overrides.
- `--agent-image` and `--agent-manage-image` override, for a registry the
  hub does not read or images of your own. An override is handed out as
  it is set. The hub reads its signature too: an override signed by this
  project's release as the other image (the manage image given as
  `--agent-image`) is not handed out; one of an older release than the
  hub is handed out and warned about, in the log and on the console's
  Agent card (`olderSettings` of `GET /api/v1alpha1/agent-images`), naming
  the setting to clear.
- A hub that is not of a release version (built from the tree, whose
  version `git describe` gives, such as `v0.2.0-alpha.7-12-g9798072`; a
  release version is `vX.Y.Z` or `vX.Y.Z-alpha.N`, `-beta.N`, `-rc.N`) has
  no images of its own and asks no registry: set both overrides.

## Attach links

An attach link serves the agent's manifest of one cluster once, so that the
console can attach a cluster with two plain commands (see
[attach from the console](attach.md#from-the-console-a-one-time-link)).
It is a resource of the API, `/api/v1alpha1/clusters/{id}/attach-links`,
managed like join tokens and by the same roles. A new link ends the
cluster's links that were not fetched, and an agent's enrolment ends them
all, in the transaction that binds the agent: such a link would issue a join
token whose enrolment replaces that agent. For the same reason a cluster
whose agent is bound to the hub gets no link (409); detach it first. Its
address is in the response that creates it and in no read; the hub keeps a SHA-256 of its
value, its expiry (15 minutes to 24 hours, one hour by default), who
created it, when it was fetched and which join token the fetch issued.

The fetch is `GET /attach/<value>` on the public listener, outside `/api`
and without a credential: the value is the credential.

- **The first fetch of an active link is served**: in one write the hub
  marks the link used, issues a single-use join token for the cluster
  (living as long as the link had left, and at least 15 minutes) and
  records the fetch in the audit log under the link's creator, with the
  source address and the join token's id. The answer is the manifest
  `minosctl attach` writes (`namespace.yaml` and `agent.yaml`, from the same
  templates), with the join token Secret, as one YAML stream
  (`application/yaml`). When any part fails, nothing is spent: a 503 says
  to try again.
- **Every other fetch gets the same 404**, with the same body: a link that
  was used, revoked (also by a newer link or by an agent's enrolment) or has
  expired; a link of a cluster whose agent is bound to the hub, which it is
  from the agent's enrolment until the cluster is removed from the hub (a
  goodbye leaves the binding, so a cluster shown as detached is refused too);
  a link of a cluster removed from the hub, which takes its links with it; a
  value the hub never issued; a path that is not exactly `/attach/<value>` (escapes, dot segments, a slash
  after the value), any method but `GET`. A value the hub does not hold is
  refused on a read, without the store's writer. A refused fetch of a link
  the hub holds is recorded in the audit log as denied, under the link's id,
  the first five times: the link may have been seen by something it was not
  meant for.
- **No redirect**, also not for a path that is not clean: a redirect would
  carry the link into a `Location` header and a second request, and curl's
  `--pinnedpubkey` holds only for the first.
- **No query parameter is read**; nothing of the request but its path, its
  source address and its User-Agent is used.
- **Never logged**: the log line of a fetch names the operation
  `fetchAttachLink` and the status, never the path; no error, trace or
  metric label holds it. Every answer has `Cache-Control: no-store` and
  `Referrer-Policy: no-referrer`.
- **At most five fetches at once per source**, then one every six seconds;
  past that 429. A source is an IPv4 address or the /64 of an IPv6 address.
  The hub holds the limits of 10,000 sources; a new one takes the place of
  the source seen least recently. The address is the one the hub's listener
  sees: behind a load balancer or a proxy that does not keep the client's
  address, every fetch shares that one limit.

A hub makes no link, and says why (422), while it lacks what a manifest
needs (a fetch of a link it made before then gets 503 and the link is not
spent; a value it does not hold still gets the 404): an observe image (`--agent-image`, or that of its own release once checked), `--public-url`, `--link-public-address`, its link
CA's certificate (read from `--link-ca-cert-file` in a process without the
gateway), and a way for the fetch to trust its certificate: the pin it reads
from `--tls-cert-file`, `--public-tls-pin`, or `--public-tls-trusted`. The
create's answer carries that pin, or says the certificate is publicly
trusted, with the Talos patch of each line, the agent's image, the cluster's
state and its observed Talos versions, so that a client can write the
commands. `GET /api/v1alpha1/talos-access-patches` gives the attach and the
detach patch of every line as data, for the detach as well.

`GET /api/v1alpha1/link-ca` gives the link CA's certificate in PEM and its
SHA-256 fingerprint, in the form of the start's log line, to anyone with a
grant: the file `minosctl attach --apply` takes as `--hub-ca-file`
(`minosctl link-ca` saves it). The answer is built from the parsed
certificate alone, from the same certificate the links use (the key never
reaches the API); certificate bytes that hold anything but one plain CA
certificate get a 500, and a process that cannot read the certificate
answers 404.

The pin is of the key of the certificate at `--public-url`. When that key
changes (a renewal with a new key, by the hub's own certificate or by a
proxy in front), commands printed before fail closed: curl refuses the
hub, and nothing is fetched. A new link carries the new pin. A hub behind a
proxy reads no pin from the proxy: `--public-tls-pin` is changed with the
proxy's key.

On this path the hub writes what the owner's `kubectl` applies, with the
owner's rights; a hub someone else controls could serve more than the
inventory. Read the manifest before it is applied ("save, read, apply" in
[attach](attach.md)), or use `minosctl attach`, which renders it on the
owner's machine.

## Roles and tokens

| Role | May |
|---|---|
| viewer | read clusters, machines, health, changes, operations, join tokens, intents and the event stream, for the clusters of the grant; an intent, its layers and its kept versions without their text and digest, the history without values |
| operator | also read the text of those clusters' intents, rename, detach and refresh those clusters, manage their join tokens and declare their intent and its targeted layers; attach a new cluster when the grant is for the whole fleet |
| admin | on the whole fleet: also manage users and role bindings, change clusters' labels, read the groups the hub has seen, and read the audit log |

A role binding is for the whole fleet (`fleet`), for chosen clusters
(`clusters`, with `clusterIds`), or for the clusters whose labels match
(`labels`, with `clusterLabels`: one to 16 labels, each a key and the value
it must have). A binding of `labels` is decided at every request against
the cluster's labels then: a cluster that gains the labels is reached at
once, one that loses them is not. A session's event stream follows at its
next check of the credential, as it does for a removed binding. Nothing
caches what a binding of labels covers.

Because labels decide what such a binding covers, writing them is managing
access: a replace of a cluster that changes its labels, and a create of a
cluster with labels, need `admin` on the fleet (403 otherwise, with the
reason); one that keeps the labels needs `operator` on the cluster. No
labels and empty labels are the same. The audit log gets, besides the
entry of the call, an entry of the action `changeClusterLabels` whose
reason names the role bindings that now cover the cluster and those that
no longer do.

`GET /api/v1alpha1/clusters/{clusterId}/access` lists who reaches a cluster
now: every user and group with a binding that covers it, and the bootstrap
admin once they have signed in, each with their role there and every grant
it comes from. A disabled user and a binding that grants nothing are left
out. A viewer of the cluster may read it; it names the people and groups
who may act on what that viewer sees. A member of a group holds what the
group's entry says. The console shows it on a cluster's Access tab and on
the Access screen's view by cluster.

A role binding grants `admin` only with the scope `fleet`: managing access
is a right on the whole fleet, so `admin` on chosen clusters, or on
clusters by labels, would read as more than it gives. Creating or
replacing such a binding is refused (422).
One made before the hub refused it stays in the store until it is removed
or replaced, grants nothing, and its read says so (`notInEffect:
adminOnClusters`); the hub logs at warning, once at its start and once
for a binding found later, that it ignores it
([upgrading](install.md#upgrading-from-v010-admin-only-on-the-whole-fleet)). Grant
`operator` for chosen clusters.

A role binding in the store that the hub cannot read (a damaged row,
labels on a binding whose scope is not `labels`, or a role or scope this
hub version does not know) grants nothing. A role or scope it does not
know may come from a newer hub version on the same database: delete such
a binding only if no newer hub uses that database, and upgrade otherwise;
the answer says so. It is not
left out of what the API shows: listing role bindings, whatever the
filters, and reading or replacing that binding answer 500 with a detail
that names the binding's id and the field that cannot be read (the first
three, then a count), never what the field holds. `DELETE
/api/v1alpha1/role-bindings/{id}` removes it, and the list works again.
The hub logs it at warning with the same field. The store refuses a
binding of scope `fleet` or `clusters` with labels, also when an older hub
process on the same PostgreSQL database writes it.

A token for a program (CI, a script) is created by a signed-in person, for at most
what that person holds, with an expiry of at most 366 days, for the fleet
or for chosen clusters, never by labels. It is shown
once. At every use it allows what both it and its creator are granted at
that moment. A token cannot create tokens, except the token of a
`minosctl login` (below). It reads and revokes itself and no other token,
while it grants at least `viewer` somewhere;
a person in a session reads and revokes the tokens they created, and an
admin of the fleet everyone's.

Every token has a `kind`: `api` for one made with `POST /tokens`, `login`
for one of `minosctl login`. A login token stands for the person who signed
in, as a browser session does: its role reads `admin` and its scope
`fleet`, and at every use it grants what the person holds then; it may
create tokens of the kind `api` and reads and revokes the person's tokens;
it ends `--session-lifetime` after it was issued, used or not (it has no
idle limit, unlike a session); it stops at once when the person is
disabled or deleted.

A token of a person whose access comes from a group works only while that
person's groups were read younger than `--groups-max-age` ago: at sign-in,
or through the refresh token the hub holds in memory while it runs. A token for CI or Terraform that must
work without its owner signing in needs a role binding that names the
owner directly.

A request presents one credential: `Authorization: Bearer <token>`, or the
session cookie. Both together are refused.

`GET /api/v1alpha1/me` tells a caller who it is and what it may do, and
`minosctl whoami` prints it. Every accepted credential may ask it, also one
granted nothing; without one it is 401. A person is told the issuer,
subject, name and e-mail from their last sign-in, the groups that still
count, the state of the groups claim when the groups were last read
(`groupsClaim`, with `groupsLeftOut`), which says why there may be none
([installing, sign-in](install.md#set-up-sign-in)), and what their own
bindings and their groups' grant, without a grant that another one already
covers. `minosctl whoami` signs in with a hub-issued token, and a token's
answer has no person: it shows neither the groups nor their state, in text
or in `--output json`. A person reads them with their session: in the
console (its status line and the Access screen). A token
is told its id and description and the user who created it, not that
user's name or e-mail; its grants are what both it and its creator are
granted now. The answer says when the session or the token ends; for a
session that is the earlier of its fixed end and the end of its idle time,
counted from its last recorded use: the hub records a use at most once a
minute, so the end shown may be up to a minute early.
It never carries a credential: no session id, no token value, no token of
the identity provider. It reads nothing beyond the check of the credential
itself, so a failing store gives 503, and it is not audited, like every
read.

An admin of the fleet reads the same of other people. A user read
(`GET /api/v1alpha1/users/{id}` and the list) carries the user's `groups`,
`groupsClaim` and `groupsLeftOut`, under the rule `/me` follows: the groups
last read while that is younger than `--groups-max-age`, an empty list
after: the groups the hub would believe. The groups and `groupsClaim`
are those of the last read, at a sign-in or through a refresh, while the
user's `lastSignInAt` stays the time of the last sign-in. A disabled user
keeps the list, so that an admin sees what enabling them would restore; until then
those groups grant nothing.

A user read also says what the user holds now and where each part comes
from, by the rule the hub decides their requests on: `access` lists every
grant with its `source`, `user` (a binding that names them), `group` (a
binding of one of the groups above, with the group's name) or `bootstrap`
(the hub's `--bootstrap-admin-subject`), and the role binding for the first
two; `bootstrapAdmin` says whether the user is the configured bootstrap
admin. Unlike `/me`, a grant that another covers is listed too. `access` is
empty for a disabled user and when nothing grants them anything. The
console's user page shows it as a table (role, where, from where), and the
Access tab counts the bootstrap admin among the admins of the fleet. A
bootstrap admin who has never signed in has no user yet and is not counted.

`GET /api/v1alpha1/groups` lists the groups of users' last reads, to
suggest a group for a role binding and to show one that no sign-in has
carried. Each has its name exactly as the provider sent it, `users`, and
`lastSignInAt`, the latest sign-in of a user whose last read groups carry
it. `users` counts what the
group grants now: the users who carry it, are not disabled, and whose
groups were read within `--groups-max-age`. A group carried only by users
who are disabled or whose groups are older stays listed with 0. The hub keeps only each
person's last read groups, so a group that no one's last read carried is
not listed, and a role binding may name it all the same. The list is read
only: groups belong to the provider. It takes `namePrefix`, compared byte
by byte, and sorts by `name` (the default), `users` or `lastSignInAt`.
Admins of the fleet read it, as they read users; nobody else does.

## What it tells you

- **Logs**: one JSON object per line on standard output. A request line has
  the request's id, the operation of the contract (`interface` for a file
  or page of the web interface), the method, the status and the duration. No line holds a credential, a request body, a query
  string or a path as it was typed.
- **`/metrics`** on the ops listener, in the Prometheus format:
  `minosd_http_requests_total` (its `method` is one of GET, HEAD, POST, PUT,
  PATCH, DELETE, OPTIONS, or `other`), `minosd_http_request_duration_seconds`,
  `minosd_auth_refused_total`, `minosd_auth_denied_total`,
  `minosd_link_refused_total` (by `reason`, see [the agent link](#the-agent-link)),
  `minosd_audit_write_failures_total`, `minosd_operations_finished_total`,
  `minosd_event_streams`, `minosd_leader`, `minosd_store_up`,
  `minosd_store_writer_wait_duration_seconds` (how long a write waited for
  the store's one writer; in PostgreSQL the write lock of the database,
  which other replicas may hold), `minosd_store_commit_duration_seconds`
  (how long a write transaction held it, to its commit),
  `minosd_link_publication_gate_wait_seconds` (how long a snapshot's
  publication waited for its turn to derive and write the cluster's view),
  `minosd_link_publication_gate_held_seconds` (how long it held that turn,
  whatever the publication came to), `minosd_build_info`, and
  those of the Go runtime and the process. See [capacity](#capacity).
- **`/healthz`** answers while the process runs. **`/readyz`** answers 503
  `starting` until every listener the process serves on (the public one,
  and the agent link where the process runs it) is bound and served; then
  200 while the store can be read and the hub is not shutting down. It
  reads on a read connection, so a long write does not make the hub look
  unready.
- **The start**, after the migrations, writes in two steps: the link CA's
  record and the bootstrap admin. A step that has not finished after 5
  seconds is logged ("the start waits for the store"), and one that has
  not finished after a minute stops the start with an error that names
  it; on SQLite the store's 5-second busy wait usually ends a blocked
  write first.
- **Traces**: one span per request, when `--otlp-endpoint` is set.
- **The audit log**, through the API: every call that is not a read, every
  sign-in and sign-out, with who (a user by name and id), what, the outcome and the request's id.
  It is append-only, and a request body is never recorded. Left out:
  - a call that changes nothing whatever it answers: the check of an
    intent text, its format or rewrite proposal, a revert's dry run. One
    refused before it ran (a 400 of the contract's checks, a 403) is
    recorded.
  - a refused or failed call of a person or a token that is granted
    nothing. Anyone the identity provider knows can be that person, and
    the log cannot be deleted from. Those calls are in the hub's log
    ("call denied") and in `minosd_auth_denied_total`.
  - a call without an accepted credential (401), a request that matches
    no operation, and one refused before its credential was read. They
    are in the hub's log ("request"). A refused credential is also logged
    as "credential refused" and counted in `minosd_auth_refused_total`.
  - a call whose credential could not be checked because the hub's store
    failed (503). It is logged as "credential could not be checked", is
    not counted as refused, and shows in `minosd_http_requests_total`
    with status 503. The caller keeps its credential and tries again; a
    browser session is not ended and the interface is not sent to sign
    in ([ADR-0043](adr/0043-unchecked-credential-is-503.md)).
  - a call whose client went away while its credential was checked. It
    is answered 499, which no client receives, logged at debug level, and
    shows in `minosd_http_requests_total` with status 499, not as a 503.

On SIGTERM or an interrupt the hub reports "not ready", waits for the drain
delay, ends the event streams, lets requests in flight finish and closes
the store.

## PostgreSQL

The store is SQLite unless `--store-dsn-file` names a file with the
connection string of a PostgreSQL database. Several replicas of the hub can
share one database for the API and the jobs; the agent link is served by
one replica only ([below](#several-replicas)). One replica alone needs
nothing but the SQLite file.

Give the hub a database of its own, owned by a role of its own that is not a
superuser:

```sql
CREATE ROLE minosd LOGIN PASSWORD '...';
CREATE DATABASE minosd OWNER minosd;
```

The file holds the connection string and nothing else, as a URL or as
`key=value` pairs in the form libpq reads; space around it is ignored:

```
postgres://minosd:PASSWORD@db.example.com:5432/minosd?sslmode=verify-full&sslrootcert=/run/secrets/db-ca.crt
```

- The string may hold the password, so it is given only as a file, read once
  at start. No error and no log line repeats it. A new password takes a
  restart.
- The password and the user can come from files of their own instead,
  each holding that one value, as a Kubernetes Secret mounted as files
  gives them: `--store-password-file` and `--store-user-file`, with
  `--store-dsn-file` only. One line end at the end of such a file (`\n` or
  `\r\n`) is taken off and nothing else: spaces are part of a password.
  An empty file is refused. The values go to the connection as they are,
  not into the text of the string, so no character of a password needs
  quoting. With a password file, a string that gives a password too (as
  `password=`, in its URL, or through a password file it or `PGPASSFILE`
  names, or `~/.pgpass`) is refused: the password is in one place. Both
  files are read once at start, like the string: a new password takes a
  restart. The Helm chart passes them this way
  ([install](install.md#postgresql)).
- What the string leaves out is filled in from the standard `PG*`
  environment variables and a password file, as libpq does. An empty file
  is refused.
- A password is never taken from the environment, where other processes,
  `kubectl describe` and crash dumps can read it: the hub does not start
  while `PGPASSWORD` or `PGSSLPASSWORD` is set, even empty, and says which
  one without its value. Put the password in a file named by
  `--store-password-file`, in the connection string file, or in a password
  file in the libpq format named by `passfile=` in the
  string or by `PGPASSFILE` (by default `~/.pgpass`); the password of a
  client key goes in the string as `sslpassword=`.
- Across a network use `sslmode=verify-full`. Without `sslmode` the
  connection tries TLS without checking the server, and falls back to plain
  text.
- At start the hub creates or updates its tables in the first schema of its
  search path (`public` by default). Replicas that start together migrate
  one after the other.
- Writes do not overlap, also across replicas: each write transaction takes
  an advisory lock of the database first. Reads see one snapshot each and
  cannot write.
- Text the hub orders by (ids, names, groups) is compared byte by byte, as in
  SQLite, whatever the database's locale.
- A replica stuck in the middle of a write would hold the lock of every
  replica. The hub sets `idle_in_transaction_session_timeout` to one minute
  on its sessions, unless the connection string sets another value, so the
  server ends such a transaction and the lock is released after a minute,
  also when the replica's machine is gone.
- PostgreSQL is yours: the hub ships none and only connects to the
  database you name. Connect directly or through a pooler in session mode.
  PgBouncer in transaction mode is not supported: the migrations hold a
  session-level lock. PgBouncer refuses startup parameters it does not
  know, and the hub sends `idle_in_transaction_session_timeout` as one:
  add it to PgBouncer's `ignore_startup_parameters` and set the timeout on
  the hub's role instead (`ALTER ROLE minosd SET
  idle_in_transaction_session_timeout = '1min'`).
- Tested against PostgreSQL 18.6 (`make store-postgres-test`).
- Backups of the database are yours to make; what is in it is listed below.

### Several replicas

Replicas that share a database share the API, sign-in, the audit log and
the jobs (one replica at a time runs them). The agent link is not shared:
run it in exactly one process (`--role=gateway` or `all`) and route the
link port to that one only, until the link is designed for several. In
that one process live:

- the sessions of the agents: whether a session is live, and so whether a
  `Hello` is answered `Busy`; another replica would give a second stream a
  session of its own;
- the snapshots being assembled from their chunks, which must come in
  order to the process that took the first;
- the memory of the snapshots published last, which keeps a late copy of an
  earlier snapshot from taking the view back;
- the link CA's files, which every process that serves the link would need,
  the same ones (the store records one fingerprint).

The link CA's certificate (public, never its key) is recorded in the store
with its fingerprint by the process that runs the link, at its first start,
or at its next start on a store an earlier version recorded only the
fingerprint in. A process that serves the API without the link (`api`)
takes the certificate for attach links and for `GET /link-ca` from there,
so it needs no file of the link CA. It reads the record again at each use,
checks the certificate against the recorded fingerprint, and serves only
what is recorded at that moment. Until the store holds the certificate,
attach links are refused (422) and the read of the link CA answers 404, and
both work as soon as the gateway has recorded it, without a restart. Given
a file (`--link-ca-cert-file` there), such a process refuses to start
unless the file is exactly one plain CA certificate in PEM and the one the
store records; a store that records no CA yet cannot be compared with, so
the gateway starts first. Once started, it serves the file only while the
record still names it.

A process that serves the API names the link's address in every attach
link it makes, so it is given `--link-public-address` too, the same as the
gateway's, also when it does not run the link; without it, attach links are
refused (422).

A recorded certificate that is not the one its fingerprint names means the
store was changed outside the hub. The process that runs the link then
refuses to start; a process that serves the API refuses to start as well,
and one already running refuses to serve it, in attach links and in
`GET /link-ca` (a 500, with the reason in its log), so a restarted API
process stays down until the record is right; a process that runs only the
jobs never reads it. To start the link CA over
on purpose, follow the gateway's refusal (the two files and the record
removed, a new CA made at the gateway's next start) and restart every
process after it: one that serves the API without a file would serve the
new certificate from the record anyway, but one given a file of the old CA
refuses to serve it until the record names that file's CA again or the
process is restarted with the new file or none.

All replicas run the same version of the hub: a replica that starts with a
newer version migrates the schema for every replica, and there is no
rolling upgrade across a change of the schema. Stop the old replicas, then
start the new ones.

## What is in the store

In SQLite: one file in WAL mode, written by one connection and read by a
pool. A write is on the disk before the hub answers for it: every connection
is opened with `synchronous=FULL`, so the write-ahead log is synced at each
commit, and with `fullfsync`, which on macOS asks for the sync that empties
the drive's cache. What that does not cover is under
[limits](limits.md#the-hubs-data). In PostgreSQL: the tables of the same
schema in the hub's database.
Every table is recorded with its class in the table `table_classes`:

- **minosd-owned**: attachment records, join tokens and attach links (as
  hashes), users and their groups, role bindings, tokens and sessions (as hashes), the
  audit log, operations, answers kept for retried creates, leases, the
  link's records (`link_ca`, the link CA's certificate and its fingerprint,
  not its key; `link_bindings`, `link_sessions` and `link_stream_marks`),
  each cluster's intent, its targeted layers and its kept versions
  (`cluster_intents`, `cluster_intent_layers`, at most 100 per cluster and
  deleted with the intent, and `cluster_intent_history`, the newest 100
  versions of each cluster with the layers each had, trimmed when one is
  saved, kept after the intent is deleted: a record of what the owner asked
  the hub for, not the cluster's configuration),
  the notifications of the bell and each person's or token's read mark
  (`notifications`, the newest 100 of each cluster and 1,000 of the hub, deleted with their
  cluster; `notification_read_marks`, deleted with their person or token),
  and the history of observed changes and of where a cluster's view jumped
  (`link_gaps`, the newest 1,000 of each cluster: writing one deletes the
  older ones, and no other change of them is allowed): the hub's own
  record, like the audit log. A cluster does not need it, and a new hub starts it
  again from its first snapshot (the current state is always read back;
  the history before is not).
- **cache**: what agents reported. Machines, health, the observed part of
  a cluster and the link's views of it (`link_views`, `link_view_objects`)
  are read again from the cluster by a new hub.
- **delivery copy**: none. The intent, its layers and versions, and apply
  requests are minosd-owned: what an apply delivered lives in the
  machines, and a lost intent is declared again.

The hub refuses to start when a table is not recorded there. The audit log
has no update and no delete: the database itself refuses both.

## Capacity

Measured with `make publish-load` on a Linux machine (ext4, the virtual
disk of a WSL2 machine): clusters of 20 machines whose agents all publish
5 snapshots at once. The figures are of one run of 2026-11-24, rounded;
runs on this machine differ by about a third (an earlier run took 311
snapshots a second, a publication 661 ms at the 95th percentile, with 200
clusters).

| Clusters | Snapshots a second | A publication, p95 | Wait for its turn, p95 | Turn held, p95 | Wait for the writer, p95 | Write transaction, p95 |
|---:|---:|---:|---:|---:|---:|---:|
| 1 | 140 | 9 ms | under 0.1 ms | 4 ms | under 0.1 ms | 4 ms |
| 10 | 280 | 40 ms | 35 ms | 5 ms | under 0.1 ms | 4 ms |
| 50 | 280 | 200 ms | 200 ms | 6 ms | 0.1 ms | 5 ms |
| 200 | 230 | 1.2 s | 1.1 s | 8 ms | 0.1 ms | 7 ms |

The hub derives and writes the view of one snapshot at a time: that is a
publication's turn. Publications that arrive together wait for each
other's turns (here 3 to 4 ms each at the median) before they reach the
store; under load nearly all of a publication's time is that wait, and
the store's one writer was not the queue. An agent publishes about once a
minute, so 200 clusters ask for a few snapshots a second, about 1.5% of
this.

So the first limit to watch is
`minosd_link_publication_gate_wait_seconds`: its 95th percentile above
1 s means the queue of publications is about a second long. That is far
from the 30 s an agent's call may last, so it warns before any agent's
snapshot is refused for waiting; in normal use, with publications spread
over the minute, it stays near zero.
`minosd_link_publication_gate_held_seconds` shows what one turn costs
(deriving the view and writing it, whatever the publication came to).
`minosd_store_writer_wait_duration_seconds` shows when other writes queue
for the store (its 95th percentile above 50 ms is the store's limit);
`minosd_store_commit_duration_seconds` shows the disk. It counts every
write transaction of the hub, so set beside the turns held it says how
much of a turn is the commit only while publications are most of the
hub's writes. Every write is committed on its own; commits are not
grouped.

## A cluster's history

`GET /clusters/{clusterId}/history` lists what the hub keeps about a
cluster in one feed, newest first by default, paged like every list and
filtered by `kind` ([ADR-0081](adr/0081-cluster-history.md)). It is read by
the cluster's viewers and stored nowhere: each read builds it from three
records.

- **`version`:** a saved version of the intent, who saved it and when, and
  the paths added, removed or changed against the kept version before it
  (`comparedWith`), the intent's own text first, then each targeted layer
  (`layerId`). A path added or changed carries the value the new version
  sets, as JSON, when it is at most 200 bytes; a removed path carries none.
  When the version before is no longer kept, or this hub refuses one of the
  two texts, `pathsNotShown` says so and no path is listed.
- **`apply`:** an apply request, as its own read gives it.
- **`change`:** the changes the agent observed on one machine at one time,
  by path, without any value. `throughMinosd` is true only when an apply
  request of the cluster sent that machine a configuration from one minute
  before its step began to five minutes after it ended, and then names it
  (`applyRequestId`); otherwise the change came past the hub, with
  `talosctl` or any other way.

A path is named in words (`name`) by the first sentence of its description
in the configuration schema of the newest Talos line among the cluster's
machines, or the newest line the hub embeds when none is known; a path the
schema does not describe has no name. An entry lists at most 100 paths and
counts the rest in `pathsLeftOut`. No value from before a change is given,
and no value of an observed change.

The console shows the feed as the cluster's **History** tab, after Intent:
the time, the entry in words, filters by kind, and for a version **Text**
and **Diff with N**, which read the kept versions and compare them line by
line in the browser. An apply's **Details** opens the request on the Intent
tab. The keys are those of the other tabs: the digits and `[ ]` switch
tabs, `j`/`k` move between entries and Enter opens the entry's first link.

## Notifications

The bell in the top bar of the console reads `GET /notifications`: a short
feed, newest first, of a closed list of events the hub saw
([ADR-0095](adr/0095-notifications.md)):

- **`applyEnded`:** an apply request of the cluster ended, with an
  `outcome`: `succeeded`, `failed` (a machine was not confirmed, the run
  ended unexpectedly, also when the agent was switched to observe in the
  middle of it, or the agent refused the request after it took it),
  `refused` (the request ended before the agent took it: nothing was
  changed), `stopped` (the hub lost the agent while it ran) or
  `canceled`, and the request's id. A revert is an
  apply request and is included.
- **`disconnected`:** the cluster's agent stopped reporting for the
  `--agent-silence` time. `stale` alone is not a notification.
- **`reconnected`:** it reports again after it was shown disconnected.
- **`goodbye`:** the agent said goodbye: by its own word, its Deployment
  is being deleted in the cluster.

A notification holds its sequence number, its time, the cluster's id, its
kind, and for an apply its outcome and request id: nothing from the
cluster, no value and no text. The console reads the cluster's name from
the cluster. Observed changes are not notifications; the cluster's history
holds them.

A caller sees the notifications of the clusters it may read, decided at
each read with the rule of the list of clusters: a binding to the fleet, to
chosen clusters, or by labels, so a cluster that loses a label also leaves
the bell of those it reached by it. The event stream sends a `notification`
event only to the same callers.

The hub keeps the newest 100 of each cluster and the newest 1,000 in all,
so one busy cluster cannot push the others out; a notification goes with
its cluster. A read mark is held at the newest notification the hub has. Each
hub process notices the events it watches and writes them with a key made
from stored data (the request and its final state; the cluster and the
report time it went silent after; the session that said goodbye), so
several processes on one PostgreSQL write one notification of each event.
A hub that starts while a cluster is disconnected says nothing of it; a
hub that was down when an event happened does not notice it later.

**Read marks.** `GET /notifications/read-mark` gives the caller's mark
(`readThrough`, a sequence number) and how many of the notifications it may
read are newer (`unread`). A person has one mark, for the console and the
token of their `minosctl login` alike; a token of the kind `api` has its
own. `PUT` with `{"readThrough": n}` and `If-Match` moves it to the larger
of the two: it never goes back, and the same request sent twice changes
nothing. The mark goes with its person or token. **Mark all read** in the
console sets it to the newest notification shown.

## Validation of an intent's text

`POST /api/v1alpha1/clusters/{clusterId}/intent/validation` gives the hub's
advice on a text, the intent's or a layer's, before it is saved or applied
(the contract and [ADR-0077](adr/0077-intent-validation.md) say it in
full). For each Talos line of the cluster's machines, or each line the
request names, the hub:

1. applies the text with Talos's patcher to configurations it generates for
   that line, a control plane and a worker, and on Talos 1.14 also a
   machine first configured on 1.13 and upgraded, then loads the result
   with Talos's strict decoder and runs Talos's validation in a mode that
   needs no node. What fails on every configuration is an error; what fails
   on some is a warning that says where (a control plane only, a machine
   upgraded from 1.13 only);
2. reads each document against the line's published schema, embedded in
   the hub: a field it does not describe is an error when Talos refuses it
   too, and a warning when Talos still takes it, with a hint where the
   field moved. A document kind the line does not know is an error.

Nothing is kept: not the text, not the answer. The generated configurations
hold secrets drawn for them alone, never a cluster's, and are reused for
the life of the process. A validation runs at most 10 s (503 beyond) and at
most four run at once. It is advice: a save refuses only what it refused
before, and the agent's comparison on the machines says what each machine
makes of the text; Apply is held back where a machine finds the text
invalid.

The console's editors (the intent's text, a layer's edit mode on the
Intent tab, and the panel of a machine's own layer on its Patches tab) call it half a second after the
last key, calling off the call for the text before, and again before a save
and before an apply. They show each problem at its line with its severity,
kind and hint, and mark the line's number. A save goes with warnings and
errors; the panel's "Save and apply" to one machine is held back while the
hub finds an error.

## Format and rewrite of an intent's text

`POST /api/v1alpha1/clusters/{clusterId}/intent/format` answers a text
formatted or rewritten, the intent's or a layer's, with the changes in
words; it stores nothing and is read like the intent
([ADR-0087](adr/0087-intent-format-and-rewrite.md)). The `action` is:

- `layout`: two-space indentation, one quoting style (plain where the value
  reads back the same, double quotes otherwise), `---` between documents,
  no folding, LF line ends. Key order and comments stay as written.
- `schemaOrder`: as `layout`, and the fields of each document in the order
  Talos's types declare them; fields Talos does not declare come after,
  and the entries of a map (labels and the like) keep their order. A
  comment moves with its field.
- `rewrite`: the fields Talos 1.14 took from the machine configuration go
  to a `KubeNodeConfig` document: `machine.nodeLabels`, `nodeAnnotations`
  and `nodeTaints` to `labels`, `annotations` and `taints`, and
  `machine.kubelet.nodeIP`, `registerWithFQDN` and `skipNodeRegistration`
  to fields of the same names. The text's own `KubeNodeConfig` takes them
  (a key set alike in both places is said once), or a new one after the
  machine configuration; a parent left empty goes, its comments kept. The
  rest of the text is laid out as `layout` does.

The hub works on the text's YAML node tree, one document at a time, and
checks every result before it answers: the same data as the text (for a
rewrite, once the moved fields are moved back) and every comment of the
text still in it, for `layout` in its place. Otherwise the text is left as
it is and the answer says why. A blank line between fields is not kept.

A rewrite is refused, with the reason, when:

- the cluster has no machines, or machines on more than one Talos line, or
  a machine before Talos 1.14.0, or on a line the hub does not validate
  for;
- the text sets `cluster.allowSchedulingOnControlPlanes` (or
  `allowSchedulingOnMasters`): on 1.14 that is said by leaving out the
  control plane's taint, a change of meaning;
- a moved field is set one way in its old place and another in
  `KubeNodeConfig`;
- Talos would refuse the new text where it took the old one (the new text
  is validated as above, for the machines the target reaches);
- the cluster's agent is not connected: stale, disconnected or detached;
- the agent's last settings report does not cover every machine, or shows
  a machine that has one of the old fields in its own configuration. Talos
  1.14 refuses `KubeNodeConfig` beside them: control planes first
  configured on 1.13 have `machine.nodeLabels`, and so has a machine an
  older text was applied to. The old fields stay valid on 1.14, with a
  warning; a rewrite removes nothing from the machines. The report cannot
  show a false `registerWithFQDN` or `skipNodeRegistration`, an empty
  `nodeIP` or `nodeLabels`, or `cluster.allowSchedulingOnControlPlanes`,
  which Talos refuses too;
- the report does not show, by machine, the control plane's role label in
  a `KubeNodeConfig` on every control plane, or cannot say it of every
  machine (a machine's settings unread, the member list unread or cut, no
  control plane known). One with neither the old fields nor a
  `KubeNodeConfig` (first configured on 1.7 or earlier, or whose
  `machine.nodeLabels` was removed) gets the label and the NoSchedule taint
  from Talos itself; a `KubeNodeConfig` is used as written and would lose
  them, which Talos only warns of (the label) or does not check (the
  taint). The hub never adds them for you.

The console's editors (the intent's text and a layer's) have **Format**
(`Alt Shift F` in the text), which shows the hub's text against the
editor's with a box to put the fields in Talos's order, and **Rewrite for
Talos 1.14** where the validation says a field moved. The editor's text is
replaced only on **Replace the text**; nothing is saved or applied.

From the command line, with the hub flags of `minosctl whoami`:

```sh
minosctl intent format --cluster-id ID -f patches.yaml                 # the new text
minosctl intent format --cluster-id ID -f patches.yaml --schema-order --diff
minosctl intent rewrite --cluster-id ID -f patches.yaml > rewritten.yaml
```

The new text goes to standard output, or with `--diff` the lines that
change; the changes, or why the hub refuses, go to standard error, and a
refusal exits 1. `-f -` reads standard input. `--output json` prints the
API's answer. The text of a layer is rewritten as the intent's own text:
validated for every machine of the cluster.

## Apply requests

The hub changes no cluster by itself. An apply request asks a cluster's
agent to apply the cluster's intent
([ADR-0067](adr/0067-apply-requests.md)); the agent does it only in the
manage mode, which the owner sets in the cluster ([the agent's manage
mode](agent.md#the-manage-mode)).

**Two switches, both needed.** The cluster's setting `apply`, `report` by
default or `onRequest`, written by an operator of the cluster with the
cluster's replace (a replace or a create without the field means
`report`); and the agent's mode, which it says in every Hello and the
cluster shows as `attachment.mode`. The hub cannot set the mode.

The console shows the two as one slider, **Management**, in the header of
every tab of a cluster ([ADR-0070](adr/0070-management-slider.md)): off
while the agent observes, on when it manages and `apply` is `onRequest`,
paused when it manages and `apply` is `report`. Moving it opens a panel
with the owner's command (`minosctl manage on` or `off`, with the
cluster's id, a kubeconfig file and a context); the console then sets
`apply` to `onRequest` once the agent reports the manage mode, or to
`report` before it gives the command to turn management off. The command
names the agent's image of the new mode as the hub hands it out
([the agent's images](#the-agents-images), read by any signed-in person
with `GET /api/v1alpha1/agent-images`); a hub that has none leaves a
placeholder and says so. The
Attachment tab of a manage cluster pauses and resumes applying.

**Making one.** `POST /api/v1alpha1/clusters/{clusterId}/apply-requests`
with `{"intentVersion": N}`, the cluster's current intent version, and an
`Idempotency-Key` to retry safely. It answers 201 with the request,
`pending`, or 409 with problem details whose `conflict` names the rule:

| `conflict` | Why |
|---|---|
| `applyOff` | the cluster's setting `apply` is `report` |
| `agentObserves` | the agent said observe in its last Hello, or never said a mode (an older agent, or none yet) |
| `intentNotCurrent` | the version is not the cluster's current one, or the cluster has no intent |
| `intentRefused` | this hub refuses the stored intent; replace it first. Also when the intent has no text of its own (it holds only targeted layers): an agent applies only the text that reaches every machine |
| `requestOpen` | another request of the cluster is `pending`, `sent` or `running` |
| `agentCannotChoose` | the request names machines and the agent did not say in its last Hello that it takes such a request: an agent of an earlier version (update it), or one whose session began before this hub's upgrade (it says so in its next Hello; restarting its pod makes one) |
| `agentCannotBatch` | the request has `workersAtOnce` other than `"1"` and the agent did not say in the Hello of its current session that it takes workers in batches: update it, restart its pod after this hub's upgrade, or leave `workersAtOnce` out |
| `agentUpdateOpen` | an agent update of the cluster is not finished |
| `upgradeOpen` | an upgrade request of the cluster is not finished: cancel it first |

**Workers in batches.** `{"intentVersion": N, "workersAtOnce": "5"}` (or
`"10%"`) lets that many workers go at once after the first worker: a number
of machines from 1 to 50, or a percentage of the chosen workers from 1 to
50, rounded up and never below one machine; a batch holds at most 50
machines. Absent, workers go one at a time. Any other text is 422 without
`rule`; the request reads it back as sent, and the store holds only those
hundred texts. The first machine of the rollout, every control plane and
the first worker still go alone; every control plane is gated before each
batch; a machine of a batch that does not end confirmed (or already
meeting the intent) stops every later batch (docs/agent.md). The hub gives
such a request (other than `"1"`, which is one at a time and needs no word)
only to an agent that said in the Hello of its current session that it
takes batches (it keeps the epoch, as for layers):
otherwise 409 `agentCannotBatch` at create, or the request fails
`agentCannotBatch` at the offer when the agent changed after it was made,
so that an agent of an earlier version never runs it one machine at a time
while the request says batches.

**Chosen machines.** `{"intentVersion": N, "machineIds": ["mc-…", …]}`
limits the request to those machines, by their ids as the cluster's
machines read them ([ADR-0074](adr/0074-apply-to-chosen-machines.md)).
Without `machineIds` the request is of every machine. Each id is named once
and is a machine of the cluster now; otherwise the answer is 422 with
problem details whose `rule` is `unknownMachine`, `machineTwice` or
`noMachine`, for an empty list, which the hub refuses itself as well as the
contract's bound (a 422
without `rule` is an `Idempotency-Key` sent before with another body). The
request keeps the list and reads it back as sent. The hub gives the agent
the addresses the cluster's view names those machines by (their node IP),
in a reply of its own that an agent of an earlier version does not run;
such an agent is given no request with machines (409 `agentCannotChoose`,
or the request fails `agentCannotChoose` when the agent changed after it
was made). The agent takes the chosen machines in its usual order with
every gate, and its gates still read every control plane of the cluster;
the other machines end `notChosen`: none of them is read for a change or
sent anything. When one of the chosen machines is no member of the cluster
by that address when the agent takes the request (it left, or its address
changed), the agent refuses the whole rollout and the request fails
`chosenMachineGone`; nothing is changed. The hub refuses a report that
says a machine not chosen was touched, or a chosen one `notChosen`, or an
end that leaves out a chosen machine; the refusal stops the run.

**What follows.** The agent asks for a request every 30 seconds, and at
once when the hub tells it over the link that a request was made (a word
that carries nothing of the request,
[ADR-0086](adr/0086-apply-word.md)); the hub tells it only when the API
and the agent link run in the same process (`--role all`, the default).
The hub gives it only to a session whose Hello said the manage mode, and only for
the intent it holds now (a request whose intent was replaced meanwhile
fails `intentChanged`). It is then `sent`; `running` once the agent
reports; `done` when every machine was confirmed or already met the
intent (a machine `notChosen` counts as neither); `failed` with a reason
otherwise; `canceled` when canceled. Each
machine shows the engine's state and reason (`confirmed`, `rolledBack`
with `gatesFailed`, `skipped` with `halted`, and so on), the address the
agent reads it at, which is the address the cluster's view names it by,
its id in the cluster's view, and the agent's times.
Nothing of a configuration or of Talos's answers reaches the hub.

**The log of each machine** ([ADR-0080](adr/0080-apply-log-per-machine.md)).
A machine also has `steps`, the agent's own steps for it in order
([agent.md](agent.md#the-manage-mode) lists the words), each with an
`outcome`, its time `at`, and where set a `reason`, a `gate` with the
`gateMachine` it read, `seconds` (the try's window, the wait), and on a
`built` step the `paths` of the intent it touches; `stepsLeftOut` and
`pathsLeftOut` count what the bounds left out. The hub refuses a report
whose log has a word outside its closed lists, a gate on a step that did
not fail, paths on another step than `built`, a path that is not one of the
intent the request applies, or more than 16 steps or 16 paths a step; the
refusal stops the run, as for any report it refuses. When the cluster's
intent is no longer the version the request applies, the hub cannot hold
the paths to it: it keeps the steps and counts the paths in
`pathsLeftOut`. The log is kept with the request's machines, in the same
row, and goes with it (the newest 100 requests per cluster). A machine of
an agent of an earlier version has no `steps`. The words are open enums: a
client shows a word it does not know as it is.

**Who.** `requestedBy` and `canceledBy`, like an intent's `savedBy`, carry
a `name` for a user: their e-mail address from their last sign-in, else
their display name, as the identity provider sent them (not verified),
read from the hub's record of the user at each read, a replay included,
and never stored ([ADR-0071](adr/0071-actor-names.md)). Show the id beside
it. A token, the hub and a user the hub no longer has carry none; show the
id then.

**Lost requests.** A request the agent does not take within ten minutes
fails `notTaken`; one the agent does not speak of for ten minutes while it
is `sent` or `running` fails `agentLost`, with the moment the ten minutes
ran out as its end. The agent reports a run at least every 15 seconds. A
request is given in one session only: asked for again from another session
while it is `sent`, it fails `agentLost` rather than being given to a
second run. When the link breaks, the hub restarts or the agent's pod
changes during a run, the agent begins no further machine, and calls the
run off when the hub has taken none of its reports for two minutes; the
machine under its try returns to its configuration from before when its
window ends, and the hub shows what the agent last reported.

**What stops a run.** The hub's answer to a report says `stop` when the
request was canceled, when it ended at the hub, when the intent was
replaced, deleted or is refused by this hub since the run began, and when
the hub refuses the report itself. The agent also stops a run when the
hub's answer is final for its certificate (the cluster deleted at the hub,
the binding revoked).

**Canceling.** `POST .../apply-requests/{id}/cancel`: a request that was not
given to the agent (`pending`) ends `canceled` at once; one that was given
to it (`sent` or `running`) is marked `cancelRequested`, the hub tells the
agent at once (as for a request made), the agent stops at the report that
follows, and the request ends `canceled` with the machines as they
ended (or `done`, when the run had ended before), or `agentLost` when the
agent says nothing for ten minutes. A canceled request answers a cancel
with itself; one that ended otherwise gets 409 `ended`. Setting `apply` to
`report` cancels the cluster's open requests. An agent that says observe in
a Hello fails them (`agentObserves`). A request is never deleted; a
Terraform provider models destroy as a cancel.

**The fleet's requests.** `GET /api/v1alpha1/apply-requests` lists the
requests of every cluster the caller may read, with the paging, the sort
and the repeated `state` filter of a cluster's own list
([ADR-0093](adr/0093-fleet-apply-requests.md)). Which clusters those are
is the rule of the list of clusters: a role on the fleet, on the cluster,
or on clusters by their labels, decided at each request. A caller granted
nothing gets 403, as for the clusters. The state filtered on is the state
shown: a request the agent never took is shown, and found, as `failed`
once its bound has run out. The console's top bar reads it for the
requests that are `sent` or `running`.

**Nothing final changes.** A final request keeps its state and machines;
the one exception is a request the hub ended without the agent
(`agentLost`): the machines the agent reports afterwards are kept, until
its own report of the run's end and never after it.

**The trail.** Create and cancel are audited as every call; the end of a
request is an entry of the hub (`endApplyRequest`, actor `system`, the
state and the reason). Every change is an `applyRequest` event of the
stream. The newest 100 requests of a cluster are kept; older ones that
ended are deleted. Deleting a cluster deletes its requests, and is refused
(409) while one of them is not finished: cancel it and wait for its end.

## The revert of an apply

`revertClusterIntent` makes the version that takes an apply back
([ADR-0082](adr/0082-revert-of-an-apply.md)). It reads the version the
request applied and the one before it (both must still be kept) and goes
path by path, per part (the text, each layer):

- a path both versions name with other values, or only the earlier one
  names: the earlier version's value comes back (`restore`);
- a path only the reverted version names: removed (`remove`) when its value
  is a scalar and no machine had it before the apply under any part of the
  intent, by what the hub kept when the request was made; not named any more
  (`unnamed`) when it reached no machine; `unknown` when some machine had it,
  when a machine of the cluster had no report against that version then or
  only one last received more than ten minutes before (an agent that keeps
  sending the same comparison keeps its report's time current, to the
  minute; a silent one lets it age), when the request is older than this
  record, or when the value is a map or a list (which can be left or
  written, never removed).

Only the latest apply is reverted: an ended request with at least one
machine confirmed, whose version is the intent's current one. A path in a document the reverted version added is
  left (`documentAdded`).

The record kept with each apply request is, per path, whether some machine
had the field, and whether every machine had a current report: paths and
states, never a value. Unknown paths need the owner's choice (leave, remove,
or a value, which makes the new text pass every check of a save). A dry run
writes nothing. The new version keeps its removals beside the text, never in
it; the hub gives them only to an agent that said in its session that it
takes them, and refuses an apply of them otherwise (`agentCannotRemove`).

## Upgrade requests

An upgrade request asks a cluster's agent to upgrade Talos (`kind`
`talos`) or Kubernetes (`kind` `kubernetes`) on the cluster's machines to
a version: control planes one at a time, then a first worker alone, then
workers one at a time or in batches
([ADR-0100](adr/0100-upgrade-requests.md),
[ADR-0111](adr/0111-kubernetes-upgrade-requests.md)). The manage agent of this
release runs them when it says so in its Hello: its own pod named to it
and every right of the manage mode's ClusterRole granted
([the agent](agent.md#upgrade-requests)). Until then the hub refuses them
with the conflict `agentCannotUpgrade`.

**Kind `kubernetes`.** It changes the image fields of each machine's
configuration (the kubelet, and on a control plane the apiserver,
controller manager and scheduler); it installs nothing and reboots no
machine. It does not sync the bootstrap manifests (kube-proxy, CoreDNS,
the RBAC that `talosctl upgrade-k8s` applies): after a request of this
kind ends `done`, run `talosctl upgrade-k8s --to <toVersion>` for them.
The manage agent of this release says that it runs this kind
([upgrades of Kubernetes](agent.md#upgrades-of-kubernetes)); the hub
refuses a request of the kind with the conflict
`agentCannotUpgradeKubernetes` while the cluster's agent has not said it
(an agent of an earlier release; an agent in the observe mode is answered
`agentObserves` first), and never
gives one to a session that has not said it, also as a takeover. Before it
takes one, the hub judges the request from the cluster's view (422 with a
`rule`): `versionsUnknown` (the view is not current, it names no control
plane, or a machine's
Talos or kubelet version, or the version of a control plane's
apiserver, controller manager or scheduler, is not known or not all
ready), `wouldDowngrade` (a machine of the cluster runs a newer
Kubernetes), `skipsMinor` (more than one minor after the lowest
Kubernetes the cluster runs), `talosNotSupported` (the Talos of a machine the request
reaches does not support the version, by the tables built into the hub,
or is newer than they know), and `controlPlanesFirst` (the request names
machines and leaves out a control plane not yet on the version, so that a
kubelet would be newer than an apiserver). `schematic`,
`schematicOverride` and `allowTwoControlPlanes: true` are options of kind
`talos` and refused for it (`talosOnly`). The cluster is judged as a
whole: `wouldDowngrade` and `skipsMinor` count every machine, reached by
the request or not, so a request moves the cluster from its lowest
version, and a machine more than one minor behind the others cannot be
moved alone. Bring such machines within one minor of each other first,
outside minosd (for example by changing the lagging machines' kubelet
image with `talosctl patch`).

**Making one.** `POST /api/v1alpha1/clusters/{clusterId}/upgrade-requests`
with `{"kind": "talos", "toVersion": "v1.14.7"}` and an `Idempotency-Key`
to retry safely. Optional: `allowPreRelease` (a `toVersion` such as
`v1.15.0-beta.1` is refused without it), `machineIds` and `workersAtOnce`
as an apply request takes them, `drain` (`true`), `drainTimeoutSeconds`
(600, from 60 to 3600), `pauseAfterFirstWorker` (`false`),
`pauseAfterEachStep` (`false`, step mode, below), `allowTwoControlPlanes` (`false`), and `schematic` with
`schematicOverride` (`false`): the image factory schematic, 64 lowercase
hex digits, of every chosen machine's installer instead of each machine's
own, and the acknowledgement that machines whose own schematic differs
change their extensions; without it the agent refuses such a machine
before any machine changes (`schematicNotAcknowledged`). The agent takes
only a schematic of official system extensions, whose content it reads
from the factory and checks against the id (`schematicNotExtensionsOnly`
otherwise), and never replaces a machine's own schematic that holds more
than official extensions (`ownSchematicNotExtensionsOnly`;
[a named schematic](agent.md#upgrade-requests)). It answers 201 with the
request, `pending`; 422 with a `rule` (`notAVersion`, `preRelease`,
`unknownMachine`, `machineTwice`, `noMachine`, `notASchematic`,
`overrideWithoutSchematic`, and for kind `kubernetes` the rules above);
or 409 with a `conflict`:

| `conflict` | Why |
|---|---|
| `applyOff` | the cluster's setting `apply` is `report` |
| `agentObserves` | the agent said observe in its last Hello, or never said a mode |
| `agentCannotUpgrade` | the agent has not said in its session that it runs upgrade requests: an agent of an earlier release, or a manage agent whose Deployment or rights `minosctl manage on` of this release has not written (its log says which) |
| `agentCannotNameSchematic` | the request names a schematic and the agent has not said in its session that it takes one: an agent of an earlier release, which would install each machine's own; update the agent, or leave `schematic` out |
| `agentCannotUpgradeKubernetes` | the request is of kind `kubernetes` and the agent has not said in its session that it runs that kind (an agent of an earlier release): update the agent, or upgrade Kubernetes with `talosctl upgrade-k8s` |
| `agentCannotStep` | the request asks for step mode (or a pause, or a run without pauses) and the agent has not said in its session that it runs upgrades in steps: an agent of an earlier release; update the agent |
| `requestOpen` | another upgrade request of the cluster is not finished |
| `applyOpen` | an apply request of the cluster is not finished |
| `agentUpdateOpen` | an agent update of the cluster is not finished |

One of the three, an upgrade request, an apply request or an agent update,
is open on a cluster at a time: an apply request and an agent update are
refused while an upgrade request is open (`upgradeOpen`), and so is
deleting the cluster.

**Cancel and resume.** `POST .../upgrade-requests/{id}/cancel` ends a
`pending` request at once (`canceled`); one an agent has is marked
`cancelRequested`. Canceling a canceled request returns it; one that ended
otherwise gets 409 `ended`. `POST .../{id}/resume` takes a `paused`
request back to `running`; any other, or a paused one a caller asked to
cancel, gets 409 `notPaused`.

**Steps.** A request made with `pauseAfterEachStep` runs in step mode:
the agent pauses after every step that ended done, before the next, and
names it (`nextStep`, while paused); `resume` lets exactly one step run.
A step is one machine taken whole for kind `talos`; for kind `kubernetes`
one machine's kubelet with its drain and uncordon, and, where every
control plane's static pods move before any kubelet (several control
planes, or the agent on a control plane), one step per control plane for
them (`controlPlaneImages`). Workers go one at a time; the agent's own
machine stays last. `POST .../{id}/pause` puts a running request into step
mode: the step under way (or a batch of workers) ends whole and the
request pauses before the next (the agent reads the word in the answer to
a report it makes once that step ended, before the next step or batch
begins). `POST .../{id}/run-without-pauses` ends
step mode and the pause after the first worker (`runsWithoutPauses`); a
paused request goes on at once. Both answer 409 `ended` for a request that
ended, `cancelRequested` for one a caller asked to cancel, and
`agentCannotStep` when the agent has not said it runs steps (a pause of a
request in step mode already, and a run without pauses of a paused
request, do not need it). While paused no node is cordoned by the
request, no drain runs and no change is tried. Nothing times out while a
request is paused, also while its agent is away, and after a resume or a
run without pauses the ten minutes of `agentLost` count from that action; a new session of the
agent takes it over still paused, and pauses again before its first step,
so a resume may have to be given again. A paused request holds its
cluster: no other upgrade request, apply request or agent update is made
there until it ends. The setting `apply` going to `report`
cancels the cluster's open requests, and an agent that says it observes
fails them (`agentObserves`).

**The agent's side.** At every Hello the hub records whether the agent
says, in the manage mode, that it runs upgrade requests, and in which
session: the word counts only while that session is the cluster's. When a
Hello does not say it (an agent rolled back to an image without them), the
cluster's open request fails: `notTaken` when the agent was not given it,
`agentLost` when it was. The hub gives a request to the agent in the reply
of its poll, only when no apply request or agent update of the cluster is
open (and gives neither while an upgrade request is open), and only to the
session it gave it to first: asked for from another session, a request not
yet taken fails `agentLost` at once. The agent changes no machine until
the hub took a report of the request without asking it to stop; a cancel
before that ends the request `canceled` at the agent's next poll, with
nothing done. The agent reports each machine (its state, a reason word,
the version it ran, its start and end, the digest of the installer it
installed), its pauses with the step that waits, and its end; an end is
`done` only when the report names every machine of the request, each
`done` or `alreadyAt`. A request the agent refused before any machine
changed (`pathRefused`, `signatureRefused`, `refused`) carries the agent's
word for it in `refusedBecause` (one of the words of a machine's reason,
such as `schematicUnknown` or `chosenMachineGone`), also when the refusal
was decided on no machine; an agent of an earlier release says none. The
agent numbers its reports in each session; the hub keeps a report only
when its number is higher than every one it took of the request in that
session, so that a late copy of an older report never moves a machine
back, and answers the older one as taken. A machine done whose node stays
cordoned says `nodeReplaced` (the Node at its address is not the one the
request cordoned) or `cordonKept` (the cordon is not known to be the
request's: an agent of an earlier release did not say which Node it
cordoned, or an earlier session did not hear the answer to its cordon;
on a machine found at the version, or on the only node that takes pods,
the node is not read and may not be cordoned at all): check it, and
uncordon it with `kubectl` if it is. A `resume` reaches a paused agent in the reply of
its next poll in that session; if the session is gone nothing takes it
until a new session of the agent takes the request over. A paused request
never fails `agentLost` by time unless a caller asked to cancel it. A request still `pending` after thirty minutes fails
`notTaken` before it is ever given, so that one made long ago is never run
by surprise (an agent may be given a request up to thirty minutes after it
was made, and begin it up to ten minutes later); one given to the agent
that it says nothing of for ten minutes fails `agentLost`, and so does a
canceled one whose end the agent does not report within its
`drainTimeoutSeconds` and ten minutes. What the agent reports of a request
the hub ended this way is still kept, until the agent's own report of its
end. Reads show the ends at once; the hub records them with their audit
entries when it next touches the cluster, and its sweep does when nobody
does.

**Who.** Operators of the cluster make, cancel and resume; its viewers
read and list them (`GET .../upgrade-requests`, newest first, filtered by
`state`). Each call is audited; the end of a request is an entry of the
hub (`endUpgradeRequest`, actor `system`). Every change is an
`upgradeRequest` event of the stream. The newest 100 requests of a cluster
are kept; older ones that ended are deleted.

**In the console.** On a cluster whose agent manages and whose setting
`apply` is `onRequest`, the cluster's tree has **Upgrades**
(`/clusters/<id>/upgrades`): the newest requests, filtered by state, and
**Upgrade Talos…**, which an operator presses (a viewer, an observe
cluster and paused requests get the reason beside it). The wizard
(`/clusters/<id>/upgrades/new`, its step and version in the address) has
five steps: what (Talos; Kubernetes is upgraded with `talosctl
upgrade-k8s`), the version (the [upgrade targets](#upgrade-targets), newest
first, marked patch, next minor and newest patch; a version a check fails
cannot be picked, and a stale or shortened list is said), the checks (the
five, and the two only the agent makes, said as the agent's: the
installer's signature before any machine changes, and disruption budgets
that stop the drain on their machine), the options (all machines or
chosen ones, drain and its timeout, workers at once, a pause after the
first worker, and two control planes only when the cluster has two and
the box is ticked), and the review: every machine in the order the agent
takes it (the agent's own machine goes last; the hub does not say which
it is). Start makes the request with an `Idempotency-Key` and opens its
page (`/clusters/<id>/upgrades/<request>`), which follows the request on
the event stream: each machine's step, the version it ran and the time,
**Stop after this machine** (a cancel; **Cancel** while it is pending)
and **Resume** when it is paused, and, after an end, what a machine was
left in with its commands: `talosctl -n <address> reboot` or `rollback`
for a version installed and not rebooted, `talosctl -n <address> dmesg`
for one Talos rolled back, `kubectl uncordon <node>` for a cordon that may
remain. Stop is not a rollback: machines already upgraded stay upgraded.

## Upgrade targets

`GET /api/v1alpha1/clusters/{clusterId}/upgrade-targets`, for the
cluster's viewers, lists the Talos versions an upgrade request may name
for the cluster, with what the hub checks of each before a request is
made ([ADR-0103](adr/0103-upgrade-targets.md)); with `?kind=kubernetes`,
the Kubernetes versions ([below](#kubernetes-targets)). The answer says
its `kind`. It is made at each read
from the hub's list of versions and from the cluster's view; nothing is
asked of the cluster and nothing is stored.

**The versions** are the stable ones of the list newer than the oldest
version a machine of the cluster runs (every one when no machine's version
is known), newest first, at most 100 (`truncated` says when more
qualified). Each says its `relation` to that
oldest version (`patch`, `nextMinor`, `other`) and whether it is the
newest of its minor (`newestPatch`). The list comes from the image
factory (`--talos-factory-url`), read at the first read of the targets
(never at the hub's start) and kept for an hour, one read at a time shared
by every caller, on a context of its own bounded by 10 s; or from a file
(`--talos-versions-file`) for an offline hub. `source` says which and
`listedAt` when it was read (the file: when it last changed). A failed
read, or a list without a stable version, answers the last good copy with
`stale: true`, is logged once, and the factory is not asked again for a
minute; a caller that goes away is not a failure. With no list and no copy
the read answers 502 with `versionList` (`noSource` or `unreadable`), so
that a client tells it from a proxy's 502.

The checks of the cluster's view are judged only while its agent reports:
when the attachment is not `connected`, `path`, `kubernetes` and `etcd`
are `unknown` (`viewNotCurrent`). `observedAt` says when the view was
reported.

**The checks**, each `pass`, `warn`, `fail` or `unknown` with a word and,
where the word says so, a count of machines:

| Check | What the hub reads | Words |
|---|---|---|
| `path` | each machine's Talos version, against the step the Talos tables built into the hub allow; a machine on a newer version fails it (`wouldDowngrade`) | `supported`, `notSupported`, `wouldDowngrade`, `machineVersionUnknown`, `targetUnknown`, `noMachines`, `viewNotCurrent` |
| `kubernetes` | each machine's kubelet version, against the Kubernetes the version supports | `supported`, `notSupported`, `kubernetesUnknown`, `targetUnknown`, `noMachines`, `viewNotCurrent` |
| `etcd` | the members of the cluster's view: healthy, voting, one per control plane; one or two control planes warn | `healthy`, `oneControlPlane`, `twoControlPlanes`, `memberUnhealthy`, `memberUnknown`, `learner`, `membersNotControlPlanes`, `notReported`, `viewNotCurrent` |
| `agent` | the setting `apply`, the agent's mode and its word that it runs upgrade requests | `runsUpgrades`, `applyOff`, `agentObserves`, `agentCannotUpgrade` |
| `open` | an unfinished upgrade request, apply request or agent update | `nothingOpen`, `upgradeOpen`, `applyOpen`, `agentUpdateOpen` |

A version newer than the hub's Talos tables know is `unknown`
(`targetUnknown`), never `pass`: the agent checks again with its own.
`notChecked` names what the hub never checks, in every answer: the
installer of each machine's schematic and its signature, which the agent
checks for the whole request before any machine changes, and disruption
budgets, which stop a drain (`drainBlocked`).

### Kubernetes targets

`?kind=kubernetes` lists at most two versions, newest first: the newest
patch of the minor after the lowest Kubernetes the cluster runs
(`nextMinor`), and the newest patch of that minor when it is newer than
the lowest (`patch`); never a later minor and never a pre-release. The
lowest is taken over every machine's kubelet and the versions of the
control plane's apiserver, controller manager and scheduler; with none
known the list is empty. The versions come from the Kubernetes project's
release markers (`--kubernetes-release-url`, `GET <url>/stable-1.N.txt`,
one line such as `v1.37.3`; the files kubeadm reads for its version
labels): only the two minors the cluster needs, each read when first
needed and kept for an hour, one read per minor at a time, bounded by
10 s and 64 bytes, a redirect followed only on the same host. A marker
that is not a stable version of the minor asked is refused; a minor with
no stable release yet (404) offers nothing. A failure answers the last
good copy of that minor (`stale`) and the marker is not asked again for a
minute; with no copy, 502 `unreadable`. An offline hub lists the versions
in `--talos-versions-file` (`source` `file`); a file without them answers
502 `noSource`. `source` is `release` for the markers.

The checks are the same five, read for this kind: `path` holds the step
from the lowest version (`supported`, `wouldDowngrade` with the machines
that run a newer one, `skipsMinor`, `kubernetesUnknown`), `kubernetes`
whether the Talos of every machine supports the version (`supported`,
`notSupported`, `targetUnknown` for a Talos newer than the hub's tables,
`machineVersionUnknown`), `etcd` passes two control planes (nothing is
rebooted), and `agent` also needs the agent's word for this kind
(`agentCannotUpgradeKubernetes`). `notChecked` names
`disruptionBudgets`, which hold the agent's drain when the request drains,
and `removedApis`, `removedFlags` and `imageSignatures`, which the agent
checks before any machine changes: objects of APIs the version removes and
flags of the configuration that it removed (on a minor step, as `talosctl
upgrade-k8s --to <version> --dry-run` does), and the signatures of the
Kubernetes images the request sets (see [agent.md](agent.md)).

## A cluster's settings

`GET /clusters/{clusterId}/settings`, for a viewer of the cluster: the
fields the manage mode may change on a running machine, as the agent read
them from every machine in its last snapshot, in sections (the document
and the first names of the path). Per field: its kind, on how many
machines it is set, how many have another value than the most common one,
and at most eight values, the first without machine ids and the others
with at most 16. A value is in clear only for the kinds safe by type
(`bool`, `number`, `enum`, `duration`, `address`, `prefix`, `label`,
`taint`); free text and lists are counted by their digests, which are not
served; secrets are not compared. `read: notReported` says the agent sends
none (an image older than the hub). The view is a cache, rebuilt at each
report, of at most 4096 fields ([ADR-0084](adr/0084-cluster-settings.md)).

`POST /clusters/{clusterId}/intent/edits` and
`POST /clusters/{clusterId}/intent/layers/{layerId}/edits`, for an
operator of the cluster with If-Match: field edits (document, path as the
settings name it, value, written as a bool, a number or a string) merged
into the one document of their kind of the text or the layer, added when
there is none, then saved as a replace with every check of the intent. A
path through a value that is not a map, or a key known only by its digest,
gets 422; a cluster without an intent gets 404. An empty value on the path
becomes the map the path goes through; empty documents, and a text of
comments only, are kept. The result is computed before If-Match is
compared: edits that leave the text as it is answer 200 with the object as
it is, whatever If-Match says, so the same request sent twice gives the
same result.

The hub checks every settings object of a chunk before it takes it: a
document of the manage mode's lists, a kind of the closed list, a value in
the form of its kind (in clear only for a shown kind, a digest for `text`
and `list`, withheld for `secret`), a label or taint value only directly
under the node's labels or taints maps, nothing else in clear under extra
arguments, sysctls, sysfs, annotations, labels or taints, no value in
clear at a field named for a secret, a path in the form of a setting that
the lists of a supported line allow, at most 1024 fields. A chunk that
fails is refused whole.

## Import from the cluster

`GET /clusters/{clusterId}/intent/import-proposal`, for an operator of
the cluster: a proposal for the intent's first version, made from the
agent's last report of the cluster's settings, as ready text by part
([ADR-0102](adr/0102-intent-import-proposal.md)). It stores nothing. The
settings are the fields the manage mode may change; nothing else of a
machine's configuration reaches the hub, so nothing else is proposed or
listed.

- A value in clear equal on every machine goes to the intent's text;
  equal on every machine of a role but not on all, to a layer of that
  role; any other value in clear, to a layer of its machine. Together the
  parts give each machine its own values.
- An intent holds at most 100 layers: past that bound the layers of the
  machines last by id are not proposed, and `layersNotProposed` counts
  them.
- Left out and listed with the machines they are set on: settings the hub
  holds only as a digest (free text, lists, a map key known by its digest)
  or withheld, and the kubelet's image (`machine.kubelet.image`), which
  upgrades own. A map key named `image` is a key like any other.
- Each part is checked as a save checks a text; a part a save would refuse
  is listed in `refusedParts` with its refused parts (`refused`), and one
  whose values cannot be written as one text with `notWritten`.
- 409, with the reason in `conflict`: the cluster has an intent
  (`hasIntent`); the agent has not reported its settings since this hub
  began keeping what an import needs (`notReported`); the last report read
  no machine's settings (`noMachineRead`), not every machine's
  (`machinesNotRead`) or not the member list whole (`membersNotRead`); the
  report holds more than the hub keeps (`tooMany`); the cluster's machines
  are not the report's (`machinesChanged`).

The console's page "Import from the cluster", on the Base and layers page of a
cluster with no intent, shows the parts with a tick each (the base and the
role layers ticked, one machine's patch not) and saves the ticked ones with
`createClusterIntent`, then `createIntentLayer`, one version each. A save
that fails part way keeps the page and says how many parts were saved;
saving again sends the same requests with the same idempotency keys.

## What the hub takes from an agent

A report of an agent is checked whole before any of it is written, and a
report that fails is refused whole:

- at most 5000 machines, 1000 changes and 16 MiB;
- every observed value is exactly a clear value or a digest of the
  contract;
- no value in clear at a field path whose last name ends in `key`,
  `token`, `secret`, `password` or `passphrase`, and none longer than 512
  bytes;
- no text anywhere that has the form of key material: a PEM block, or the
  base64 text of one.

The hub keeps the newest 10000 changes of a cluster and deletes older ones.

Which values leave a cluster in clear is the agent's rule
([ADR-0015](adr/0015-allow-list-and-digests.md)). The check here is a net
under that rule: a secret in clear that sits at a path with another name
and does not look like a key is not recognised by the hub.

## Limits

- **An agent has connected from a cluster only in the stand tests.**
  `make stand-e2e` runs this binary beside a stand of two machines (one
  control plane, one worker); the agent in the cluster enrols, opens a
  session and publishes one snapshot, and the API shows it
  ([how this is checked](attach.md#how-this-is-checked)). It was run on
  virtual machines on Talos 1.13 and 1.14, and CI runs it on Talos 1.14 in
  Docker when started by hand ([the stand test in CI](design/stand-ci.md)). The listener was
  reached from the stand's own network, without a proxy or a load balancer
  in front.
- **The versions of the kubelet and of Kubernetes are the tags of the
  images the machine configuration names**, of the kubelet on each machine
  and of the API server on a control plane machine: Kubernetes itself is
  not asked. A configuration that names an image without a version in its
  tag shows none.
- **The link has no limits of its own yet** on connections or requests per
  peer, beyond the timeouts every listener of the hub has.
- **The record of the CA is in the store, so it is as old as the store.**
  A store from before the record, or one whose record an operator removed,
  takes whatever CA it finds next, or makes one when it finds none.
- **One process serves the event stream.** With the API and the jobs in
  separate processes, or with several API replicas, an event made in one
  process is not sent to the streams of another.
- **Lists read their whole collection** from the store and filter, sort and
  page in the hub. That fits fleets of some thousands of machines: a
  search (`q`) over 1,000 machines answers its first page of 100 in about
  6 ms on the project's test machine
  ([ADR-0079](adr/0079-search-in-lists.md)). The
  audit log is the exception: it is read from the store in its order, 500
  entries at a time, until a page is full, so a list with a filter that
  matches little walks far. The audit log itself grows without a limit.
- **Nothing limits how many** tokens a person, join tokens a cluster or
  operations a fleet has, and expired tokens and used or expired join
  tokens are not deleted.
- **Observed changes are kept only in the hub.** A wiped hub does not get
  them back from a cluster.
- **An audit entry is written after its call**, as a separate write that
  does not depend on the caller staying connected. If the write fails the
  call may have taken effect: the caller is answered 500 and told so, and
  the failure is logged with the entry and counted.
- **Groups can be stale.** A person who leaves a group at the provider
  keeps the group's access until their groups are read again: at most
  `--groups-refresh` later while the hub runs and holds a refresh token
  for them, and otherwise until they sign in again, at most
  `--groups-max-age` after their groups were last read; so do their tokens
  and their open sessions. The refresh tokens are in memory only: a
  restart, or another replica, falls back to `--groups-max-age`.
- **A cluster's intent kept by an earlier build can become unreadable.**
  When a later hub refuses a stored text for any reason (a field its Talos
  machinery now redacts, a tag of the text's own, more empty values than it
  checks, or any rule added since), the API no longer serves the text or
  its digest: the intent's read, the list of its paths and the reads of
  its kept versions name the refused lines, paths and reasons, the agent
  is given nothing, and no comparison is shown. The owner replaces the text, with the etag of the read; keep a
  copy of what you declare where you keep your own records.
- **Targeted layers need an agent that takes them.** An agent of an
  earlier version is given no intent that has layers: its machines show
  "not compared", and an apply request on such an intent is refused
  (`agentCannotLayer`) until the agent is updated, or its pod restarted
  after this hub's upgrade. A write of a layer gives the intent its next
  version, so reports made against the version before read as outdated
  until the agent compares again, and an apply request running on that
  version stops (`intentChanged`). A label target matches the labels the
  agent read before a comparison or rollout began, never labels the same
  rollout sets. A path of one part of the intent under a path of another
  part that reaches the same machine leaves that machine not compared. A
  layer for a machine that left the cluster's view, or whose address
  changed, is compared on no machine, and an apply request on the intent
  is refused (`machineLayerUnresolved`) until the layer is replaced or
  deleted; the layer's read does not say so yet.
- **The validation of a text is advice on generated configurations.**
  The hub judges configurations it generates for each line with the Talos
  machinery of its newest line, not the machines' own: a problem that
  comes from a machine's own settings is seen only by the agent's
  comparison, and a field only a newer line knows reads as a warning on an
  older line. A labels target is validated on both roles.
- **A deleted user can come back.** Deleting a user removes their role
  bindings, tokens and sessions; if the provider still signs them in, they
  are made known again, with the access of their groups. To keep a person
  out, disable them.
- **The audit log names the address of the connection**, which behind a
  proxy is the proxy's.
- **The ops listener has no authentication** and listens on every
  interface by default; keep `/metrics` off networks that are not yours.
  Without `--tls-cert-file` the public listener speaks plain HTTP, for a
  proxy in front that terminates TLS: tokens must not cross a network in
  clear.
- **No rate limit.** Refused requests are counted, not limited. Nothing
  limits how many event streams a caller holds open.
- **The trace exporter takes no credentials.** A collector that needs them
  is reached through a local one.
- **The lease of the jobs uses the replicas' own clocks**, which must agree
  to within a few seconds.
- **PostgreSQL stores what SQLite stores, and nothing is shared between
  replicas but the database.** With several replicas the leases and the
  audit log are shared; the event stream is not (see above).
- **The agent link is served by one replica.** Its sessions, the snapshots
  being assembled, the memory of the snapshots published last and the link
  CA's files are those of one process ([several replicas](#several-replicas)).
- **All replicas run one version**: no rolling upgrade across a change of
  the schema. **PgBouncer in transaction mode is not supported.**
- **Writes of all replicas go one at a time**, through one lock of the
  database. It fits the write rate of an observing hub; it is not a way to
  spread writes.
- **The Helm chart runs SQLite only**: it always sets `--store-path`, which
  `--store-dsn-file` refuses next to it.
- **No move from SQLite to PostgreSQL.** A hub switched to a new store
  starts empty: what it observes is read again from the clusters, while
  users, role bindings, tokens, the audit log and the history of changes
  stay in the old store.
