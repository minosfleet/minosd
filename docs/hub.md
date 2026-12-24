# The hub

`minosd` is the hub: one binary. It serves the API with sign-in, the web
console, the background jobs and the agent link. It keeps a small store:
one SQLite file, or a PostgreSQL database that several replicas share.

Installing it is in [install](install.md); the manage mode (apply,
revert, upgrades) in [manage](manage.md).

## Roles

`--role` says what a process runs.

| Role | Runs |
|---|---|
| `api` | the API, sign-in, the console, the event stream |
| `worker` | background jobs; one replica at a time, by a lease |
| `gateway` | the agent link |
| `all` | everything (the default) |

## Settings

A setting is a flag, an environment variable (`MINOSD_` and the name in
capitals, `_` for `-`: `MINOSD_PUBLIC_URL`), or a key of the JSON file
named by `--config`: one object of strings, each name once. A flag beats
the environment, which beats the file. An empty variable counts as not
set: only a flag or the file empties a setting. No setting takes a
secret, only its file's path. `--version` prints the version; `GET
/api/v1alpha1/hub` and the foot of the console's sidebar show it.

| Flag | Default | Meaning |
|---|---|---|
| `--config` | none | JSON file of settings |
| `--role` | `all` | `api`, `gateway`, `worker` or `all` |
| `--listen` | `:8080` | API, sign-in and console |
| `--ops-listen` | `:9090` | `/healthz`, `/readyz`, `/metrics` |
| `--tls-cert-file`, `--tls-key-file` | none | TLS on the public listener; without them, plain HTTP behind a proxy |
| `--store-path` | `minosd.db` | the SQLite file |
| `--store-dsn-file` | none | file with a PostgreSQL connection string; replaces SQLite |
| `--store-password-file` | none | file with only the PostgreSQL password |
| `--store-user-file` | none | file with only the PostgreSQL user |
| `--link-listen` | `:8443` | where agents connect |
| `--link-public-address` | none | `host:port` agents reach the link at |
| `--link-ca-cert-file`, `--link-ca-key-file` | `link-ca.crt`, `link-ca.key` | the link CA, made at first start |
| `--public-url` | none | https address of the hub, no path |
| `--public-tls-pin` | none | `sha256//<base64>` of the key at `--public-url` when TLS ends in front |
| `--public-tls-trusted` | `false` | that certificate is publicly trusted |
| `--trusted-proxies` | none | addresses or ranges (none wider than /8, or /32 for IPv6) whose `X-Forwarded-For` names the client in the audit log, sign-in entries and the limits per client address; every address in a range is believed, so list only what nothing but the proxy holds |
| `--clients-dir` | the image's own | the release's `minosctl` archives and `checksums.txt`, served at `/clients/` with its own copy of `attach.sh` for the attach line; `none` for none |
| `--agent-image` | the hub's own | override of the observe image, by digest |
| `--agent-manage-image` | the hub's own | override of the manage image, by digest |
| `--agent-registry` | `ghcr.io/minosfleet` | mirror of the release's agent images |
| `--agent-manage-image-bundle-file` | none | the manage image's signature bundle, for registries without OCI referrers or offline hubs |
| `--oidc-issuer` | none | the identity provider's issuer URL |
| `--oidc-client-id` | none | the hub's client id there |
| `--oidc-client-secret-file` | none | client secret; none for a public client |
| `--oidc-scopes` | `profile,email` | scopes besides `openid`; add the groups scope |
| `--oidc-groups-claim` | `groups` | ID token claim with the groups |
| `--oidc-offline-access` | `true` | ask for `offline_access` |
| `--oidc-ca-file` | none | the provider's CAs, instead of the system's |
| `--bootstrap-admin-subject` | none | subject of the one admin without a binding |
| `--session-lifetime` | `12h` | longest session and login token |
| `--session-idle` | `1h` | session idle limit |
| `--groups-max-age` | `12h` | how long read groups grant access |
| `--groups-refresh` | `1h` | when groups are read again |
| `--agent-stale` | `2m` | no report this long: shown stale |
| `--agent-silence` | `3m` | no report this long: shown disconnected |
| `--talos-factory-url` | `https://factory.talos.dev` | source of Talos upgrade targets |
| `--kubernetes-release-url` | `https://dl.k8s.io/release` | source of Kubernetes upgrade targets |
| `--talos-versions-file` | none | JSON list of versions instead of both, for offline hubs |
| `--log-level` | `info` | `debug`, `info`, `warn`, `error` |
| `--otlp-endpoint` | none | OTLP/HTTP collector for traces |
| `--drain-delay` | `5s` | not ready this long before stopping |
| `--shutdown-grace` | `20s` | time for requests in flight |

An API process needs `--public-url`, `--oidc-issuer` and
`--oidc-client-id`: there is no mode without sign-in. A link process
needs `--link-public-address` and a link CA it can load. An API process
needs `--link-public-address` too, to make attach links.

## The API

The contract is `api/openapi.yaml` ([api/README.md](../api/README.md)).
The API lives under `/api/v1alpha1`. `minosctl` and the console use only
this API.

Every object has a stable id; objects you own have full create, read, update and delete (versions and the audit log are read-only). A
create with the same `Idempotency-Key` gives the same result; replaces
need `If-Match`. Long-running work is a resource with a state. Lists are
paged, filtered and searched (`q`) by the server. A query parameter an
operation does not declare gets 400, naming those it takes. No response
carries a cluster secret.

A request carries one credential: a bearer token or the session cookie.

## Sign-in

The hub signs people in through an OpenID Connect provider only.
Register it as a client with the redirect address
`<public-url>/auth/callback`, and `<public-url>/` as a post-logout
redirect. The hub keeps the provider's ID and refresh tokens in memory
only.

The session cookie is `__Host-minosd-session` (HttpOnly, Secure,
SameSite=Lax); the store keeps its hash.

### Sign-out

Sign-out ends the hub's session first. It ends the provider's session
too when the provider advertises an `end_session_endpoint` on the
issuer's host; otherwise the page says the provider may still have you
signed in. The way back to the hub needs the ID token, which the hub
holds in memory: after a restart, or when another replica serves the
sign-out, the provider ends on its own page. Give the issuer a DNS name,
not an IP address.

### Groups read again

Groups come from the ID token at sign-in and count for
`--groups-max-age`. With `offline_access` the hub reads them again
through the refresh token after `--groups-refresh`. A refused refresh
ends the person's sessions, unless another replica signed them in since;
an unreachable provider leaves the groups until `--groups-max-age`.

A person who leaves a group keeps its access for up to
`--groups-refresh`, or `--groups-max-age` after a restart or on another
replica.

On Keycloak 26.1 and later, `offline_access` ends the SSO session: people
type their password at the next sign-in. `--oidc-offline-access=false`
keeps SSO; groups then age out by `--groups-max-age`.

`minosctl login --hub-url https://HOST` signs in through the browser and
saves a login token. It needs nothing more at the provider.

## Roles and tokens

| Role | May |
|---|---|
| viewer | read the clusters it covers, without the text of patches |
| operator | also read patches, rename, detach, manage join tokens, edit configurations; attach with a fleet grant |
| admin | fleet only: also users, role bindings, cluster labels, groups and the audit log |

A role binding names a user or a group, and covers the fleet, chosen
clusters, or clusters by labels. Bindings are read at every request, so
a change counts at once. Changing a cluster's labels needs `admin`.

A new person may do nothing until bound. `--bootstrap-admin-subject` is
the first admin and the way back ([install](install.md)). To keep a
person out, disable them: a deleted user who can still sign in comes
back.

`minosctl whoami` (`GET /me`) says who you are and what you may do. A
cluster's Access tab lists who reaches it.

**Tokens for programs** are made by a signed-in person for at most what
they hold, by fleet or clusters, for at most 366 days, shown once. A
token grants what both it and its creator hold at each use. If the
creator's access comes from a group, the token stops when their groups go
stale: for CI, bind the creator by name.

A **login token** from `minosctl login` acts as the person, for
`--session-lifetime`.

## The web interface

The hub serves the console on every path outside `/api` and `/auth`. It
uses the session cookie and holds no token. It makes no request to any
other site. A value shown once (a join token, a program's token) stays
in the clipboard after you copy it.

- Every response of the interface carries these headers:

  | Header | Value | Why |
  |---|---|---|
  | `Content-Security-Policy` | `default-src 'none'; script-src 'self'; style-src 'self' 'sha256-38RhXrc7EdReTKsOm23ZPOCUgniTUUcjky8QOOrQx6o=' 'sha256-gYiS/BvZvRcK27JIXTuwhZ3hs2+VJ1X+2gUlE+farlg='; img-src 'self'; connect-src 'self'; worker-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'` | Only the hub's own files and API; no inline script, no remote origin, no font, no frame, no worker. The hub adds the origin of `--oidc-issuer` to `form-action`: the sign-out form may be redirected to the provider's sign-out, and a browser checks each redirect of a form against it. The two hashes are style elements of the interface's component library: one wherever a button or another pressable element is shown, one while a dialog is open on an iPhone or an iPad. Trusted Types keep strings out of HTML and script sinks. The page itself (`index.html`) adds `'nonce-…'` to `style-src`, new on each response: the YAML editor's style element carries it |
  | `X-Content-Type-Options` | `nosniff` | a file is only what its type says |
  | `Referrer-Policy` | `no-referrer` | no address of the hub (a cluster's id in a path) reaches another site |
  | `X-Frame-Options` | `DENY` | no framing, for browsers that do not read `frame-ancestors` |
  | `Cross-Origin-Opener-Policy` | `same-origin` | a window of another site gets no handle on the interface |
  | `Cross-Origin-Resource-Policy` | `same-origin` | another site cannot load the interface's files |

The hub sets no `Strict-Transport-Security`: set it where TLS ends.

While a cluster's agent is stale or disconnected, or the console's live
stream is lost, the console shows its last values grey, marked "last
known".

## The agent link

Agents connect outward to `--link-listen` over TLS 1.3, with client
certificates of the hub's link CA. An agent gets one by enrolling with a
single-use join token. Do not put a TLS-ending proxy in front of the
link. Detach or a new enrolment ends the old certificate at its next
request. The hub never dials an agent; a manage agent fetches its requests (applies, upgrades, updates) in its polls.

**The link CA** is the trust root of the fleet: its key can stand for the
hub towards every agent. It gives no access to any cluster.

- The hub creates it at first start, when neither file exists, and logs
  and records its fingerprint.
- Afterwards it starts only with that CA, and says what to restore when
  the files are gone.
- The key must be mode 0600 and owned by the hub's user.
- Back both files up. Losing them means attaching every cluster again.

`minosctl link-ca` saves the CA certificate.

## The agent's images

A release hub hands out its own version's agent images: the observe image
for attach, the manage image for `minosctl manage on` and agent updates.
At start it checks each image's signature from this project's release
workflow. Its own release images must pass; an override that fails the check is still handed out as set, with a warning. Until an image
passes, there are no attach links or updates.

`--agent-image` and `--agent-manage-image` override them. The hub warns
in its log and on the Agent card when an override is older than itself.
`minosctl attach --link` takes an observe override only with
`--trust-agent-image` naming it, unless it is a signed release of
minosctl's own version (any signed release, for a development build of
minosctl). `minosctl attach --apply` without a link checks its `--agent-image`
the same way, and `minosctl manage on|off` the image it is given, as the
manage or the observe agent.
A hub not built from a release needs both overrides.

## Attach links

An attach link serves one cluster's agent manifest once
([attach](attach.md)). It lives one hour by default (15 minutes to 24
hours); the hub keeps its hash.

- The first fetch returns the manifest with a single-use join token, and
  is audited. Every other fetch gets 404.
- A run of the attach line claims its link first (`POST
  /attach/<value>/claim`, with a key it holds in memory). The claimed
  link serves that run only: its fetch and its progress reports
  (`POST /attach/<value>/progress`) are signed by that key and must be
  within five minutes of the hub's clock, the claim too. A fetch or
  report it did not sign, or a claim with another key, gets 409, naming
  when and from which host it was claimed, and is audited. A claim
  spends nothing.
- The link takes the run's steps (counts, versions, the mode) until an
  hour after its fetch and shows them, for the Attach panel. A link
  nobody claimed is fetched as before.
- A new link ends the cluster's unfetched links, claimed or not; the
  agent's enrolment ends them all.
- The link value is never logged or cached.
- The printed commands pin the key of `--public-url`. Behind a proxy, set
  `--public-tls-pin` or `--public-tls-trusted`.

The hub writes what your `kubectl` applies. Read it first, or use
`minosctl attach`, which renders it locally.

## What it tells you

- **Logs:** JSON lines on standard output; never a credential, body or
  query string.
- **Metrics:** `/metrics` on the ops listener: requests, refusals
  (`minosd_auth_refused_total`, `minosd_link_refused_total`), store
  latency, the leader. Watch `minosd_store_up` (0: unreachable),
  `minosd_link_publication_gate_wait_seconds` (p95 above 1 s: reports
  queue) and `minosd_store_writer_wait_duration_seconds` (p95 above
  50 ms).
- **Health:** `/healthz` while running; `/readyz` once listeners serve
  and the store reads.
- **Traces:** with `--otlp-endpoint`, no credentials.
- **Audit log:** for admins, through the API: every change, refused ones
  too, sign-in and sign-out; not refused reads. Append-only.

No alert rules ship. The ops listener has no authentication: keep it
private.

## What is in the store

No cluster secret. Every table is classed:

- **minosd-owned:** clusters' records, users, bindings, tokens and
  sessions (as hashes), the audit log, configurations and their last 100
  versions, requests, notifications, observed changes, the link CA's
  certificate (never its key).
- **cache:** what agents reported; a new hub reads it again.

Losing the store loses only the hub's own records. Back up the store and
the link CA ([install](install.md)).

## PostgreSQL

`--store-dsn-file` names a connection string file. Give the hub its own
database and a role that is not a superuser.

- Passwords come from files; `PGPASSWORD` is refused.
- Use `sslmode=verify-full`.
- Writes go one at a time under a database lock. The hub sets
  `idle_in_transaction_session_timeout` to one minute, so a stuck replica
  frees it.
- PgBouncer in transaction mode is not supported.
- Tested on PostgreSQL 18.

No move from SQLite: a new store starts empty.

### Several replicas

Replicas on one database share the API, sign-in and jobs. Their clocks
must agree.

- **One process runs the link** (`gateway` or `all`); route the link
  port to it only.
- **API processes** read the link CA certificate from the store; give them
  the gateway's `--link-public-address`.
- **Events** reach only streams on the process that made them.
- **One version:** stop old replicas before starting new ones.

## Limits

- No rate limits, except on attach link fetches and claims: five, then
  one every six seconds per client address; progress reports: twenty,
  then one every six seconds; the client files and the link CA: ten, then
  one every six seconds.
- Ended login tokens are deleted; tokens you made and join tokens
  are not.
- The audit log grows without limit. Behind a proxy it names the
  proxy unless `--trusted-proxies` lists it.
- An `X-Forwarded-For` entry with a port (`ip:port`) or a bracketed IPv6
  is not read: the audit log names the proxy.
- Observed changes are not recovered after a wipe.
- An audit entry is written after its call: when that write fails, the
  call may have taken effect, and the caller gets 500.
- Kubernetes versions are read from image tags.
- Agent reports are checked for key material, as a net.

More in [limits](limits.md).
