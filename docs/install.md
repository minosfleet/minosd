# Installing the hub

The hub is one static binary: on one machine under systemd, in a
container, or in Kubernetes with the Helm chart. To try it from an empty
machine, with a provider and a test cluster, start with the
[quickstart](quickstart.md). Every setting is in
[the hub](hub.md). Each release publishes:

| What | Where |
|---|---|
| the hub | `ghcr.io/minosfleet/minosd:vX.Y.Z` |
| the agent, observe mode | `ghcr.io/minosfleet/minosd-agent:vX.Y.Z` |
| the agent, manage mode | `ghcr.io/minosfleet/minosd-agent-manage:vX.Y.Z` |
| the chart | `oci://ghcr.io/minosfleet/charts/minosd`, version `X.Y.Z` |
| the binaries | `minosd_<version>_<os>_<arch>.tar.gz` for `linux_amd64`, `linux_arm64`, `darwin_arm64` |

Images are for `linux/amd64` and `linux/arm64`; use them by digest. The
hub hands out its own release's agent images once their signatures verify.
To verify a release, see [releases](release.md).

## What you need

- An OpenID Connect provider. There is no mode without sign-in.
- An https address: a proxy that ends TLS, or a certificate the hub serves.
- Writable storage that keeps file owners and modes, for SQLite and the
  link CA (or PostgreSQL, plus storage for the link CA).
- An address and port for the agent link, with no TLS-ending proxy.
- Outbound HTTPS to the provider, `ghcr.io` (or a mirror),
  `factory.talos.dev` and `dl.k8s.io`.

## Ports

| Port | Listens | Open to |
|---|---|---|
| 8080 | the API and the console; plain HTTP unless the hub has its own certificate | only your TLS proxy or Ingress |
| 8443 | the agent link, TLS of the hub's link CA | every attached cluster, directly: no proxy may end its TLS |
| 9090 | health (`/healthz`, `/readyz`) and metrics | only your monitoring |
| 443 | your proxy, in front of 8080 | people, `minosctl` and API clients |

The hub connects out to the identity provider, `ghcr.io` (or your mirror),
`factory.talos.dev` and `dl.k8s.io` (Kubernetes versions), over HTTPS. It never connects to a cluster: the
agents dial 8443.

## One machine

The hub on one Linux machine with systemd: the release's binary, the unit
and settings from [`deploy/systemd`](../deploy/systemd), SQLite in the
state directory, and a proxy that ends TLS. Ports 443 and 8443 face the
network; 8080 and 9090 stay on the loopback address.

Download and verify, with [cosign](https://docs.sigstore.dev/) 3:

```sh
v=X.Y.Z arch=amd64              # or arm64
base=https://github.com/minosfleet/minosd/releases/download/v$v
curl -fsSLO "$base/minosd_${v}_linux_${arch}.tar.gz"
curl -fsSLO "$base/checksums.txt"
curl -fsSLO "$base/checksums.txt.sigstore.json"
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/minosfleet/minosd/.github/workflows/release.yml@refs/tags/v$v" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --ignore-missing -c checksums.txt
tar xzf "minosd_${v}_linux_${arch}.tar.gz" minosd

src=https://raw.githubusercontent.com/minosfleet/minosd/v$v/deploy/systemd
curl -fsSLO "$src/minosd.service"
curl -fsSLO "$src/minosd.json"
```

The signature does not cover the two `deploy/systemd` files: read them.

Edit `minosd.json` first:

- `public-url` is the proxy's address. Keep `public-tls-trusted` for a
  publicly trusted certificate; otherwise remove it and set
  `public-tls-pin`.
- `link-public-address` is the name and port agents dial.
- `oidc-issuer` and `oidc-client-id` are your provider's. Put the client
  secret alone in a file `oidc-client-secret` beside the others.
- `bootstrap-admin-subject` is your subject at the provider.
- `trusted-proxies` lists the proxy on this machine, so the audit log
  and the limits per client address see clients, not the proxy.
  Remove it if no proxy runs here.

As root, in the directory that holds the four files:

<!-- make vm-test runs the next block -->
```sh
sudo useradd --system --user-group --no-create-home \
  --home-dir /var/lib/minosd --shell /usr/sbin/nologin minosd
sudo install -m 0755 minosd /usr/local/bin/minosd
sudo install -d -m 0750 -g minosd /etc/minosd
sudo install -m 0640 -g minosd minosd.json /etc/minosd/minosd.json
sudo install -m 0640 -g minosd oidc-client-secret /etc/minosd/oidc-client-secret
sudo install -m 0644 minosd.service /etc/systemd/system/minosd.service
sudo systemctl daemon-reload
sudo systemctl enable --now minosd
```

```sh
systemctl status minosd
journalctl -u minosd                          # the hub's JSON log
curl -fsS http://127.0.0.1:9090/readyz        # ready
```

Then remove your copy of `oidc-client-secret`. The hub creates its
database and link CA in `/var/lib/minosd`. The unit runs it sandboxed, as
`minosd`, with no capabilities; put local changes in a drop-in
(`systemctl edit minosd`).

Any proxy that ends TLS, forwards to `127.0.0.1:8080` and passes event
streams unbuffered will do. With Caddy:

```caddyfile
minosd.example.com {
	reverse_proxy 127.0.0.1:8080
}
```

Set `Strict-Transport-Security` at the proxy. Open port 8443 to the
clusters as it is.

The attach line fetches `minosctl` from the hub. To serve it, put the
release's three `minosctl_${v}_*.tar.gz` and `checksums.txt` in one
directory, such as `/usr/local/share/minosd/clients`, and set
`clients-dir` to it. The hub checks each archive against the list at the
start and serves only its own version: replace the directory with the
binary when you upgrade. A directory of another version leaves
`/clients/` off, with a warning in the log.

## A container

The image holds the binary and the release's `minosctl` archives, which
it serves for the attach line. It runs as user 65532 and has no shell:

```sh
mkdir -p /srv/minosd/data
sudo chown 65532:65532 /srv/minosd/data

docker run --read-only --tmpfs /tmp --user 65532:65532 \
  -p 127.0.0.1:8080:8080 -p 8443:8443 \
  -v /srv/minosd/data:/var/lib/minosd \
  -v /srv/minosd/oidc-client-secret:/run/secrets/minosd/oidc-client-secret:ro \
  -e MINOSD_STORE_PATH=/var/lib/minosd/minosd.db \
  -e MINOSD_LINK_PUBLIC_ADDRESS=minosd-link.example.com:8443 \
  -e MINOSD_LINK_CA_CERT_FILE=/var/lib/minosd/link-ca.crt \
  -e MINOSD_LINK_CA_KEY_FILE=/var/lib/minosd/link-ca.key \
  -e MINOSD_PUBLIC_URL=https://minosd.example.com \
  -e MINOSD_OIDC_ISSUER=https://idp.example.com \
  -e MINOSD_OIDC_CLIENT_ID=minosd \
  -e MINOSD_OIDC_CLIENT_SECRET_FILE=/run/secrets/minosd/oidc-client-secret \
  ghcr.io/minosfleet/minosd@sha256:...
```

Set the store and link CA paths: the defaults are on the read-only root.
Take the digest from the release notes.

The archives name the hub's version at `/clients/checksums.txt`. Set
`MINOSD_CLIENTS_DIR=none` to serve none.

## The Helm chart

For production in Kubernetes, and the way to high availability with
PostgreSQL. One Deployment, Services for the API (8080), the agent link (8443) and
the ops port (9090: health and metrics), a claim, a ServiceAccount without
a token and a NetworkPolicy. Kubernetes 1.34 or later.

```yaml
# values.yaml
hub:
  publicURL: https://minosd.example.com
  link:
    publicAddress: minosd-link.example.com:8443   # where agents reach the link
  oidc:
    issuer: https://idp.example.com
    clientID: minosd
    clientSecret:
      existingSecret: minosd-oidc   # leave out for a public client
  bootstrapAdminSubject: "<your subject>"   # see "The first admin"
```

```sh
kubectl create namespace minosd
kubectl -n minosd create secret generic minosd-oidc --from-file=client-secret=./client-secret
pulled=$(helm pull oci://ghcr.io/minosfleet/charts/minosd --version X.Y.Z 2>&1)
grep -qx 'Digest: sha256:<the chart digest in the release notes>' <<<"$pulled" || exit 1
# verify that digest and the hub's image: docs/release.md
helm install minosd ./minosd-X.Y.Z.tgz -n minosd -f values.yaml
```

- Install the file you verified, not the tag again.
- Not into `minosd-system`: `minosctl attach` puts the agent there.
- Upgrade with `--reset-then-reuse-values`; `--reuse-values` keeps old
  image digests.

| Value | What it does |
|---|---|
| `hub.publicTLSTrusted` / `hub.publicTLSPin` | The proxy's certificate is publicly trusted, or its pin. Attach links need one. |
| `hub.oidc.scopes`, `groupsClaim`, `caConfigMap` | Scopes, the groups claim, the provider's private CA. |
| `hub.tls.existingSecret` | Certificate and key, when the hub ends TLS itself. A renewed pair is served within seconds of being written, without a restart. |
| `hub.trustedProxies` | Your Ingress controller's addresses, so the audit log names clients, not the proxy. |
| `image.repository`, `hub.agentRegistry` | Mirrors of the hub's image and of the agents' registry. |
| `hub.agentImage`, `hub.agentManageImage` | Override the agent images, by digest. Leave empty normally. |
| `store.type` | `sqlite` (default) or `postgres`. |
| `persistence.*` | The claim (1Gi), `existingClaim`, `keepOnUninstall` (on). |
| `service.link.*` | How the link is published (load balancer, node port). |

The chart takes no secret as a value: secrets come from Secrets you make,
mounted as files. The pod meets the "restricted" Pod Security Standard.
Use a block volume, not NFS: SQLite's write-ahead log fails there.

### PostgreSQL

`store.type: postgres` runs the hub on your database. Give it its own
database and a user that is not a superuser:

```yaml
store:
  type: postgres
  postgres:
    host: db.example.com        # one host, required
    database: minosd
    user: minosd
    existingSecret:
      name: minosd-db           # in the release namespace
      passwordKey: password
    sslMode: verify-full        # the default
    ca:
      configMap: { name: db-ca, key: ca.crt }   # if not publicly trusted
```

- CloudNativePG: copy its `<cluster>-app` Secret into the namespace with
  `userKey: username`; its `<cluster>-ca` goes under `ca.secret`.
- A new password needs `kubectl rollout restart`.
- A SQLite store cannot be moved here. Database backups are yours.
- `roles` can run `api` and `worker` apart with replicas; the agent link
  always runs one.

### The link CA

`link-ca.crt` and `link-ca.key` on the data volume, made at the first
start. The hub refuses a key that is a link, another user's or
group-readable, so a Secret cannot hold it. The volume holds the fleet's
key: treat its snapshots so.

- `minosctl link-ca --out ca.pem` saves the certificate for
  `minosctl attach --apply --hub-ca-file`. The key is never served.
- "mode 0600 or stricter" after a restore: `chmod 600 link-ca.key` from a
  pod mounting the claim as user 65532 without an `fsGroup`.

### Exposing the hub

The chart makes no Ingress. Put yours in front of port 8080, ending TLS
and passing `text/event-stream` unbuffered, and set `hub.publicURL`.

The agent link must reach the hub with TLS intact: the hub ends it with
its own CA and reads the agent's client certificate. Publish the Service
`<release>-link` (`service.link`), or a TCP pass-through, and set
`hub.link.publicAddress` to what agents dial.

The NetworkPolicy lets the hub out only to DNS and TCP 443. A provider on
another port needs `networkPolicy.egress`, which replaces the defaults:
keep DNS in it.

## Set up sign-in

Register the hub at your provider as an OpenID Connect client:

| Setting | Value |
|---|---|
| Flow | Authorization code (the hub always uses PKCE) |
| Redirect address | `<public-url>/auth/callback` |
| Post-logout redirect | `<public-url>/`, if the provider supports RP-initiated logout |
| Client type | Confidential with a secret, or public without one |
| Groups | In the ID token, under `groups` or the claim `oidc-groups-claim` names |

- Add the scope your provider needs for groups to `oidc-scopes` (default
  `profile,email`). For a private CA, set `oidc-ca-file`
  (`hub.oidc.caConfigMap`).
- The hub keeps no provider access token. The ID token and refresh token
  stay in memory only; groups are read again every hour.
- `GET /api/v1alpha1/me` says why someone has no groups, in
  `person.groupsClaim`: `absent` (not in the ID token), `distributed`
  (Entra ID with many groups; the hub never fetches it) or `malformed`.

### With Dex

- The subject encodes the user id and the connector. Sign in once and read
  it from `GET /api/v1alpha1/me`.
- Groups need the scope `groups` (`oidc-scopes: profile,email,groups`).
- `expiry.refreshTokens` must outlive the hub's hourly groups refresh.
- Sign-out at Dex needs `DEX_SESSIONS_ENABLED=true` and `<public-url>/` in
  `postLogoutRedirectURIs`.

### With Keycloak

- Issuer `https://<keycloak>/realms/<realm>`, a confidential client with
  the standard flow. The subject is the user's id (a UUID).
- Groups: a "Group Membership" mapper on the client's dedicated scope,
  claim `groups`, "Add to ID token" on. Keep `oidc-scopes` at
  `profile,email`: Keycloak refuses an unknown `groups` scope.
- "Full group path" is on by default: bind `/ops`, not `ops`.
- Put `<public-url>/` in "Valid post logout redirect URIs".
- With `offline_access` (the default), Keycloak 26.1 and later ends the
  SSO session, so people type their password next time.
  `hub.oidc.offlineAccess: false` keeps SSO; groups then age out after
  `groups-max-age`.

### With Auth0

- Keep the tenant setting "Refresh Token Revocation Deletes Grant" off, as
  it is by default since January 2021. The hub revokes the refresh token a
  new sign-in replaces; with the setting on, Auth0 ends the new one too, and
  the next read of the groups signs the person out.

## The first admin

A new person can do nothing until a role binding names them or a group of
theirs.

1. Set your subject (`sub`) at the provider as `bootstrap-admin-subject`
   (`hub.bootstrapAdminSubject`) and start the hub. That person is a fleet
   admin while the setting is there.
2. Sign in at `<public-url>/auth/login`.
3. On the Access screen, "Add access": a role, on all clusters or some, for
   a group or a person who has signed in once
   (`POST /api/v1alpha1/role-bindings` in the API).
4. For a group binding, sign in again and check the status line still
   shows your role. Then remove the setting and restart.

Bind automation's admin to a person directly: a group counts only for
`groups-max-age` after the member's last sign-in.

### The way back

When nobody can manage access, set `bootstrap-admin-subject` to someone
who can sign in and restart. A disabled user is enabled again, with a
warning in the log, and its old tokens work again: revoke them if one
leaked. Nobody can disable themselves or the bootstrap admin through the
API; remove the setting instead.

## The store and its backup

The store holds what is only the hub's: users, role bindings, tokens,
attachment records, the audit log, the history of changes. Losing it loses
those; the clusters lose nothing (see
[the FAQ](faq.md#the-hub-lost-its-state-what-now)). The rest is a cache
read again from the clusters.

Back up the database and both link CA files together. While the hub runs,
use SQLite's online backup as the hub's user:

```sh
sudo install -d -m 0700 -o minosd -g minosd /var/backups/minosd
sudo runuser -u minosd -- sqlite3 /var/lib/minosd/minosd.db \
  ".backup /var/backups/minosd/minosd.db"
sudo cp -p /var/lib/minosd/link-ca.crt /var/lib/minosd/link-ca.key /var/backups/minosd/
```

Copy it off the machine; it holds the fleet's key. Copying only the main
file of a running hub can miss its `-wal` file. To restore, stop the hub,
put the database and CA files back, owned by the hub's user, without the
old `-wal` and `-shm`, and start. In Kubernetes, use
`persistence.existingClaim`.

| What you restore | Result |
|---|---|
| Store and CA files | The hub starts as it was. |
| Store without CA files | Refused. To start over: `sqlite3 <store-path> "DELETE FROM link_ca"`; a new CA is made and every cluster is attached again. |
| CA files without store | The hub starts empty; clusters are attached again. |
| Another hub's CA files | Refused. |

The hub has no backup command, and the project has not tested a restore.

### Upgrade in place

Each release upgrades the store in place from the previous one. Back up
first and read the release notes. With the chart, `helm upgrade` the new
verified file with `--reset-then-reuse-values`. On one machine, replace
`/usr/local/bin/minosd` and `systemctl restart minosd`. The hub is down
until the new version is ready.

To go back to an earlier release, restore the backup made before the
upgrade: an earlier hub does not start on a newer store. (v0.2.0-alpha.20
and older do start, without a warning, and do not know all it holds.)

## Limits

- One pod on SQLite; on PostgreSQL the agent link is still one process.
- No move of a SQLite store into PostgreSQL.
- `minosctl` has no commands for role bindings or users.
- The images carry no licence files; see
  [the dependency record](dependencies.md).
- Not run by any check: the container command, the first-admin steps, a
  restore, the chart on a real PostgreSQL, the NetworkPolicy enforced.
