# minosd

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/minosd-logo-on-dark.svg">
  <img src="docs/brand/minosd-logo-on-light.svg" alt="minosd" width="240">
</picture>

minosd is an open hub for managing Kubernetes clusters on Talos Linux
nodes. It is designed so that clusters attach to it and detach from it
freely, and keep working without it: the cluster owns itself, and minosd is
a layer over it that shows what the cluster runs, carries the owner's
intent to it, and holds none of its secrets.

minosd is built for Talos Linux and is not affiliated with Sidero Labs.

## Status

Alpha. The first public release is `v0.2.0-alpha.1`. The API is
`v1alpha1` and may change between pre-releases; the changelog says how.

minosd works in two modes, chosen per cluster by its owner, in the cluster:

- **Observe**, the default. The agent reads the cluster and reports to the
  hub. Its image is built without the code that applies a configuration,
  and the hub cannot change anything in the cluster
  ([the agent](docs/agent.md#what-it-may-do)).
- **Manage**, experimental. The owner switches it on with `minosctl manage
  on` (or by applying `manage.yaml`), with their own kubeconfig; the hub
  cannot switch it on. The agent then applies the cluster's intent when an
  operator asks for it through the API, one machine at a time in Talos's
  try mode, behind health gates, with a rollback when a gate fails. An
  apply may change the fields Talos changes without a reboot (node labels,
  annotations and taints, kubelet, network, registries, sysctls and others,
  and the extra arguments of the control plane's components); an apply
  refuses secrets, the machine's CAs, the agent's own access, installs
  and upgrades ([the manage mode](docs/agent.md#the-manage-mode)). In
  the manage mode the agent also runs Talos upgrade requests, which drain
  and reboot the machines one at a time
  ([upgrade requests](docs/agent.md#upgrade-requests)), Kubernetes
  upgrade requests, which move the control planes' static pods, the
  kube-proxy field and every kubelet to a newer Kubernetes version
  ([upgrades of Kubernetes](docs/agent.md#upgrades-of-kubernetes)), and
  updates of itself to an image this project's release signed.

The risk of the manage mode, stated plainly: in the manage mode whoever
controls the hub can change that cluster's configuration, within those
fields, and can upgrade Talos on its machines, rebooting them, as with
any management system. It can also move the control planes' static pods
(API server, controller manager, scheduler), the kube-proxy field and
every kubelet to another Kubernetes version, of the same or the next
minor and never a lower one, restarting them and draining nodes; the
agent takes only images of the upstream repositories whose tag names a
digest signed by the Kubernetes release (registry.k8s.io) or Sidero Labs (the kubelet). A compromised hub
can then change it. The cluster's secrets still never leave it. The owner takes the grant
back with one command, `minosctl manage off`, also when the hub is gone.
In the observe mode a compromised hub can change nothing.

**Do not switch the manage mode on in production yet.** It has run on
stands of two virtual machines and in tests, not on real fleets
([limits](docs/limits.md#the-manage-mode-experimental)).

The documentation for the people who run the clusters starts at
[docs/README.md](docs/README.md).

## What it does

- **Attach and detach.** `minosctl attach` adds the agent to a cluster and
  `minosctl detach` removes it, also when the hub is gone. Both talk to the
  Kubernetes and Talos APIs themselves with your kubeconfig and
  talosconfig, print their plan and ask before they change anything.
  Everything attach adds is listed in [the attach inventory](docs/attach.md),
  and detach removes it, apart from a few objects Talos itself creates for
  its feature. The console can also attach a cluster with a one-time link.
- **Observation.** The agent in each cluster dials out to the hub and
  sends what it reads: machines, Talos and Kubernetes versions, health,
  etcd, the kubelet and the system components of `kube-system`, and the
  fields of the configuration that the manage mode may change. Secrets
  are removed in the cluster; other values leave in clear only when a
  reviewed allow-list permits it, and otherwise as keyed digests
  ([how minosd works](docs/concepts.md)). The hub keeps the history of
  changes and shows a silent cluster as stale, then disconnected.
- **The owner's intent.** A cluster can have an intent: Talos patches that
  say what its machines should hold, with targeted layers for a role, for
  node labels or for one machine. The hub validates it against the Talos
  line, keeps its last 100 versions, can lay it out and rewrite it for
  Talos 1.14, and refuses the fields Talos redacts and private keys by
  their PEM form in it; the rest is kept as written and read back by
  operators and admins only, and is compared, not applied. The agent compares every
  machine with the intent and reports, per path, whether it matches,
  differs, is absent or invalid; never a value
  ([ADR-0057](docs/adr/0057-cluster-intent.md),
  [ADR-0076](docs/adr/0076-targeted-intent-layers.md),
  [ADR-0101](docs/adr/0101-owner-text.md)).
- **Apply and revert** (the manage mode). An apply request applies the
  current intent to every machine or to chosen ones; control planes go
  alone, workers in batches after the first. Each machine reports its
  steps as they happen, and an apply can be called off. The revert of an
  apply makes a new version of the intent that takes it back
  ([apply requests](docs/hub.md#apply-requests),
  [revert](docs/hub.md#the-revert-of-an-apply)).
- **Access.** People sign in with OpenID Connect at your own identity
  provider. Three roles (viewer, operator, admin) are bound to people or
  groups, for the whole fleet, for chosen clusters or for clusters by
  label. The hub issues tokens for programs that never grant more than
  their creator holds, and keeps an audit log
  ([roles and tokens](docs/hub.md#roles-and-tokens)).
- **The API and its clients.** Every capability is an operation of the
  OpenAPI contract in [api/](api/README.md). The web console, built into
  the hub's binary, and `minosctl` call only that API. `minosctl` signs in
  through the browser (`login`), says who a token is (`whoami`), manages
  tokens (`token`), switches the mode (`manage`) and formats or rewrites
  an intent's file (`intent`).
- **The hub.** One static binary with its own store: SQLite, or PostgreSQL
  for several API replicas. It runs as a binary, in a container or with
  its Helm chart, with structured logs, metrics and optional trace export
  ([the hub](docs/hub.md), [installing](docs/install.md)).

## Limits

The main ones. The full list, with the reasons, is in
[docs/limits.md](docs/limits.md).

- No cluster creation, no SideroLink, and no Terraform provider yet.
  Talos and Kubernetes upgrades run in the manage mode only; a Talos
  upgrade only with a factory installer, a Kubernetes upgrade without the
  manifests sync, which stays `talosctl upgrade-k8s`
  ([limits](docs/limits.md#what-this-version-does-not-do)). The API is shaped so that
  a provider can be built on it
  ([limits](docs/limits.md#what-this-version-does-not-do)).
- Talos 1.13 from 1.13.10, and 1.14. Other lines show digests only, and
  the manage mode refuses their machines
  ([ADR-0010](docs/adr/0010-talos-versions-and-names.md)).
- The manage mode cannot hold off the owner's own `talosctl`: Talos has no
  optimistic concurrency, so the last apply wins. Its health gates see
  only what Talos and Kubernetes report within the try's window
  ([the agent](docs/agent.md#limits)).
- A leaked copy of the agent's Talos certificate is a compromise of the
  cluster: it is `os:admin` for up to six hours, Talos cannot revoke it,
  and in that time it can make credentials that last much longer
  ([limits](docs/limits.md#the-agents-credential)).
- Every report is a full snapshot, no deltas: a change between two
  reports can be missed ([the agent](docs/agent.md#limits)).
- A cluster of more than 256 machines or 50000 configuration fields is
  refused ([ADR-0039](docs/adr/0039-snapshot-commits.md)).
- Losing the hub's store loses history, users, tokens, the intents and the
  audit log. The clusters' current view is read again
  ([limits](docs/limits.md#the-hubs-data)).
- On SQLite the chart runs one hub process. On your own PostgreSQL it can
  run several replicas of the API and the jobs; the agent link is served by
  one process ([the hub](docs/hub.md#several-replicas)). The chart's
  PostgreSQL install is not yet run on a stand, and nothing moves a SQLite
  store into PostgreSQL ([install](docs/install.md#postgresql)).
- A group removed at the identity provider keeps its access until the hub
  reads the person's groups again: within an hour while the hub runs and
  the provider gives it a refresh token, else at the next sign-in, 12
  hours at most by default
  ([limits](docs/limits.md#sign-in-and-access)).
- CI runs the end-to-end stand test on Talos 1.14 in Docker, started by
  hand. Talos 1.13,
  upgrades and the manage mode's stand test run by hand on virtual
  machines ([the stand test in CI](docs/design/stand-ci.md#limits)).
- Releases publish the hub's image, both agent images and the chart; nothing
  is signed while the repository is private ([releases](docs/release.md#limits)).

## Documentation

| Page | What it answers |
|---|---|
| [How minosd works](docs/concepts.md) | What the hub is to a cluster; what leaves a cluster and what never does; what the hub keeps |
| [Installing the hub](docs/install.md) | The binary, the container, the Helm chart, sign-in, the first admin, the store and its backup |
| [Attach and detach](docs/attach.md) | Everything attach adds to a cluster, and what detach removes and leaves |
| [The agent](docs/agent.md) | What the agent may do, the manage mode, its arguments and limits |
| [The hub](docs/hub.md) | Every setting, sign-in, roles and tokens, intents, apply requests, the store |
| [Limits](docs/limits.md) | Every stated limit, in one place |
| [The API contract](api/README.md) | The OpenAPI document and its gates |
| [Decision records](docs/adr/README.md) | Why minosd is built the way it is |
| [Releases](docs/release.md) | What a release holds and how to verify it |
| [Contributing](CONTRIBUTING.md) | How to build, run the checks and propose a change |
| [Security](SECURITY.md) | How to report a vulnerability, and what the design relies on |
| [Changelog](CHANGELOG.md) | What each release brings, and its upgrade notes |

## Installing

Releases publish the binaries, the images `ghcr.io/minosfleet/minosd`,
`ghcr.io/minosfleet/minosd-agent` and `ghcr.io/minosfleet/minosd-agent-manage`,
and the chart `oci://ghcr.io/minosfleet/charts/minosd`. How the hub is
installed, and how to verify what a release publishes, are described in
[docs/install.md](docs/install.md) and [docs/release.md](docs/release.md).

## Licence

Apache-2.0, see [LICENSE](LICENSE). There is no contributor licence
agreement.
