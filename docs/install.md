# Installing the hub

Each release publishes, besides the binaries, three images and the Helm
chart, all signed while the repository is public (see
[releases](release.md#what-a-release-publishes)):

| What | Where |
|---|---|
| the hub | `ghcr.io/minosfleet/minosd:vX.Y.Z` |
| the agent, observe mode | `ghcr.io/minosfleet/minosd-agent:vX.Y.Z` |
| the agent, manage mode | `ghcr.io/minosfleet/minosd-agent-manage:vX.Y.Z` |
| the chart | `oci://ghcr.io/minosfleet/charts/minosd`, version `X.Y.Z` |

Each image is for `linux/amd64` and `linux/arm64`. Use them by digest: the
chart of a release names the hub's image by digest, and the hub hands out
the agent images of its own release by digest once their signatures
verify.

The hub is one static binary (see [the hub](hub.md)). It runs as a process
on a machine, in a container, or in Kubernetes with the Helm chart in
[`deploy/helm/minosd`](../deploy/helm/minosd). The chart is the main way to
install it: every setting of the hub is a value of the chart, the store
included ([The Helm chart](#the-helm-chart)). The hub needs no Kubernetes
cluster of its own; the chart is only packaging of the same binary.

## What you need

- an OpenID Connect provider where you can register a client
  ([Set up sign-in](#set-up-sign-in)); the hub has no mode without
  sign-in;
- an https address for the hub: a proxy in front of it that ends TLS, or
  a certificate and key that the hub serves itself;
- a directory the hub can write, for its one SQLite file and for the two
  files of its link CA, `link-ca.crt` and `link-ca.key`
  ([The store and its backup](#the-store-and-its-backup)), or a PostgreSQL
  database of your own and that directory for the link CA alone
  ([PostgreSQL](#postgresql)). The file system must keep a file's owner
  and mode;
- an address agents can reach the hub's link at, on a port of its own
  (`link-public-address`), where no proxy ends TLS
  ([Where agents connect](#where-agents-connect)).

## Run the binary

Each release publishes the binary for `linux_amd64`, `linux_arm64` and
`darwin_arm64` as `minosd_<version>_<os>_<arch>.tar.gz`, with
`checksums.txt` and a signature over it
([One machine](#one-machine) downloads and verifies it;
[releases](release.md#what-a-release-holds)). The binary is static (no
cgo) and carries the web interface.

To build it from the tree instead, `make build` builds the interface first
with Node from `web/package-lock.json`:

```sh
make build                      # tmp/_store/minosd, with the interface
```

A plain `go build ./cmd/minosd` needs no Node and builds a hub without the
interface: its public listener then shows a page that says so, and its log
says so at start ([the hub](hub.md#the-web-interface)).

Give it its settings in a JSON file (every setting is also a flag and an
environment variable; [the hub](hub.md#settings) lists them all):

```json
{
  "public-url": "https://minosd.example.com",
  "oidc-issuer": "https://idp.example.com",
  "oidc-client-id": "minosd",
  "oidc-client-secret-file": "/etc/minosd/oidc-client-secret",
  "store-path": "/var/lib/minosd/minosd.db",
  "link-public-address": "minosd-link.example.com:8443",
  "link-ca-cert-file": "/var/lib/minosd/link-ca.crt",
  "link-ca-key-file": "/var/lib/minosd/link-ca.key",
  "bootstrap-admin-subject": "248289761001"
}
```

```sh
minosd --config /etc/minosd/minosd.json
```

- The directory of `store-path` must exist and be writable by the hub's
  user. The hub creates the database and its tables at the first start.
- The client secret is a file; keep it readable by the hub's user only.
  No setting takes a secret as a value.
- The directory of the two link CA files must exist and be writable by the
  hub's user too. The hub creates the CA at its first start, when neither
  file exists, and afterwards loads it or does not start
  ([the link CA](#the-link-ca)). `link-listen` is where the hub listens for
  agents (`:8443` by default). `link-public-address` is the host and port
  agents will reach the link at, and has no default: a DNS name, an IPv4
  address or an IPv6 address in brackets, then a colon and the port
  ([the accepted forms](hub.md#the-agent-link)).
- The public API, sign-in and the web interface listen on `:8080`,
  `/healthz`, `/readyz` and
  `/metrics` on `:9090`. The second one has no authentication: keep it off
  networks that are not yours (`--ops-listen 127.0.0.1:9090`).
- Without `tls-cert-file` and `tls-key-file` the hub serves plain HTTP and
  says so in its log; TLS must then end in a proxy in front of it.
- The hub does not contact the identity provider when it starts, only when
  someone signs in. It starts while the provider is down; a sign-in then
  fails with 503 and the reason is in the log.
- The log is JSON on standard output, one object per line.

## One machine

The hub on one Linux machine with systemd: the binary of a release, the
unit and the settings in [`deploy/systemd`](../deploy/systemd), SQLite in
the state directory, and a proxy in front of it that ends TLS. Ports 443
and 8443 face the network; 8080 and 9090 stay on the loopback address.

### Download and verify

The archive, `checksums.txt` and its signature come from the release; the
unit and the settings from the source tree at the same tag. With
[cosign](https://docs.sigstore.dev/) 3:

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

`cosign` says `Verified OK` and `sha256sum` says `OK` for the archive, or
the archive is not the release's. The signature covers the archives and
their SBOMs, not the two files of `deploy/systemd`, which come over https
from the tag; read them before you install them. `gh release download
vX.Y.Z -R minosfleet/minosd` fetches the same files of the release.

### Settings

Edit `minosd.json` before it is installed. It is the JSON file of
[the hub's settings](hub.md#settings):

```json
{
  "listen": "127.0.0.1:8080",
  "ops-listen": "127.0.0.1:9090",
  "public-url": "https://minosd.example.com",
  "public-tls-trusted": "true",
  "oidc-issuer": "https://idp.example.com",
  "oidc-client-id": "minosd",
  "oidc-client-secret-file": "/etc/minosd/oidc-client-secret",
  "store-path": "/var/lib/minosd/minosd.db",
  "link-listen": ":8443",
  "link-public-address": "minosd-link.example.com:8443",
  "link-ca-cert-file": "/var/lib/minosd/link-ca.crt",
  "link-ca-key-file": "/var/lib/minosd/link-ca.key",
  "bootstrap-admin-subject": "248289761001"
}
```

- `listen` and `ops-listen` are on the loopback address: the API reaches
  the network only through the proxy, and `/metrics` not at all.
- `link-listen` is on every address: agents dial it directly
  ([The agent link](#the-agent-link-not-behind-the-proxy)).
  `link-public-address` is the name and port they dial.
- `public-url` is the proxy's address. `public-tls-trusted` says that the
  proxy's certificate is publicly trusted, as one from an ACME authority
  is; with a certificate of your own authority, remove it and set
  `public-tls-pin` instead ([attach links](hub.md#attach-links)).
- `oidc-issuer` and `oidc-client-id` are your provider's
  ([Set up sign-in](#set-up-sign-in)). Put the client secret alone in a
  file named `oidc-client-secret` beside the others, for the installation
  below, and remove that copy afterwards.
- `bootstrap-admin-subject` is your subject at the provider, for
  [the first admin](#the-first-admin); it is removed once the role
  bindings are made.
- The hub hands out the agent's images of its own release, whose
  signatures it checks ([the hub](hub.md#the-agents-images)): it needs
  HTTPS to `ghcr.io`, or a mirror in `agent-registry`. Set `agent-image`
  and `agent-manage-image` only for images of your own.

### Install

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

At its first start the hub creates `/var/lib/minosd/minosd.db` and its
link CA beside it, and says so in a warning of its log, with the CA's
fingerprint: back the two files up ([Backup](#backup)).

### The unit

[`minosd.service`](../deploy/systemd/minosd.service) runs the hub as the
user `minosd`, with:

- `StateDirectory=minosd`: systemd creates `/var/lib/minosd`, mode 0700,
  owned by `minosd`, and it is the one place the hub can write
  (`ProtectSystem=strict`; the rest of the file system is read-only to it,
  homes are hidden, `/tmp` is its own);
- no capabilities and no way to gain any (`CapabilityBoundingSet=` empty,
  `NoNewPrivileges=yes`): the ports are above 1024;
- the kernel's tunables, modules, logs, clock and control groups out of
  reach, no devices, no new namespaces, no realtime scheduling, no
  memory that is writable and executable at once;
- sockets of IPv4, IPv6 and local only, and the system calls of an
  ordinary service (`@system-service`) without the privileged ones and
  without changing resource limits; a call outside that fails with EPERM;
- `Restart=on-failure`: a crash is restarted after 5 s, a stop is not;
  `TimeoutStopSec=60s` leaves room for the hub's own drain (5 s) and grace
  (20 s).

Settings that the unit does not set are the hub's defaults. A local
change goes into a drop-in (`systemctl edit minosd`), so that the file can
be replaced by a newer release's. `systemd-analyze security minosd`
scores the sandbox.

### TLS in front

Any reverse proxy that ends TLS and forwards to `127.0.0.1:8080` will do.
It must pass the event stream (`text/event-stream`) without buffering it.
With [Caddy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy),
which gets a certificate by ACME and flushes event streams at once:

```caddyfile
minosd.example.com {
	reverse_proxy 127.0.0.1:8080
}
```

The hub sets no `Strict-Transport-Security`; set it at the proxy if the
name is https only. The audit log names the proxy's address as the
client's ([the hub](hub.md#limits)).

### The agent link: not behind the proxy

Open port 8443 to the clusters' networks as it is. Agents trust only the
hub's own link CA and prove who they are with a client certificate that
the hub reads from the TLS connection itself
([Where agents connect](#where-agents-connect)): a proxy that ends TLS
there breaks both. A proxy or load balancer that passes TCP through
untouched may stand in front, with `link-public-address` naming the
address agents dial.

### Sign in first

Sign in at `https://minosd.example.com/auth/login` as the person of
`bootstrap-admin-subject` and make the role bindings, as
[The first admin](#the-first-admin) describes. Then remove the line from
`/etc/minosd/minosd.json` and `systemctl restart minosd`.

### Backup

What to keep is in [The store and its backup](#the-store-and-its-backup):
the database and the two files of the link CA, together. While the hub
runs, with SQLite's online backup as the hub's own user, into a directory
of yours:

```sh
sudo install -d -m 0700 -o minosd -g minosd /var/backups/minosd
sudo runuser -u minosd -- sqlite3 /var/lib/minosd/minosd.db \
  ".backup /var/backups/minosd/minosd.db"
sudo cp -p /var/lib/minosd/link-ca.crt /var/lib/minosd/link-ca.key /var/backups/minosd/
```

Then copy `/var/backups/minosd` off the machine; it holds the link CA's
key. With the hub stopped (`systemctl stop minosd`), copying
`/var/lib/minosd` as it is does the same. To restore: stop the hub, put
the database and both CA files back into `/var/lib/minosd`, owned by
`minosd`, without the `-wal` and `-shm` files of the database they
replace, and start it.

### Upgrade

Back up, download and verify the new release as above, replace
`/usr/local/bin/minosd` and `systemctl restart minosd`. Each release
upgrades the store in place from the previous one; its notes say what
else changes.

## Run in a container

The image (below) holds only the binary, runs as the user 65532 and has no
shell. Run it with a read-only root filesystem, a writable directory for
the store and the secret as a file:

```sh
mkdir -p /srv/minosd/data
sudo chown 65532:65532 /srv/minosd/data    # the hub's user must write here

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

The port is published on the loopback address for a proxy on the same
machine that ends TLS; the link's port is published as it is, because the
hub ends the TLS of agents itself. The store path and the two paths of the
link CA must be set: the defaults are in the working directory, on the
read-only root. The secret
file must be readable by the user 65532. This command is how the image is
meant to be run; the image is published with each release, and no check
runs this command. Take the digest from the release's chart
(`helm show values oci://ghcr.io/minosfleet/charts/minosd --version X.Y.Z`)
or verify it as [releases](release.md#verifying-a-release) shows.

## The image

`make image-build` builds the image of `cmd/minosd` with
[ko](https://ko.build) for `linux/amd64` and `linux/arm64` into
`tmp/_image/oci`, an OCI image layout, and prints its digest. Nothing is
pushed: the release builds the same image again and publishes it as
`ghcr.io/minosfleet/minosd` only when its digest is that of the build it
checked (see [releases](release.md)). What is in it:

- the binary, built without cgo (static), with `-trimpath`, stripped, at
  `/ko-app/minosd`, which is the entry point;
- the distroless "static" base (Debian 13) as the user `nonroot` (65532):
  CA certificates, time zone data and `/etc/passwd`. There is no shell and
  no package manager;
- labels: `org.opencontainers.image.source`, `.revision` (the commit),
  `.version`, `.title` and `.licenses`.

Everything in the image comes from the commit: the version the binary
reports is `git describe` of the commit, and the image's creation time is
the commit's time. `make image-reproducible` builds the image twice, the
second time with an empty Go build cache, and fails when the two digests
differ. A tree with uncommitted changes builds as `<version>-dirty`.

## The Helm chart

The chart runs one Deployment of the binary with `--role=all`, a Service for
the API (port 8080), one for the agent link (port 8443) and one for
`/healthz`, `/readyz` and `/metrics` (port 9090), a PersistentVolumeClaim for the SQLite file, a ServiceAccount without
a token, and a NetworkPolicy. It needs Kubernetes 1.34 or later. With your
own PostgreSQL ([below](#postgresql)) it can run the roles as separate
Deployments, with more replicas of the API and the jobs.

The chart of a release names the hub's image of that release by digest
(`image.digest`); the hub hands out the agent images of its own release,
whose signatures it checks itself ([the hub](hub.md#the-agents-images)).
The chart in the tree names no image, and is for building your own. The least an install of a release needs:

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
```

```sh
kubectl create namespace minosd
kubectl -n minosd create secret generic minosd-oidc --from-file=client-secret=./client-secret
pulled=$(helm pull oci://ghcr.io/minosfleet/charts/minosd --version X.Y.Z 2>&1)
grep -qx 'Digest: sha256:<the chart digest in the release notes>' <<<"$pulled" || exit 1
# verify that digest and the hub's image the chart names: docs/release.md, "Verifying a release"
helm install minosd ./minosd-X.Y.Z.tgz -n minosd -f values.yaml
```

The chart is read from the registry once, by `helm pull`, and the file
that was verified is the one installed: installing from the tag again
could install another chart than the one verified. The signed chart is
what binds the hub's image name to its digest
([releases](release.md#verifying-a-release)); the hub binds the agent
images to digests by their signatures.

The images must be pullable without a credential: a cluster that cannot
pull them shows `ImagePullBackOff`, for the hub and for the agent alike,
and attach gives the agent no `imagePullSecrets`. If a package of a
release is not public, mirror the images into a registry your clusters
can read, with their tags and signatures, set `image.repository` to the
hub's mirror and `hub.agentRegistry` to the agents' (registry and path). To install the chart of
the tree instead (`helm install minosd deploy/helm/minosd ...`), set
`image.digest` to the digest of an image you built or verified, and the two
agent images below yourself (a hub built from the tree has none of its
own): the chart refuses to render without
`image.digest`, and refuses an agent image without `@sha256:`.
`image.allowTagOnly: true` runs `image.repository:image.tag` without a
digest, for local development only, and only in the chart of the source
tree (the chart of a release refuses it): a tag can be moved to another
image, and the notes of such an install say so.

After an install or an upgrade, Helm prints the chart's notes: the image
that runs, by digest, the commands that show the hub is ready, how to
reach it, the state of sign-in, the agent images it hands to clusters,
and a warning for each setting that real use still needs. Upgrade with
`--reset-then-reuse-values`, not `--reuse-values`: the latter keeps the
old chart's defaults, its image digests included, so the new chart would
run the old images ([the chart's README](../deploy/helm/minosd/README.md)).

Give the hub a namespace of its own, as above. Do not install it into
`minosd-system`: that is the namespace `minosctl attach` creates for the
agent, on the hub's own cluster as on any other. The chart labels its
objects `app.kubernetes.io/part-of=minosd`, as attach labels the agent's.
`minosctl detach` deletes only what the attach inventory names and what
carries attach's own mark (`app.kubernetes.io/managed-by=minosctl`; the
chart writes `Helm` there), so it leaves a hub in that namespace
untouched, whatever its release is called, also `minosd-agent` or
`minosd-agent-…`. But it then also leaves the namespace, with attach's
labels on it, and exits with 1 until the hub is moved or the labels are
taken off by hand ([attach.md](attach.md), "Limits"). A `minosctl` older
than these rules deleted the hub's Deployment, NetworkPolicy and
ServiceAccount there, and the ReplicaSets and pods of a release whose name
began with `minosd-agent-`.

`values.yaml` of the chart lists every value with a comment, and
`values.schema.json` refuses a key that is not listed there, at any level, so
a typing mistake fails the install instead of being ignored.

### Secrets

The chart takes no secret as a value and renders no Secret. The OIDC client
secret, the database password with PostgreSQL and, when the hub terminates
TLS itself, its certificate and key come from Secrets you create in the
release namespace (or an operator creates); the pod mounts only the keys it
names, as files (mode 0440, readable by the hub's group), and the hub reads
the files.
A value of a secret therefore never appears in the Helm release, in the pod
spec or in `kubectl describe`.

The link CA is the one secret that is not a Secret: the hub makes it itself
on its data volume ([the link CA](#the-link-ca)).

### What the pod is allowed

The pod meets the Pod Security Standard "restricted", and no value of the
chart loosens it:

- it runs as 65532:65532, never as root;
- all capabilities are dropped, privilege escalation is off, and the seccomp
  profile is `RuntimeDefault`;
- the root filesystem is read-only: the hub writes only to its data volume
  (`/var/lib/minosd`) and to a small `emptyDir` at `/tmp`;
- no service account token is mounted: the hub does not call the Kubernetes
  API.

The namespace can therefore enforce "restricted":

```sh
kubectl label namespace minosd pod-security.kubernetes.io/enforce=restricted
```

### Probes and shutdown

The probes call the ops listener: a startup probe and a liveness probe on
`/healthz`, a readiness probe on `/readyz`, which fails until the hub serves
its API and agent link, while the store does not answer, and from the moment
the hub starts to shut down.

When the pod is stopped, the kubelet first sleeps `preStopSleepSeconds` (5)
so that endpoints and proxies stop sending new requests, then sends
SIGTERM. The hub reports "not ready" for `hub.drainDelaySeconds` (5), then
gives requests in flight `hub.shutdownGraceSeconds` (20). The grace period,
`terminationGracePeriodSeconds` (40), must be at least the sum of the three;
the chart refuses less.

### Storage

The SQLite file lives on a PersistentVolumeClaim of 1Gi (`persistence`). It
holds what belongs to the hub itself: users, role bindings, tokens, the
audit log, attachment records. What the hub observed of the clusters is a
cache, read again from them (see [the hub](hub.md), "What is in the store").

- The claim is kept when the release is uninstalled
  (`persistence.keepOnUninstall`, on by default); delete it by hand to drop
  the hub's data.
- `persistence.existingClaim` uses a claim you made, for example one
  restored from a backup.
- `persistence.enabled: false` uses an `emptyDir`: everything is lost with
  the pod. This is for tests only.
- The Deployment uses the `Recreate` strategy: the old pod stops before the
  new one starts, because one process writes the file.
- Give it a block volume (a cloud disk, a local volume). Not NFS or another
  shared filesystem: SQLite's write-ahead log, which the hub uses, does not
  work over a network filesystem. Leave `storageClassName` empty only if the
  cluster's default class is such a volume.
- Every commit is synced to the volume before the hub answers, so the hub
  takes about one commit per sync of the volume: a request that changes
  something costs two (the change and its audit entry). A slow volume shows
  as slow changes first, then as `/readyz` failing while writes queue, and
  the pod leaves its Service until they drain.

### PostgreSQL

`store.type: postgres` runs the hub on a PostgreSQL database of yours
([the hub](hub.md#postgresql)). The chart creates no database and no
Secret: give the hub a database and a user of its own that is not a
superuser, and a Secret with the password. The connection takes the host,
port, database and user from values and the password from the Secret, as
other charts do:

```yaml
store:
  type: postgres
  postgres:
    host: db.example.com        # required
    port: 5432
    database: minosd
    user: minosd
    existingSecret:
      name: minosd-db           # required: a Secret in the release namespace
      passwordKey: password
    sslMode: verify-full        # the default
    ca:
      configMap:
        name: db-ca             # the server's CA, if the image's authorities do not trust it
        key: ca.crt
```

```sh
kubectl -n minosd create secret generic minosd-db --from-file=password=./db-password
```

With [CloudNativePG](https://cloudnative-pg.io/), its `<cluster>-app` Secret
holds the user and the password, and its `<cluster>-ca` Secret the server's
CA. A cluster `minosd-db` in the namespace `databases`, bootstrapped with
the database `minosd` and owner `minosd`:

```yaml
store:
  type: postgres
  postgres:
    host: minosd-db-rw.databases.svc   # the Secret's host key is the bare Service name
    database: minosd
    existingSecret:
      name: minosd-db-app              # copied into the hub's namespace
      userKey: username                # the user comes from the Secret
    ca:
      secret:
        name: minosd-db-ca             # only its ca.crt is mounted, never ca.key
```

A Secret must be in the release namespace: an operator's Secret in another
namespace is copied there, by hand or by a tool you trust. The Zalando
operator's Secret holds `username` and `password` too; Crunchy PGO's holds
`user` and `password` (`userKey: user`).

- **The password is a file.** The chart renders a connection string
  without the password into the ConfigMap `<name>-store`, every value
  quoted as libpq reads it, and mounts the password (and with `userKey` the
  user) from the Secret as files of their own: the hub reads them with
  `--store-password-file` and `--store-user-file`. No password is ever a
  value, and the chart refuses one (`store.postgres.password`, or
  `password`, `passfile` and the like under `store.postgres.params`).
- **A new password takes a restart.** The hub reads the files once, at its
  start, and the chart does not follow a Secret it did not render. After
  changing it, `kubectl -n minosd rollout restart deployment/<name>` for
  each Deployment (the notes list them). A change of the values that make
  the connection string restarts the pods by itself.
- **`sslMode`** is `verify-full` by default: the server's certificate is
  checked against `ca` (one key of a Secret or of a ConfigMap, not both) or
  the image's authorities, and its name against `host`. A weaker mode is
  warned about in the notes. `params` takes other libpq parameters, such as
  `connect_timeout` or `target_session_attrs`, and refuses those the chart
  sets from `store.postgres` itself (`host`, `hostaddr`, `port`, `dbname`
  and its alias `database`, `user`, `sslmode`, `sslrootcert`): a later key
  of the string would win over the value.
- **`host`** is one host name or IP address: the chart refuses a list of
  hosts and a socket directory.
- **The network policy** lets the hub out to `store.postgres.port` on any
  address, besides `networkPolicy.egress`.
- **A password, not a client certificate.** The chart signs the hub in
  with the user's password; `sslcert`, `sslkey` and a password-less sign-in
  by certificate are not offered through it (the hub's own
  `--store-dsn-file` takes them).
- **Moving a SQLite store into PostgreSQL is not offered.** A hub moved to
  PostgreSQL starts with an empty store: its users, role bindings, tokens,
  audit log and attachment records stay in the SQLite file, and the
  clusters are attached again. The link CA stays on the data volume.
- **Backups of the database are yours**, like the database itself.

### The link CA

The hub's link CA ([the hub](hub.md#the-agent-link)) is two files on the
same volume, `/var/lib/minosd/link-ca.crt` and `link-ca.key`. The hub
creates them at its first start, as its own user and with mode 0600 for
the key, and loads them at every start after that. The chart has no value
for them ([ADR-0037](adr/0037-link-ca-on-the-data-volume.md)).

- **Why not a Secret.** The hub refuses a CA key that is a symbolic link,
  that another user owns, or that the group can read. A file of a mounted
  Secret is all three.
- **The certificate comes from the API.** `minosctl link-ca --out ca.pem`
  saves it (`GET /api/v1alpha1/link-ca`, for anyone with a grant) and
  prints its fingerprint, to compare with the hub's log line "the link CA
  was loaded": that file is what `minosctl attach --apply` takes as
  `--hub-ca-file` ([attach](attach.md#minosctl-attach)). The hub never
  serves the key.
- **The volume holds the fleet's key.** Treat a snapshot or a copy of it
  as you treat the key. A backup of the database file alone holds nothing
  of the CA; back the two files up beside it.
- **The volume must keep a file's owner and mode.** On a volume that shows
  every file with one fixed mode (some network file systems do), the hub
  does not start, and says why.
- **After a restore, check the key's mode.** The pod has an `fsGroup`, and
  the kubelet gives every file of a volume the group's read and write bits
  when the volume's root directory is not as it expects, which a restored
  volume's may not be. The chart sets `fsGroupChangePolicy:
  OnRootMismatch` so that this does not happen at an ordinary start. If
  the hub then refuses the key ("mode 0600 or stricter"), set the mode
  back from a pod that mounts the claim as user 65532 without an
  `fsGroup`: `chmod 600 link-ca.key`. The image has no shell to do it in.
- **With `persistence.enabled: false`** every pod makes a new CA.
- **A restored store without the two files does not start.** The store
  records which CA it was started with, and the hub refuses any other and
  none ([The store and its backup](#the-store-and-its-backup)).
- **A first start that was killed while it wrote the CA** leaves one of
  two things, and the hub refuses to start on either:
  - the key without its certificate ("a CA is created only when both are
    absent"): remove `link-ca.key`;
  - both files, the certificate cut short ("must hold exactly one
    certificate in PEM", or "is not a certificate"): remove both.

  No certificate of that key ever left the hub, so nothing trusts it;
  start again and the hub makes a new CA. This holds only while the hub
  has never started completely. A store that records a CA says so in the
  refusal ("this store was started with the link CA …"), and then the
  files are restored, not removed.
- **A pod for these repairs.** The image has no shell. Stop the hub
  (`kubectl scale deployment <name> --replicas=0`, where `<name>` is the
  release name, with `-minosd` added unless it already contains `minosd`), then run a pod of
  your own with any image that has a shell, as the hub's user and without
  an `fsGroup`, so that the kubelet changes nothing on the volume:

  ```yaml
  apiVersion: v1
  kind: Pod
  metadata:
    name: minosd-repair
  spec:
    securityContext: { runAsUser: 65532, runAsGroup: 65532, runAsNonRoot: true }
    containers:
      - name: shell
        image: <an image with a shell>
        command: ["sleep", "3600"]
        volumeMounts: [{ name: data, mountPath: /data }]
    volumes:
      - name: data
        persistentVolumeClaim: { claimName: <name>-data }
  ```

  `kubectl exec minosd-repair -- chmod 600 /data/link-ca.key`, or
  `rm /data/link-ca.key` (and `/data/link-ca.crt`) for the killed first
  start; delete the pod and scale the hub back to 1. To remove the store's
  record of its CA ([below](#the-store-and-its-backup)) the pod's image
  must also have `sqlite3`, and the database is at `/data/minosd.db`
  there: `kubectl exec minosd-repair -- sqlite3 /data/minosd.db "DELETE
  FROM link_ca"`. The hub has no command for it. The project has not run this recipe on a stand.
- **Not run on a stand: a pod restart on a real PersistentVolumeClaim.**
  That the kubelet leaves a 0600 key alone at a later mount under
  `OnRootMismatch` was read from the kubelet's source (Kubernetes 1.34),
  not seen. What ran on a stand is the first start on an `emptyDir`: the
  hub creates the CA and loads it back as user 65532 in a "restricted"
  namespace. If your volume behaves otherwise the hub refuses the key and
  says so; it does not make another.

### Network policy

The NetworkPolicy (`networkPolicy`) allows:

- into the API port: every source, or only the peers in
  `networkPolicy.ingress.api`;
- into the port of the agent link: every source, or only the peers in
  `networkPolicy.ingress.link`. Agents come from other clusters, and each
  must show a certificate of the hub's CA before it is answered;
- into the ops port: only the peers in `networkPolicy.ingress.ops`, none by
  default. Whether the kubelet's probes reach the pod without a rule
  depends on the network plugin; if yours does not let the node's own
  traffic through, add the nodes' addresses here;
- out: DNS (port 53) and HTTPS on TCP port 443 (the identity provider)
  to any address, or the rules in `networkPolicy.egress`. An issuer on
  another port, such as Keycloak's 8443, is refused until you set
  `networkPolicy.egress` with a rule for that port; the value replaces the
  default list, so keep the DNS rule in it. Add a rule for a trace
  collector (`hub.otlpEndpoint`).

A network plugin that does not enforce NetworkPolicy, such as Flannel, the
default of Talos, ignores it.

### Roles and replicas

`roles` has an entry for each role of the binary (`all`, `api`, `worker`,
`gateway`). Each enabled entry becomes a Deployment running
`--role=<name>`, with a PodDisruptionBudget when it has more than one
replica. With SQLite the chart refuses more than one pod in all: one
process writes the file. With PostgreSQL the roles can run apart, and
`api` and `worker` with more replicas; `all` and `gateway` run one replica
in any case, because the agent link is served by one process
([the hub](hub.md#several-replicas)).

- Only a pod that serves the link (`all` or `gateway`) gets the data
  volume, for the link CA's two files. The others read the link CA's
  certificate from the store, where the gateway records it, and need no
  volume; until the gateway has started once they refuse attach links.
- Every pod that serves the API (`all` or `api`) gets
  `hub.link.publicAddress` too, as the gateway does: the API names that
  address in each attach link it makes.
- Every Deployment keeps the `Recreate` strategy: a new version migrates
  the schema at its start, and there is no rolling upgrade across a change
  of the schema. An upgrade stops the hub until the new pods are ready.
- The event stream is served per process: with the roles apart, or several
  API replicas, the console's live updates do not carry what another
  process made (a report that reached the gateway, a job's end, a change
  through another API pod) until the page reads again
  ([the hub](hub.md#limits)). `roles.all` on PostgreSQL keeps one process
  with a shared store; split the roles when the load asks for it.

### Exposing the hub

The chart makes no Ingress or Gateway route: put the one your cluster uses
in front of the Service on port 8080, terminating TLS, and set
`hub.publicURL` to its address. Without `hub.tls.existingSecret` the hub
speaks plain HTTP behind that proxy.

The agent link is the other way round: the hub ends its TLS itself, with a
certificate of its own CA, and reads the agent's certificate from the
connection. Publish the Service `<release>-link` (`service.link`: a load
balancer, a node port) or put a proxy in front that passes TLS through
untouched; a proxy that ends TLS cannot stand there. Set
`hub.link.publicAddress` to the host and port agents will dial.

For attach links ([the hub](hub.md#attach-links)), set either
`hub.publicTLSPin` to the pin of the certificate your proxy shows at
`hub.publicURL`, or `hub.publicTLSTrusted: true` when that certificate is
publicly trusted. The agent's images are the hub's own release's
([the hub](hub.md#the-agents-images)); `hub.agentImage` and
`hub.agentManageImage` override them, each pinned by digest, and
`hub.agentRegistry` names a mirror of the release's registry. Until the
hub has read and checked its images it makes no attach link, and the
console offers `minosctl attach` only.

## Set up sign-in

Register the hub at your identity provider as an OpenID Connect client:

- **Flow:** authorization code. The hub always uses PKCE.
- **Redirect address:** `<public-url>/auth/callback`, for example
  `https://minosd.example.com/auth/callback`.
- **Post-logout redirect address:** `<public-url>/`, for example
  `https://minosd.example.com/`, when the provider supports RP-initiated
  logout (it advertises an `end_session_endpoint`): sign-out sends the
  browser to the provider, which sends it back there
  ([the hub, sign-out](hub.md#sign-out)).
- **Client type:** confidential, with a client secret that the hub reads
  from a file at each sign-in, or public, without a secret (leave
  `oidc-client-secret-file` out, or `hub.oidc.clientSecret.existingSecret`
  empty in the chart).
- **Groups:** the hub reads a person's groups from one claim of the ID
  token, `groups` unless `oidc-groups-claim` names another. Make the
  provider put the groups into the ID token, and add the scope it needs for
  that to `oidc-scopes` (often `groups`; the default scopes are `profile`
  and `email`, besides `openid`).
- **Why someone has no groups:** `GET /api/v1alpha1/me` gives the state
  of the groups claim at the person's last sign-in in
  `person.groupsClaim`, and the hub logs it at info for every sign-in
  where it was not plainly present (the claim's name, the state and
  counts; never a group's name):
  - `present`: the claim was a list or one string. `groupsLeftOut` counts
    the values the hub did not take: not text, empty, longer than 255
    bytes, or past the first 200.
  - `absent`: the ID token had no such claim. Check `oidc-groups-claim`,
    the scope in `oidc-scopes`, and that the provider puts groups into the
    ID token, not only into the access token or the userinfo answer.
  - `distributed`: the provider named the claim in `_claim_names`, to be
    fetched elsewhere (OpenID Connect Core 5.6.2). Microsoft Entra ID does
    this when a person is in more groups than fit in a token. The hub
    never fetches it and takes no groups: have the provider send fewer
    groups (for example only those assigned to the application).
  - `malformed`: the claim was neither a string nor a list; the provider
    puts something else under that name.

Then:

- The issuer and the public URL must be https, without credentials, query
  or fragment; the public URL has no path, because the session cookie is
  for the whole host. The hub refuses to start otherwise.
- The hub finds the provider at `<issuer>/.well-known/openid-configuration`.
  If the provider's certificate is from a private authority, give that
  authority in `oidc-ca-file` (in the chart, `hub.oidc.caConfigMap`); when
  it is set, the system's authorities are not used for the provider.
- The hub keeps no access token of the provider. It reads the subject,
  the e-mail address, the name and the groups from the ID token, and keeps
  the ID token itself in memory only, for sign-out at the provider
  ([the hub, sign-out](hub.md#sign-out)). It asks for `offline_access`
  when the provider lists it, and keeps each person's refresh token in
  memory only, to read their groups again after `--groups-refresh`
  (1 hour by default; it must be below `--groups-max-age`)
  ([the hub, groups read again](hub.md#groups-read-again)). Allow the
  client refresh tokens at the provider if it asks you to. What a session is and how long it lasts is in
  [the hub](hub.md#sign-in).

### With Dex

The hub's tests sign in at Dex v2.46.1. What is easy to miss there:

- **The subject is not the user's name or id.** Dex's `sub` encodes the
  user id together with the connector, for example
  `CiQwOGE4Njg0Yi1kYjg4LTRiNzMtOTBhOS0zY2QxNjYxZjU0NjYSBWxvY2Fs`. To
  set `bootstrap-admin-subject`, sign in once and read the subject from
  `GET /api/v1alpha1/me`, which answers also a person with no role.
- **Groups** reach the ID token only with the scope `groups`
  (`oidc-scopes: profile,email,groups`). Without it Dex sends no groups,
  and a role binding to a group grants nothing; `GET /api/v1alpha1/me`
  then says `groupsClaim: absent`. Dex's own password database takes a `groups` list per user since
  v2.45.0; other connectors pass on the groups of the upstream provider.
- **Refresh tokens:** Dex lists `offline_access`, so the hub asks for it
  and gets a refresh token; Dex reads the person from its connector again
  at each refresh. Dex's `expiry.refreshTokens` must let a token live
  past `--groups-refresh`: an expired one ends the person's sessions at
  their next request.
- **Sign-out at Dex** needs `DEX_SESSIONS_ENABLED=true` in Dex's
  environment, an experimental switch in v2.46: without it Dex
  advertises no `end_session_endpoint`, and the hub's sign-out ends only
  the hub's session. With it, register `<public-url>/` under the client's
  `postLogoutRedirectURIs`. A hub that restarted since the person signed
  in no longer holds their ID token: Dex then asks the person to confirm,
  ends its session, and does not send the browser back to the hub.

### With Keycloak

The hub's sign-in has been tried at Keycloak 26.8.2 (`make
auth-keycloak-test`). The issuer is `https://<keycloak>/realms/<realm>`.
Register a confidential OpenID Connect client with the standard flow,
and:

- **The subject** is the Keycloak user's id (a UUID), shown on the user's
  page in the admin console: that is what `bootstrap-admin-subject` takes.
- **Groups** come from a mapper of the type "Group Membership" on the
  client's dedicated scope (Clients, the client, Client scopes, the scope
  named after the client, Add mapper), with the token claim name `groups`
  and "Add to ID token" on. It needs no scope of its own: keep
  `oidc-scopes` at `profile,email`. Keycloak refuses a scope it does not
  know, so `profile,email,groups` fails every sign-in with
  `invalid_scope`, unless you have made a client scope called `groups`.
- **"Full group path"** is on by default and sends the path:
  `/ops`, or `/eng/dev` for the group `dev` inside `eng`. The hub
  compares groups exactly and never rewrites them, so a role binding must
  name `/ops`; one to `ops` grants nothing. With the switch off the
  mapper sends the group's own name, `ops` and `dev`, and two groups of
  the same name under different parents can no longer be told apart.
- **A person in no group** gets no `groups` claim at all, and
  `GET /api/v1alpha1/me` says `groupsClaim: absent` for them, as it
  does when the mapper is missing.
- **Sign-out:** put `<public-url>/` in "Valid post logout redirect URIs".
  With the ID token as the hint Keycloak ends its session without asking
  and sends the browser back to the hub. A hub that restarted since the
  person signed in sends no hint: Keycloak then shows a page asking the
  person to confirm, and after that ends its session and sends the
  browser back.
- **Refresh tokens:** Keycloak issues one with the code (a `Refresh`
  token, 30 minutes by default) and an offline token when the scope
  `offline_access` is asked for and the person has the role
  `offline_access`, which the realm's default roles include. With
  `oidc-offline-access` true (the default) the hub asks for it, and
  Keycloak (since 26.1) then ends the SSO session the sign-in made: the
  person types their password at the next sign-in, here and in other
  applications of the realm. Keep the role in the realm's default roles: a
  person without it gets an ordinary refresh token, and its refusal after
  the SSO session ended ends their sessions in the hub. With
  `oidc-offline-access: false` (`hub.oidc.offlineAccess` in the chart) the
  SSO session stays, the ordinary refresh token mostly ends before the
  hub uses it, and groups age out by `groups-max-age`
  ([the hub, groups read again](hub.md#groups-read-again)).

## The first admin

A person who signs in for the first time can do nothing until a role
binding names them or one of their groups. To make the first binding:

1. **Find your subject at the provider**: the `sub` claim of your ID token.
   Many providers show it as the user's id.
2. **Set it as the bootstrap admin**: `bootstrap-admin-subject` (in the
   chart, `hub.bootstrapAdminSubject`), and start the hub. That one person
   is an admin of the whole fleet without a role binding, for as long as
   the setting is there. The grant is in no table.
3. **Sign in** at `<public-url>/auth/login`. A successful sign-in ends on
   the fleet overview of the web interface, which is empty until a cluster
   is attached. Opening the interface without a session shows a sign-in
   card with "Continue to sign-in", which goes to the provider
   ([ADR-0046](adr/0046-console-sign-in.md)); a person signed in without a
   role binding is told to ask an admin for one. A sign-in that failed says
   "sign-in failed; start again".
4. **Make the role bindings** you need, on the interface's Access screen
   (`<public-url>/access/bindings`, the tab "Access", then "Add access",
   key `N`): a role, all
   clusters or some, for a group (as the provider names it in the groups
   claim; the form suggests the groups the hub has seen at sign-ins) or for
   a person who has signed in once. The same is the API's
   `POST /api/v1alpha1/role-bindings`, for automation.
5. **Check, then remove the setting** and restart the hub. If the binding
   names a group, sign in again first and see that the status line still
   names your role: a provider that does not list your groups would leave
   nobody with access. Setting the bootstrap admin again is the way back
   (below).

A binding that names a person takes their id at the hub, which exists
once they have signed in (the Access screen lists them). Bind the admin
role to a person directly, not only through a group, if automation will
use their tokens: a group counts only for `groups-max-age` after its
member's last sign-in ([the hub](hub.md#roles-and-tokens)).

### The way back

When nobody can manage access any more (the last fleet admin's role
binding was removed or demoted, which the hub allows, or the provider no
longer sends the group that held it):

1. Set `bootstrap-admin-subject` to the subject of a person who can sign
   in, and restart the hub.
2. If that person's user is disabled in the hub, the hub enables it at
   start, writes an audit entry (`enableBootstrapAdmin`) and says so in its
   log at warning. Its unexpired tokens work again: revoke them in step 3
   if it was disabled because a token leaked. A deleted user needs
   nothing: it is created again at sign-in.
3. Sign in as that person, make the role bindings, then remove the setting
   and restart.

The hub refuses a person disabling or deleting their own user, and anyone
disabling the bootstrap admin's user or creating it disabled (409): to end
the bootstrap admin's access, remove the setting from the hub's
configuration.

## The store and its backup

As the chart runs it by default, the hub keeps everything of its own in one
SQLite file, `store-path` (`/var/lib/minosd/minosd.db` in the chart); a hub
on PostgreSQL keeps it in its database ([the hub](hub.md#postgresql),
[the chart](#postgresql)), whose backups are yours to make. Beside the file, SQLite keeps
`minosd.db-wal` and `minosd.db-shm` while the hub runs. The hub creates
the file and its tables at its first start and upgrades the tables when a
newer hub starts on it.

What is in it, and what can be read again from the clusters, is in
[the hub](hub.md#what-is-in-the-store). In short: the users, role
bindings, tokens, attachment records, the audit log and the history of
changes are only there. Losing the file loses them; the clusters lose
nothing (see [the FAQ](faq.md#the-hub-lost-its-state-what-now)).

The hub has no backup command yet. SQLite's own ways work on the file:

- with the hub stopped, copy the directory: the database and, if they are
  there, its `-wal` and `-shm` files;
- while the hub runs, use SQLite's online backup, for example
  `sqlite3 /var/lib/minosd/minosd.db ".backup /backup/minosd.db"`. Copying
  only the main file of a running hub can miss what is still in its `-wal`
  file.

**Back up the two files of the link CA with it**, `link-ca.crt` and
`link-ca.key` (beside the database in the chart; where
`link-ca-cert-file` and `link-ca-key-file` say otherwise). The database
does not hold them, on purpose: the key is the trust root of every agent
and is kept as a key is kept. But the store records the fingerprint of the
CA it was started with, and the hub does not start without that CA:

- **Store and CA files restored together**: the hub starts as it was.
- **Store restored, CA files lost**: the hub refuses to start, names the
  fingerprint it expects and creates nothing. With no backup of the two
  files the only way on is to start over on purpose: stop the hub, remove
  what is left of the two files, remove the store's record
  (`sqlite3 <store-path> "DELETE FROM link_ca"`, on the machine or in a
  pod that has the store's volume and `sqlite3`; with the chart, the
  [repair pod](#the-link-ca), where the path is `/data/minosd.db`), start
  the hub. It makes a new CA, and **every cluster must be attached again**:
  their agents trust the old CA only. The clusters lose nothing.
- **CA files kept, store lost**: the hub starts with an empty store on the
  old CA and records it. The clusters are attached again anyway, because
  the record of their attachments was in the store.
- **CA files of another hub** beside this store: refused the same way.

A restored file is as old as the backup: anything made after it is gone.
The project has not tested a restore. In Kubernetes, the chart keeps the
claim when the release is uninstalled, and `persistence.existingClaim`
starts the hub on a claim you restored ([Storage](#storage)).

## Where agents connect

Agents dial out to the hub over HTTPS; the hub never dials a cluster. They
connect to the agent link, a listener of its own on port 8443
([the hub](hub.md#the-agent-link)): the agent trusts only the hub's own
certificate authority and proves who it is with a client certificate
([ADR-0017](adr/0017-agent-link.md)), so its TLS connection must end at
the hub itself ([Exposing the hub](#exposing-the-hub)).

An agent's first contact, with its join token and no certificate yet, is
on the same port: one address and one port is all an agent needs to reach.
The hub enrols the agent there, and the agent reports over that link from
then on ([the agent](agent.md)).

## Upgrading from v0.1.0: admin only on the whole fleet

A role binding now grants `admin` only with the scope `fleet`
([ADR-0073](adr/0073-a-users-access-and-where-it-comes-from.md)). A
binding of `admin` on chosen clusters, which v0.1.0 accepted, gave only
what `operator` gives there; after the upgrade it grants nothing. The hub
keeps it, says at its start in one warning line per such binding which
subject and clusters it names, and the Access screen marks it "not in
effect". Before or after upgrading, replace each one with `operator` on the
same clusters (`PUT /api/v1alpha1/role-bindings/{id}`, or a new binding and
the old one removed), so that its holders keep what it gave.

## Upgrading from v0.1.0: labels need admin on the fleet

A cluster's labels now decide which clusters a role binding of the scope
`labels` covers ([ADR-0083](adr/0083-bindings-by-labels.md)), so changing
them is managing access. A replace of a cluster that changes its labels,
and a create of a cluster with labels, now need `admin` on the whole fleet
and are refused (403) for an `operator`, who could rename and label a
cluster in v0.1.0. A replace that sends the labels the cluster has still
needs only `operator`. Scripts that label clusters with an operator's
token need an admin's, or the labels set by an admin.

## Upgrading from a build before the agent link

This concerns trees built from `main` before v0.1.0. A hub
that runs the `gateway` role (the default `all` does) now needs one more
setting and does not start without it:

- the binary: `--link-public-address` (`MINOSD_LINK_PUBLIC_ADDRESS`), and
  a writable directory for `--link-ca-cert-file` and `--link-ca-key-file`
  (by default the working directory). A value that started an earlier
  build may now be refused, with the reason in the log: brackets around
  an IPv4 address, an IPv4 address in IPv6 form, a name whose last label
  is a number, an unspecified address, a port with a sign or a leading
  zero. Processes of the roles `api` and `worker` are held to the same
  forms when the setting is given to them;
- the chart: `hub.link.publicAddress`. The schema refuses the usual
  mistakes in it (no port, a port outside 1 to 65535, an empty label, a
  wildcard) and is looser than the hub, which decides at its start: a name
  longer than 253 characters, a name whose last label is a number (such
  as `1.2.3` or `0x7f.0x1`), a malformed IPv6 literal, brackets around
  something that is not an IPv6 address, or an unspecified address
  (`0.0.0.0`, `[::]`) pass `helm install` and stop the hub with a reason
  in its log. `helm upgrade` with the values of
  an older install is refused by the schema until it is set. The upgrade
  adds the Service `<release>-link` and a rule in the NetworkPolicy, and
  the hub creates its link CA on the existing data volume at its first
  start.

## Checks

| Target | What it proves |
|---|---|
| `make chart-check` (part of `make check`) | `helm lint --strict` with each values file in the chart's `ci/` directory; every rendered manifest valid for Kubernetes 1.34.0 and 1.37.1 (kubeconform, strict); every Deployment "restricted", without a host namespace or an added capability; no Secret and no disruption budget for one pod; the link CA's two paths on the data volume, nothing else mounted at or below its directory, the volume a claim or an `emptyDir`, `fsGroupChangePolicy: OnRootMismatch`, a Service for the link; the NetworkPolicy of each values file in `ci/`, read as YAML (`build/chart/netpol`): every ingress rule names exactly one port, there is one rule for the API port and one for the link port, and the ops port is open only to peers given as pod or namespace selectors (your own values may still name address blocks there; the check is about what the chart's templates write); each file in `build/chart/refused/` refused with its own message; what given values render, the notes included (`build/chart/render-test.sh`): the hub's image only by digest, the escape `image.allowTagOnly` only in the chart of the source tree, the pod's user, revisions and probe timeouts, and the notes of each setting |
| `make image-build` | the image builds for both platforms, and the binary of each carries the web interface just built |
| `make image-reproducible` | two builds of one commit have one digest |
| `make vm-test` | [One machine](#one-machine) under systemd, in a container that runs systemd as its first process (`build/vm/unit-test.sh`): the installation block of this page runs as it is written, with the two files of `deploy/systemd`; the hub answers `/readyz`; the store and both link CA files are the user `minosd`'s, the key 0600; the process has no capability, no new privileges and a system call filter; `systemd-analyze security` scores the unit at most 1.2; the online backup of [Backup](#backup) passes SQLite's integrity check; a restart loads the same link CA; a stop is clean and the log has no error. `VM_BINARY=<file>` tests a given binary, such as a release's, instead of one built from the tree |
| `make chart-test-stand STAND_DIR=... TALOSCTL=...` | on a Talos stand in Docker: the chart installs in a namespace that enforces "restricted", the pod runs the image just built, creates its link CA on the volume as the user it runs as and answers `/healthz` and `/readyz`, uninstall removes everything, the pod ends within its grace period, and the stand holds afterwards exactly what it held before |

`make vm-test` and `make chart-test-stand` are not part of `make check`
and do not run in CI. `make vm-test` needs Docker that may run a
privileged container, and the network for Debian's packages.
`make chart-test-stand`
it needs Docker and a stand whose name starts with `minosd-`. The image
reaches the stand's nodes without a remote registry: a registry container
that lives for the test takes it on `127.0.0.1`, and a second one, reading
the same storage, answers on the loopback of each node's network
namespace, where the node's container runtime pulls from it. Both are
removed afterwards, with the image the nodes pulled.

## Limits

- **Unsigned while private.** The images and the chart of a release are
  signed, and the images carry their SBOMs, only once the repository is
  public ([releases](release.md#limits)).
- **The images carry no licence files** of the modules linked into the
  binaries; the modules' licences are in
  [the dependency record](dependencies.md). This is a standing limit.
- **One pod with SQLite, one link with PostgreSQL.** On SQLite the chart
  runs the hub as one pod; on PostgreSQL the API and the jobs can have
  several, the agent link one. An upgrade stops the hub until the new pods
  are ready (`Recreate`).
- **PostgreSQL through the chart is not run on a stand yet.** The rendered
  connection string is read back by the driver the hub uses, and the hub's
  password and user files are tested against PostgreSQL 18.6; an install
  of the chart against a real PostgreSQL with TLS is not.
- **A changed database password takes a restart** of the pods by hand.
- **No move of a SQLite store into PostgreSQL.**
- **The image checks do not run in CI yet.** `make image-build` and `make
  image-reproducible` are run by hand. `make image-reproducible` builds
  twice in one checkout; it does not repeat the build from a second, fresh
  checkout.
- **The revision label of a tree with changes** names the commit the
  changes sit on; only the version label (`<version>-dirty`) shows that
  the tree differed from it.
- **The chart test runs the hub with a test volume** (`emptyDir`): the
  stand has no StorageClass, so the claim is validated by `chart-check`
  but not bound on a real cluster.
- **The NetworkPolicy is not tested on a cluster**: the stands run Flannel,
  which does not enforce it.
- **Sign-in is not exercised by the chart test**: the hub starts against an
  identity provider that does not exist, because it reaches the provider
  only when someone signs in.
- **`minosctl` has no commands for role bindings or users**; it manages
  its own tokens (`token list|create|revoke`). Role bindings and users are
  managed on the Access screen or through the API.
- **The commands of "The first admin" are not run by any check.**
- **No backup or restore command.** The store is copied with SQLite's own
  tools; a restore has not been tested.
- **The container command above is not run by any check.**
- **One machine is checked in a container, not on a machine.** `make
  vm-test` runs the unit under the systemd of Debian 13 with the user and
  files of the installation block. It does not run the download and its
  verification, a proxy, a sign-in or an attach of a cluster, and it does
  not restore a backup. The sandbox has been run on that systemd only; an
  older systemd may not know some of its options and logs them as unknown.
