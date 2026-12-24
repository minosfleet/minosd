# minosd

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/minosd-logo-on-dark.svg">
  <img src="docs/brand/minosd-logo-on-light.svg" alt="minosd" width="240">
</picture>

minosd is an open hub for Kubernetes clusters on Talos Linux nodes. The
cluster owns itself: the hub shows what it runs, compares it with your
configuration and holds none of its secrets. Clusters attach and detach freely.
If the hub is gone, they keep running and you manage them with `talosctl`
and `kubectl` as before; you lose only the hub's own records.

minosd is built for Talos Linux and is not affiliated with Sidero Labs.

## Two modes

The owner sets the mode per cluster, in the cluster; the hub cannot.

| Mode | What the hub can do |
|---|---|
| Observe (default) | Read and report. The agent's image has no code that changes a machine. |
| Manage (experimental) | Apply the cluster's configuration, upgrade Talos and Kubernetes machine by machine, and update the agent to a signed release. Switched on with `minosctl manage on`. |

In the manage mode, whoever controls the hub can change that cluster's
configuration, the code its machines run included, and reboot, drain and
upgrade its machines: access to the hub is then access to the cluster.
The hub stores none of the cluster's secrets. `minosctl manage off` takes the grant back,
also when the hub is gone. [Status](#status) says where each mode stands.

## How it works

- `minosctl attach` puts one agent into the cluster, in its own namespace.
  It prints its plan and asks first. `minosctl detach` removes it, also
  without the hub.
- The agent dials out to the hub; the hub never connects to a cluster.
- The agent reads Talos with a certificate the cluster issues itself
  (`os:admin`, six hours, renewed). It never leaves the cluster. A leaked
  copy is a compromise of the cluster.
- Before anything leaves, secrets are withheld. Values on a reviewed
  allow-list leave in clear; all others as keyed digests. A config import
  an operator asks for sends the machines' configuration, without what
  Talos redacts; the owner may forbid imports.
- The hub keeps a small store (SQLite or PostgreSQL): users, access,
  configurations, history, the audit log. Cluster reports are read again by a
  new hub.
- People sign in with OpenID Connect; roles are viewer, operator, admin.
  The console and `minosctl` call only the public API.

## Try it

[docs/quickstart.md](docs/quickstart.md) takes one clean Linux machine
to a hub with a cluster attached: the hub under
systemd, Dex as the identity provider, Caddy for TLS, and a test Talos
cluster in Docker.

For a real install (one machine, a container or the Helm chart), see
[docs/install.md](docs/install.md). Releases publish the binaries, the
images under `ghcr.io/minosfleet/` and the chart
`oci://ghcr.io/minosfleet/charts/minosd`.

## Documentation

| Page | What it answers |
|---|---|
| [docs/quickstart.md](docs/quickstart.md) | One machine, from empty to a cluster attached |
| [docs/install.md](docs/install.md) | Installing the hub, sign-in, the store |
| [docs/attach.md](docs/attach.md) | What attach adds, what detach removes and leaves |
| [docs/manage.md](docs/manage.md) | The manage mode: applies, upgrades, risks |
| [docs/hub.md](docs/hub.md) | The hub's settings, access and tokens |
| [docs/limits.md](docs/limits.md) | Every known limit |
| [docs/faq.md](docs/faq.md) | The hub is down or lost its state, and other questions |

## Status

Alpha, published as pre-releases. The API is `v1alpha1` and may change;
[CHANGELOG.md](CHANGELOG.md) says how. Supported: Talos 1.13 from 1.13.10,
and 1.14. What stands behind each part is tests on the project's stands,
not yet use in the field:

| Part | Shown by tests | Not shown yet |
|---|---|---|
| Observe | Attach, observe and detach end to end on Talos clusters; after detach the cluster is compared with its state before attach. The image is held to no code that changes a machine. | Use outside the project's stands. |
| Manage (experimental) | Before each release, on three control planes and two workers: an apply and its revert, a Talos upgrade against drains that disruption budgets hold, a Kubernetes upgrade watched for version order, the agent's pod lost mid-run. | Larger clusters, bare metal, long use. Not for production yet. |
| The hub | Each release upgrades in place from the previous one. A lost store costs the clusters nothing: attach them again. | A restore from a backup; more than one replica of the agent link. |

## How it is made

minosd is written and tested by AI coding agents. The maintainer sets
its principles, makes the design decisions ([docs/adr](docs/adr)),
chooses among drafts of every screen and accepts each release on test
clusters. No person reviews the code line by line. Every change passes
the checks below instead, and changes to the parts that touch your
clusters or secrets also get a review by a separate agent that sees the
code, not its author's reasoning. The maintainer answers security
reports ([SECURITY.md](SECURITY.md)).

## How it is checked

- Every change passes `make check` before it reaches `main`: the tests
  (under the race detector on the merge queue's entry), the API contract with its breaking-change gate, both stores,
  the console's size and time budgets and `govulncheck`; CI also builds
  the release twice and compares the results.
- The stand tests (`make stand-e2e`, `make stand-scenarios`) run on Talos
  clusters made for the run. Each check of the scenario suite was seen
  failing on a planted fault.
- The agent link and the run of a request are specified in TLA+ and
  checked with TLC, each with broken variants the checker must refuse
  ([docs/design](docs/design/README-request-run.md)). The link is fuzzed.
- Releases are signed, with SBOMs and provenance
  ([docs/release.md](docs/release.md)).
- [SECURITY.md](SECURITY.md) lists what the design relies on, each with
  the tests that hold it; [docs/limits.md](docs/limits.md) gives every
  limit, and the reason for those that are a choice.

## Licence

Apache-2.0, see [LICENSE](LICENSE). There is no contributor licence
agreement.
