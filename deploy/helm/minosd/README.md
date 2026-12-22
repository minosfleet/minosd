# The minosd chart

The hub of minosd for Talos Linux clusters, as one Deployment of the
`minosd` binary: the API and the web interface on port 8080, the agent link
on port 8443, health and metrics on port 9090, and a SQLite file on a
PersistentVolumeClaim; or, with your own PostgreSQL, the roles as separate
Deployments and more replicas of the API and the jobs. It needs Kubernetes
1.34 or later. The full guide is
[docs/install.md](https://github.com/minosfleet/minosd/blob/main/docs/install.md); this page is the short form.

The chart installs images only by digest. The chart of a release names the
hub's image of that release by digest (the hub hands out the agent images
of its own release itself); the chart in
the source tree names none and refuses to render until `image.digest` is
set.

## Install a release

Pull the chart once, check that helm pulled the digest the release notes
give, verify that digest, and install the file you verified, not the tag
again:

```sh
set -e   # a failed check stops here, before helm install
id='https://github.com/minosfleet/minosd/.github/workflows/release.yml@refs/tags/vX.Y.Z'
issuer=https://token.actions.githubusercontent.com
chart=sha256:<the chart's digest in the release notes>

pulled=$(helm pull oci://ghcr.io/minosfleet/charts/minosd --version X.Y.Z 2>&1)
grep -qx "Digest: $chart" <<<"$pulled"   # stops unless helm pulled that chart
cosign verify "ghcr.io/minosfleet/charts/minosd@$chart" \
  -a image=charts/minosd -a version=vX.Y.Z \
  --certificate-identity "$id" --certificate-oidc-issuer "$issuer"

# the hub's image the verified chart names, verified by its digest (the
# hub checks the signatures of the agent images of its release itself):
helm show values ./minosd-X.Y.Z.tgz | grep -E 'digest:'
# docs/release.md, "Verifying a release", has the loop over the three images:
# https://github.com/minosfleet/minosd/blob/main/docs/release.md#verifying-a-release

kubectl create namespace minosd
kubectl -n minosd create secret generic minosd-oidc --from-file=client-secret=./client-secret
helm install minosd ./minosd-X.Y.Z.tgz -n minosd -f values.yaml
```

The least `values.yaml` needs:

```yaml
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

After the install, Helm prints the chart's notes: the image that runs, by
digest, the commands that show the hub is ready, how to reach the console
and the API, the state of sign-in, the agent images the hub hands to
clusters, and a warning for each setting that real use still needs.

To install the chart of the source tree, set `image.digest` to the digest
of an image you built or verified, and set `hub.agentImage` and
`hub.agentManageImage` yourself: a hub built from the tree is of no
release, and has no agent images of its own. `image.allowTagOnly: true` runs
`image.repository:image.tag` without a digest, in the chart of the source
tree only: the chart of a release refuses it. It is for local development
only, never for production: a tag can be moved to another image.

## Values

The main keys; `values.yaml` describes every key, and `values.schema.json`
refuses any key it does not list. No value holds a secret: secrets come
from Secrets you create, by name.

| Key | Default | What it is |
|---|---|---|
| `image.repository` | `ghcr.io/minosfleet/minosd` | The hub's image |
| `image.digest` | the release's; empty in the tree | `sha256:<64 hex>`. Required |
| `image.allowTagOnly` | `false` | Run `repository:tag` without a digest. Local development only |
| `hub.publicURL` | none | The https address of the hub. Required |
| `hub.link.publicAddress` | none | The host and port agents dial. Required |
| `hub.oidc.issuer`, `hub.oidc.clientID` | none | The identity provider and the hub's client there. Required |
| `hub.oidc.clientSecret.existingSecret` | empty: a public client | The Secret with the client secret, mounted as a file |
| `hub.bootstrapAdminSubject` | empty | One person who is admin without a role binding; remove it once role bindings exist |
| `hub.agentImage` | empty: the hub's own | Overrides the agent's image, `registry/name[:tag]@sha256:<64 hex>`, that attach links hand to clusters. Empty: the image of the hub's release, whose signature the hub checks |
| `hub.agentManageImage` | empty: the hub's own | Overrides the manage mode's agent image, pinned the same way |
| `hub.agentRegistry` | empty: `ghcr.io/minosfleet` | A mirror that holds the release's agent images under their names and tags |
| `hub.publicTLSPin`, `hub.publicTLSTrusted` | empty, `false` | How a machine fetching an attach link trusts the certificate at `hub.publicURL` |
| `hub.trustedProxies` | `[]` | Addresses or CIDR ranges whose `X-Forwarded-For` names clients in the audit log, sign-in entries and the limit on attach link fetches. Every address in a listed range is believed: a pod CIDR lets every pod name any client. List only the ingress controller's own addresses, or limit `networkPolicy.ingress.api` to it |
| `hub.talos.factoryURL` | `https://factory.talos.dev` | The image factory whose list of Talos versions the console's upgrade wizard offers, read when the wizard first asks; empty: none |
| `hub.talos.versionsConfigMap.name`, `.key` | empty, `versions.json` | A ConfigMap whose key holds a JSON list of Talos versions (`["v1.14.7", ...]`), read instead of the factory by a hub with no way to it |
| `hub.tls.existingSecret` | empty: plain HTTP behind your proxy | A `kubernetes.io/tls` Secret for the hub to serve TLS itself |
| `store.type` | `sqlite` | `postgres` for your own PostgreSQL: separate roles and more replicas of `api` and `worker` |
| `store.postgres.host`, `.port`, `.database`, `.user` | none, `5432`, `minosd`, `minosd` | Where the database is. `host` is required with `postgres` |
| `store.postgres.existingSecret.name`, `.passwordKey`, `.userKey` | none, `password`, empty | The Secret with the password (and the user, when `userKey` is set: `username` for CloudNativePG and Zalando, `user` for Crunchy PGO), mounted as files. `name` is required with `postgres` |
| `store.postgres.sslMode`, `.ca` | `verify-full`, none | TLS to the database, and its CA from one key of a Secret or a ConfigMap |
| `roles.<role>.enabled`, `.replicas` | `all` alone, 1 | The roles as Deployments; more than one pod only with `postgres`, and one of `all` or `gateway` |
| `persistence.enabled` | `true` | `false` puts the data volume (the SQLite file, the link CA) on an `emptyDir`, lost with the pod: tests only |
| `persistence.existingClaim` | empty | Use this claim instead of creating one |
| `persistence.keepOnUninstall` | `true` | Keep the created claim when the release is uninstalled |
| `service.link.type` | `ClusterIP` | Publish the agent link (a load balancer, a node port); TLS must pass through untouched |
| `networkPolicy.enabled` | `true` | A NetworkPolicy for the API, link and ops ports |

The pod meets the Pod Security Standard "restricted" (user 65532, read-only
root, all capabilities dropped, seccomp `RuntimeDefault`, no privilege
escalation) and mounts no service account token: the hub does not call the
Kubernetes API. No value loosens this.

## Upgrade

Verify the new chart as above, then upgrade from the file:

```sh
helm upgrade minosd ./minosd-X.Y.Z.tgz -n minosd --reset-then-reuse-values -f values.yaml
```

Use `--reset-then-reuse-values`, or pass your values files again with
neither flag. Do not use `--reuse-values`: it keeps the old chart's
defaults, its image digests included, so the new chart would run the old
images. The Deployments use the `Recreate` strategy, because one process
writes the SQLite file, the agent link is one process, and with PostgreSQL
there is no rolling upgrade across a change of the schema: the hub is down
from the moment the old pods stop until the new ones are ready. Back up first
([docs/install.md](https://github.com/minosfleet/minosd/blob/main/docs/install.md#upgrade-in-place)) and read the release notes.

## PostgreSQL

```yaml
store:
  type: postgres
  postgres:
    host: minosd-db-rw.databases.svc   # CloudNativePG's Service
    existingSecret:
      name: minosd-db-app              # holds username and password
      userKey: username
    ca:
      secret:
        name: minosd-db-ca             # only ca.crt is mounted
```

No password is a value: the chart mounts it from the Secret as a file. A
changed password takes `kubectl rollout restart` of the Deployments (the
notes list them). Moving a SQLite store into PostgreSQL is not offered.
The full section: [docs/install.md](https://github.com/minosfleet/minosd/blob/main/docs/install.md#postgresql).

## Uninstall

```sh
helm uninstall minosd -n minosd
```

What stays:

- the PersistentVolumeClaim `<name>-data` (`<name>` is the release name,
  with `-minosd` added unless it already contains `minosd`) while
  `persistence.keepOnUninstall` is `true` (the default): the chart marks it
  `helm.sh/resource-policy: keep`. It holds the hub's users, role bindings,
  tokens, audit log, attachment records and the link CA. To use it again,
  name it in `persistence.existingClaim`; delete it to drop them. A claim
  named in `persistence.existingClaim` is never the chart's, and stays;
- the Secrets and the namespace you created;
- everything in the clusters: an attached cluster keeps working without the
  hub. Its agent keeps trying to reach the hub until you detach it
  ([`minosctl detach`](https://github.com/minosfleet/minosd/blob/main/docs/attach.md)), which works when the hub is gone.
