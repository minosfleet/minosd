# Limits

What minosd does not do, and what can surprise you today (alpha).

## Three kinds of limit

A limit here is a choice of the design, something not built yet, or
something not shown yet. The ones asked about most:

| Limit | Kind | Why, and what holds or ends it |
|---|---|---|
| The agent holds `os:admin`, also in the observe mode | choice | Talos gives the machine configuration to no lesser role. The certificate is issued by the cluster, lasts six hours and stays in it; the observe image has no code that changes a machine. |
| The manage agent's rights have the reach of cluster-admin | choice | The manifests sync after a Kubernetes upgrade applies what Talos renders, your own inline and extra manifests included, of any kind and namespace. Only the owner grants them, with `manage on`; `manage off` takes them back. |
| No configuration is taken from a machine whose inline manifests hold a private key or pass 256 KiB | choice | A key stays in its cluster. For Cilium, `helm template --set hubble.tls.auto.method=cronJob` writes none; give Argo CD's by URL. Upgrades work either way. |
| Talos's defaults (`contract`) moved between 1.13 and 1.14 cannot be applied | Talos | 1.14 keeps cluster keys in documents no apply changes. |
| A hub in the manage mode is the cluster's management point | choice | As with any management system. The owner sets the mode in the cluster, the hub cannot; a strict mode on the owner's keys is planned. |
| Config imports are allowed unless forbidden | choice | An import is asked by an operator and sends what Talos does not redact; `--config-import=forbidden` at attach stops it. |
| One replica of the agent link | not built | No cluster depends on the hub: agents dial again when it is back. |
| 256 machines of a cluster are read | not built | A bound on one report; a larger cluster is reported up to it, with a problem that says so. |
| A restore from a backup | not shown | The steps are in [install](install.md#the-store-and-its-backup); no test runs them yet. |
| The manage mode above five machines | not shown | The scenario suite runs on three control planes and two workers. |

## What this version does not do

- No cluster creation, no SideroLink, no Terraform provider, no workload
  dashboard (use Headlamp or k9s).
- Supported Talos lines are 1.13 (from 1.13.10) and 1.14. No published
  version skew policy. Built on the Talos 1.15 library, minosd refuses
  1.15 machines, documents and upgrades.
- minosd never takes a cluster whose agent runs in a Kubernetes
  Deployment to Talos 1.15 or later, nor one whose agent's form it cannot
  tell. Detach it, upgrade with `talosctl`, and attach it again with a
  minosctl that attaches on 1.15; this version does not. Such a cluster
  already on 1.15 is shown so (`observed.agentFormMove`). A description
  that names 1.15 for it is still listed as requested; the list does not
  say why it never starts, the cluster's upgrade checks do.
- An unquoted YAML date in an untyped field (a runtime spec override) is
  refused. A machine holding one, on any line, is reported without its
  configuration and gets nothing applied: quote it with `talosctl patch`.
- On 1.13 and 1.14 an external volume named as a user or existing volume
  is refused, as on 1.15: both mount at `/var/mnt/<name>`. One with
  such a pair is reported but gets no apply or upgrade through minosd.
  Talos renames no document: delete one with `talosctl patch`, add it
  under another name.
- The agent sends whole snapshots on its period: a change that came and
  went between two reports is not seen. Refreshing a cluster on request
  is in the API and always fails.
- Join tokens, users, role bindings, upgrades and apply requests have no
  `minosctl` command, and patches are edited in files: use the
  API or the console.
- `minosctl login` needs a browser on the same computer and has no
  `logout` (revoke its token). Commands that need a credential do not
  work on Windows.
- With about 64 machines silent at once a cluster shows as stale.

## The manage mode (experimental)

Do not switch it on in production yet. It has run on stands of up to
five virtual machines (three control planes, two workers).

- **Whoever controls the hub can change a cluster in the manage mode**:
  its configuration (but secrets and identity), its Talos version, and
  its Kubernetes version (same or next minor).
- **Its rights have the reach of cluster-admin** (every object, for the
  manifests sync), held to that use by its code, not by the cluster.
- **In the manage mode the hub manages the cluster in full**: an apply may
  set images, static pods, manifests, files and arguments: give access to
  it as to cluster-admin. The agent's own updates must still be this project's
  signed release, and an upgrade request's Kubernetes images must come
  from `registry.k8s.io` or `ghcr.io/siderolabs/kubelet` with a valid
  signature; an apply is not held to that.
- **Taking it back**: `minosctl manage off` or detach, also without the
  hub. After a compromise, also delete the Roles, RoleBindings,
  ClusterRole and ClusterRoleBinding named `minosd-agent-manage`, and look
  for other bindings to the agent's ServiceAccount.
- Talos upgrades need a factory installer; secure boot is refused.
- Before a 1.13 or 1.14 upgrade only the kernel arguments are checked
  (1.14.7 targets got the installer's full check before this version).
- A cordon the agent cannot prove its own, or of a machine not healthy
  after its reboot or kubelet try, stays: `kubectl uncordon` it.
- Kubernetes upgrades on a single control plane: Talos rolls a failing
  API server back after ten minutes; on 1.13 perhaps the scheduler too,
  even a sound one (tried again). On 1.13 and 1.14.0 an early rollback can
  be refused and leave the failed image: set it back with `talosctl patch
  machineconfig`.
- A self-built amd64 image without extensions gets the plain factory
  installer: upgrade such machines with `talosctl`.
- The gates ask each control plane's API server at its node address: a
  firewall in the way fails every gate; nothing changes.
- The agent holds the machines' secrets in memory while it applies.
- An apply changes whatever Talos accepts, with warnings you
  acknowledge. The gates read health and fresh connections, not every
  path: a firewall rule against other traffic, or a change Talos makes
  only at the next boot, passes them.
- `cluster.inlineManifests`, disk encryption `keys` and
  `diskSelector.size` cannot be set.
- A document named `minosd-agent...` (any kind or case) is the
  agent's: settings touching one are refused (`agentDocument`). Reads
  leave it out; an import gives its machine no settings; an apply or a
  Kubernetes upgrade refuses to write that machine (`documentNotShown`,
  `imageNotBuilt`); one that only reads it, as a Talos upgrade, goes on.
  Talos has no rename: remove it or recreate it renamed; a volume's data
  does not follow.
- A CRI fragment replaces a machine's fragment of the same name whole,
  a registry password included. Changes marked
  `notUndone` (kernel modules, volumes, udev rules, a CRI fragment) are
  not taken back by a revert: remove them with `talosctl`.
- Settings are not applied to a machine with
  fields only it holds that its agent counts and does not name (config
  imports forbidden, or over 1000 paths): describe them, or remove them
  with `talosctl`.
- A configuration's text: at most 1000 paths, 2000 keys in a map, 100
  levels; few empty fields if long.
- With no earlier apply or import there is no revert.
- A configuration an earlier release saved as patches or a whole configuration
  is read-only: not compared, not applied. Import the cluster to go on.
- Apply and upgrade requests are taken over by the agent's next pod.
  When an upgrade's pod cannot renew its Lease (its API server away
  for almost four minutes), its run stops at a fence, and the next session
  gets the request after two quiet minutes. One no session takes
  within ten minutes ends `agentLost`.

## What leaves a cluster

- Secrets Talos defines are withheld. Other values leave as keyed digests
  unless they are on a reviewed allow-list. A digest tells only equal
  from different.
- **A config import sends the machines' configuration in clear**, after
  Talos's redaction; `--config-import=forbidden` stops it (an attach link
  carries what the hub last heard). A redacted value copied elsewhere,
  whole, in base64 (two layers) or as a token's part, refuses the
  machine; else (under 8 characters, a key's name, hex, URL-safe base64,
  URL-escaped, redacted on another machine) it leaves. Free text leaves
  as written, a kernel argument's join token too.
- A secret Talos does not treat as one (a registry mirror URL) leaves as
  a digest. Text in an allowed form (an image tag, a name, a
  registry host) leaves in clear.
- The hub sees which paths are set, that a value changed, which
  machines hold equal values.
- The agent may list `kube-system`'s Deployments and DaemonSets whole:
  whoever holds its token can read their environment.
- **A configuration's free-form fields are stored as written**, and read back
  by the cluster's operators and admins. The hub refuses only fields Talos
  redacts, registry credentials (also in a CRI fragment) and a private
  key in PEM form or its base64 (two layers).

## The agent's credential

- The agent holds `os:admin` in the cluster.
- **A leaked copy of its Talos certificate is a compromise of the
  cluster.** It works for up to six hours from anywhere that reaches the
  nodes, also after detach, and Talos cannot revoke it. In that time it can
  read the CA keys and mint a Kubernetes admin kubeconfig valid for a year.
  After a leak, rotate the Talos and Kubernetes CAs (`talosctl rotate-ca`).
- It is in the Secret `minosd-system/minosd-agent-talos-secrets`: grant
  reading Secrets there as you would grant `os:admin`.
- With Talos API access from Kubernetes switched off on every control
  plane, the credential is no longer renewed and stops within hours; the
  console lists the cluster in Needs attention.
- An agent pod that starts while cluster DNS is down cannot reach Talos
  until DNS is back, unless it already knows the control planes'
  addresses.

## Attach and detach

- Detach leaves what Talos creates for its feature (see
  [attach](attach.md)). Never delete the CustomResourceDefinition
  `serviceaccounts.talos.dev` by hand: Talos will not create it again.
- Attach rewrites the stored machine configuration; comments are lost.
- Detach changes no machine without the `attach-record.yaml` files that
  attach wrote; attach by hand writes none.
- Deleting a cluster in the hub changes nothing in the cluster.
- A cluster whose CA was replaced while detached needs a new record.
- An attach link is spent by whatever fetches it first (a chat preview, a
  scanner). With a link, the hub writes what your `kubectl` applies: read
  it first, or use `minosctl attach`.
- A join token that still counts enrols whoever holds it as the agent.

## The hub's data

- Losing the database loses history, users, bindings, tokens, configurations and
  the audit log. The clusters lose nothing; attach them again.
- No backup or restore command; restore is untested.
- It keeps 10,000 changes per cluster; the audit log grows without limit.

## Sign-in and access

- Groups can be an hour old, or up to 12 (`--groups-max-age`) when
  they cannot be refreshed. Leaving one takes effect then.
- An automation token granted through a group stops when its
  owner's groups are too old: bind the role to the owner. It cannot create
  tokens.
- A deleted user returns if the provider still signs them in: disable
  them.
- Refused reads, and refused calls without a grant, are only in the
  hub's log and metrics. Behind a proxy, the audit log names the proxy's
  address unless `--trusted-proxies` lists it.
- Sign-out reaches the provider only when its endpoint is on the issuer's
  host.

## Running the hub

- With SQLite the hub runs as one pod. With PostgreSQL the API can have
  several replicas, the agent link one; all run one version. Nothing moves
  a SQLite store into PostgreSQL.
- No rate limit on the API or on enrolment; only the attach links, the
  client files and the link CA are limited per client address.
- `/metrics` has no authentication: keep it private.
- Without a TLS certificate the hub speaks plain HTTP, for a proxy that
  ends TLS.
- The chart's NetworkPolicy is not tested on a cluster.
