# The agent and the manage mode

`minosd-agent` is the program `minosctl attach` puts into your cluster. It
connects outward to the hub, reads the machines through the Talos API and
sends what it read. It changes machines only after you switch it to the
manage mode, in the cluster.

Experimental, tried on small test clusters: do not switch the manage
mode on in production yet.

## The agent

There are two images:

- `minosd-agent` observes. It is built without the code that applies a
  configuration, refuses `--mode=manage`, and its Kubernetes account may
  create nothing. Nothing the hub says can make it change a machine.
- `minosd-agent-manage` adds the apply and upgrade engines. It acts only
  on requests through the hub's API, each checked first.

**Two pods on one Lease.** The Deployment `minosd-agent` runs two pods.
The one that holds the Lease `minosd-agent` reports; the other takes
over at once when it stops, in about 100 seconds when its machine dies.
The pods prefer control planes and different machines; after a reboot
or a drain both may share one; `kubectl rollout restart
deployment/minosd-agent -n minosd-system` spreads them again. No
PodDisruptionBudget holds them. Both hold the agent's credentials in
memory.

**What it reads.** From Talos: each machine's version, status, services,
etcd's own status and its configuration, from which secrets are removed
at once with Talos's own redaction. From Kubernetes: its own Secrets,
Lease and Deployment, the Deployments and DaemonSets of `kube-system`
as tables, and Nodes when discovery misses a machine.
In the manage mode also: every Node and Pod as whole objects (environment values included, kept in memory
only), PersistentVolumes and PersistentVolumeClaims (likewise), and the objects and Secrets of `kube-system` that Talos's
bootstrap manifests name, with those of any other namespace your own inline and extra manifests name.

**What leaves the cluster**, to the pinned hub only: the snapshot
(allowed values in clear, the rest as keyed digests), the comparison with
your configuration as path states (no values), host names, the
reports of apply and upgrade requests (steps, paths), in
the manage mode the names of pods disruption budgets hold with
budgets and counts, and of pods a drain cannot move, a check's findings and
the names of the bootstrap objects a sync would write (no Secret's), the
agent's version, the CA certificate's SHA-256, its
certificate request and the join token; in a
config import, the machines' configuration without what Talos redacts.
The Talos certificate and the agent's keys never leave the pod. It
listens on nothing and writes no file. What attach creates is listed in
[the attach inventory](attach.md).

## Switching the manage mode on and off

Only you switch it, in the cluster, with your own kubeconfig. The hub has
no right in the cluster.

```sh
minosctl manage on --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-manage-image REGISTRY/minosd-agent-manage@sha256:DIGEST
minosctl manage off --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-image REGISTRY/minosd-agent@sha256:DIGEST
```

Both print a plan and ask first (`--yes` skips it, `--dry-run` stops). The console shows both images.
Each takes only minosd's signed release image of its mode and
minosctl's version, or yours, by `--trust-agent-image`, which the
console never gives (twice on `manage on`). Both wait
up to five minutes for the agent's rollout.

`on` creates six objects named `minosd-agent-manage`, then runs the
manage image:

| Objects | Rights |
|---|---|
| Role and RoleBinding in `minosd-system` | create Events; get and patch the agent's own Deployment |
| ClusterRole and ClusterRoleBinding | list and patch Nodes; list, evict and delete Pods; list disruption budgets, volumes and claims; write ClusterRoles and their bindings with `escalate` and `bind`; create and patch CRDs; get, list, create, patch and delete every object of every namespace, Secrets included |
| Role and RoleBinding in `kube-system` | read and write ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets |

**These rights have the reach of cluster-admin**: a Kubernetes upgrade
also syncs your own inline and extra manifests, which may be of any kind.
The agent's code, not the cluster, holds it to this page.
An agent switched on by an earlier release keeps the rights it had: run
`minosctl manage on` again when an upgrade ends with `rightsMissing`.

**Taking it back.** `minosctl manage off` deletes the six objects, runs
the observe image and checks that the rights are gone. It needs no hub,
only the image's registry or `--trust-agent-image`.
By hand it is one command, with the `manage-off.yaml` that `minosctl
manage on --agent-image` (the console's) or `attach
--agent-manage-image` writes; else see [the four
commands](attach.md#the-manage-modes-rights):

```sh
kubectl --kubeconfig FILE --context NAME apply --server-side \
  --field-manager=minosctl --force-conflicts -f manage-off.yaml
```

It empties the six objects and rolls the agent to the observe image.
They stay, empty, until `manage off`, `manage on` or detach. Read its
first lines: forced, it takes over a same-named object that is
not attach's, and it belongs to its release.

## The configuration

The configuration (`intent` in the API) is what you want on machines:
patches over Talos's defaults, imported or written.

- **Patches.** A patch targets all machines, a
  role, node labels or one machine. Each machine gets them
  in that order; a later one wins.
- **A machine by keys** (`"kind": "match"`, API):
  `hostname`, `address`, `mac` or `serial`, matched in the agent;
  Apply needs one machine. `uuid` is refused.
- **Versions.** Every save makes a read-only version; the newest 100 and
  the last two applied stay.
- **Validation.** The hub checks a text with Talos's patcher and
  validation for each Talos line before a save or an apply. An error
  keeps Apply closed, also a field Talos refuses beside a document the
  machines hold.
- **Comparison.** The agent reports per machine and path `matches`, `differs`, `absent`, `invalid` or
  `extra` (only the machine has it), or why it could not (`notCompared`).
  The clusters list says "out of sync" after a change outside minosd.

**Refused as a secret:** any field Talos redacts (CA keys, tokens,
service-account and encryption keys, registry credentials), a private
key in PEM form, or its base64, anywhere in the text, and a CRI fragment
that names a registry credential (`auth`, `password`, `token`,
`identitytoken`, `registrytoken`, `Authorization`, or `headers` under a
registry). Put those in a `RegistryAuthConfig` with `talosctl`.

**Your free text is stored as written.** The hub does not judge
files, environments, manifests and extension configuration. Only the
cluster's operators and admins read them back.

## Apply requests

A request applies the current configuration version. Two switches must be on:
the agent in the manage mode, and the cluster's setting `apply` at
`onRequest` (both are the console's **Management** slider; in the API, a field of the cluster).

1. The agent checks every machine first. If any cannot take the change,
   nothing changes.
2. Control planes go first, one at a time, then one worker alone, then the
   rest one at a time or in batches (`workersAtOnce`).
3. Each machine gets the patches merged into its running configuration
   and applied in Talos's **try** mode, which Talos reverts
   after 2.5 minutes (5 when a control-plane component restarts). After
   a boot the machine first keeps what it runs.
4. The agent reads **health gates** until they pass three times in a row:
   machine and kubelet healthy, both taking fresh connections; on control
   planes, etcd healthy and the API server answering `/readyz`. Every
   control plane is gated again before each control plane and each batch.
   A gate missed before a change is read again for 80 seconds, then named.
5. If the gates pass, the configuration is kept (no-reboot mode). If not,
   Talos rolls the try back and the rollout stops.

An apply never reboots; it may name machines.

**What it may change.** Every patch Talos accepts except secrets, the cluster's identity
(CAs, tokens, `machine.type`, the agent's access) and arguments
Talos sets or that would cut you off; on 1.13 also boot-only fields. A
control plane is never renamed. Left-out paths say why
(`notAppliedFor`). Warnings of changing paths must be
acknowledged (`acknowledgedWarnings`), or the hub answers 409.

| Warning | Meaning |
|---|---|
| `mayCutNetwork` | may stop answering; the try rolls back |
| `renamesNode` | old Node stays; undone, may need a reboot |
| `restarts...` | that component restarts |
| `nextBoot`, `nextUpgrade`, `nextEtcdStart` | in effect only then |
| `notUndone` | a revert keeps it |
| `removesDocument` | a whole document goes |
| `overwritesChange` | a hand change is undone |
| `returnsToDefault` | unstated: Talos default |
| `mayBlockImages` | pulls may fail |
| `createdOnlyIfMissing` | existing objects stay |
| `noEffect` | ignored once installed |
| `notTriedByMinosd` | unclassified |

The first link or DHCP document stops Talos's default DHCP on every
interface: a machine that lives on it needs a `DHCPv4Config` in the same
change.

**Gates read Talos and Kubernetes, not workloads** (a label that moves
a workload passes them): workers go one at a time by default.

**Cancel and loss.** A cancel, or two minutes without the hub, starts
no further machine; Talos takes a pending try back when its window
ends. Silent for ten minutes: `agentLost`.
The next session keeps a healthy machine's pending try or, when late,
reruns it.

**Revert** makes a new configuration version from the version the machines
held before the apply; with none it is refused (`noEarlierVersion`).
Deleting a line gives the field back to Talos's default at the next
apply; `!remove` on a field takes out what Talos generates there (on
1.14, also the control-plane taint of a single control plane).

**Taints on workers** Talos cannot set: such an apply is refused whole
(`taintOnWorker`).
Use `kubectl taint`. Remove a taint an older agent gave a worker with
`$patch: delete`, or its labels stop.

**Your own `talosctl apply-config`** during the agent's window can
overwrite its change, or be overwritten: Talos has no locking.

## Upgrades

An upgrade request moves Talos (kind `talos`) or Kubernetes (kind
`kubernetes`) to a version: control planes one at a time, one worker
alone, then the rest. Before a step on the machine the agent runs on, the
agent waits for a rollout of its own (after `manage on`), three minutes
at most, then hands the request to its standby pod on another
node; with none ready, that machine goes last (its row says so). A cluster of two
control planes needs `allowTwoControlPlanes`. Only one upgrade, apply or
agent update is open per cluster.

**Talos.** Each machine gets the image factory's installer for its own
platform and schematic; the agent checks the installer's signature. A
stock amd64 machine gets the empty schematic. A request may name a
schematic of official extensions only, and must acknowledge it where it
changes a machine's extensions. Secure boot is refused. **On amd64 an
image you built yourself without extensions (with an overlay, extra
kernel arguments or your own kernel) looks stock to the agent and would
get the plain factory installer, losing those changes:** upgrade such
machines with `talosctl`, never through minosd.

**Kubernetes.** The agent moves only the image tags of the API server,
controller manager, scheduler, kube-proxy and kubelet, as `talosctl
upgrade-k8s` does, each in try mode behind the gates, API servers first.
Nothing reboots.
The target is the same or next minor; on a minor step it
runs `upgrade-k8s`'s pre-checks.

- **Checked before you ask.** The wizard's Checks step (`createUpgradeCheck`
  in the API) has the agent look with the code that runs a request, and
  change nothing. It names each flag, feature gate, admission plugin and API
  the version removes and the cluster uses, and the objects the manifests
  sync would write. You may accept a finding by its name (`acceptedFindings`);
  the audit log says who did. The agent looks again before any machine and
  refuses what is not accepted. Nothing else can be accepted: not a
  signature, the version path or etcd's health.

- **Signatures.** Before any machine changes, every image must come from
  `registry.k8s.io` or `ghcr.io/siderolabs/kubelet` and its tag resolve to
  a digest signed by the Kubernetes release or Sidero Labs. There is no
  override: with a private registry, upgrade with `talosctl`.
- **Early rollback.** If a changed static pod crash-loops or the kubelet
  fails, the agent restores the previous configuration at once, before
  Talos's window ends. Not on a single control plane's API
  server, which waits for the window, nor for a crash while the API is
  away. On Talos 1.13 and 1.14.0 Talos may
  refuse that restore and also end its own rollback: the machine keeps
  the failed change and the request ends `rollbackUnconfirmed`.
- **The manifests sync** ends the request: the agent applies what Talos
  renders: kube-proxy, CoreDNS, the network, their RBAC, and your own
  inline and extra manifests as the machine configuration holds them. **It
  overwrites what was changed since**: a Cilium installed from an inline
  manifest and later upgraded with Helm goes back to the inline version, so
  update the manifest first or leave the sync out. It deletes objects with
  Talos's inventory mark that are in no manifest any more, of any kind but
  a CRD and a Namespace. The check lists every object it would create,
  change or delete.
  If it fails (a machine is off: `manifestsNotReady`), `talosctl upgrade-k8s
  --to VERSION` finishes it. An obsolete object without the mark is kept
  (`manifestsNotOwned`): `talosctl upgrade-k8s` deletes it; to keep it for good,
  remove its key from the ConfigMap
  `kube-system/talos-bootstrap-manifests-inventory`.
  `bootstrapManifests: leave` skips the sync. What it
  leaves (the ConfigMap `talos-bootstrap-manifests-inventory`, the field
  manager `talos`) stays after detach.

**Drain.** With `drain`, each node is cordoned and drained like `kubectl
drain --ignore-daemonsets --delete-emptydir-data` without `--force`:
disruption budgets hold. Before a machine's cordon the agent reads the
budgets over its pods; if one holds, it waits up to the drain timeout with
the node untouched, then pauses the request on that machine with the pods
and budgets named (`pausedFor: drainHeld`). A drain still held at its
bound gives the node back and pauses the same way. During the wait, or on
Continue, you may pick pods to delete: the agent deletes exactly those, by
UID, with their own grace period, and evicts the rest, for that try. In a batch of workers the pause comes once every machine
of the batch has ended or is held; one Continue may pick pods on each. Such a pause says since when, rings
the bell once and has no time bound. The wizard's Checks step shows the
pods budgets hold now and the pods whose
volume only their node can mount: drained, they wait Pending until it
returns; a held pause names those its drain evicted, which Continue evicts again. Without a drain they stay in place. An agent installed by an earlier `minosctl
manage on` lacks the rights for this (run it again) and ends such a
machine `drainBlocked`. The only schedulable node
is not drained. A node cordoned before stays so. A cordon the agent
cannot prove its own says `cordonKept` or `nodeReplaced`: check the node,
then `kubectl uncordon NODE`. A one-replica hub
in the cluster may stay Pending behind the cordon: upgrade its machine
without a drain.

**Step mode and pause.** In step mode a request pauses after every step
(a machine, a control plane's API server, the rest of its images, or a
kubelet) and each resume runs one step. A pause on a
running request lets the current step finish. While paused nothing is
cordoned or tried, and nothing times out. Stopping is not a rollback:
upgraded machines stay upgraded.

**Went back.** After an upgrade ends done over every machine, the hub
compares later views with it. A Talos version, or an API server's or
kubelet's image, older than that upgrade left is shown as "went back",
with the upgrade it undid. It is usually an apply of an older file with
`talosctl` or from Git: set the version there. The bell rings when it
first appears. The hub only tells; it changes nothing.

## Updating the agent from the hub

An observe agent is updated with `minosctl attach`. A manage agent can
also be updated from the console or the API, to the hub's own release.
The agent checks offline, against a Sigstore root built into it, that the
image was signed by this project's release workflow at a release tag and
is newer than itself: no downgrade, no sideways move. It then changes only
the image of its own Deployment.

**After a failed update** (the new image does not start, or ends within
its first 30 seconds; one that crashes later counts as started and the
rollout goes on), an old pod keeps
reporting and the update fails after ten minutes. minosd does not roll
back: `kubectl rollout undo deployment/minosd-agent -n minosd-system`
does; the hub's updates are then refused until `minosctl manage on`,
which also updates an agent that refuses the hub's offer.

## What the manage mode grants

In the observe mode the hub changes nothing in the cluster. In the manage
mode it is the cluster's management point: it can

- change any configuration Talos accepts within the rules above, the
  images, pods and files machines run included;
- upgrade Talos and add official extensions; on a machine with no readable
  schematic, an acknowledged override drops what else its image carried;
- upgrade Kubernetes by one minor, draining nodes;
- update the agent to a newer signed release.

Give access to such a hub as you give cluster-admin. The hub cannot
switch the manage mode on, move the agent back, or update the agent to
code the release workflow did not sign. `minosctl manage off`, or
deleting the hub, leaves the cluster whole.

With the cluster-wide rights a compromised hub could add bindings that
`manage off` and detach leave ([limits](limits.md)). A strict mode, in which the agent
applies only what you signed with a key the hub never holds, is planned.

## Words you will see

| Word | Meaning |
|---|---|
| `done` | every machine confirmed or already on target |
| `failed` | ended with a reason; see each machine |
| `refused` | nothing was changed; `refusedBecause` says why |
| `agentLost` | the hub heard nothing for ten minutes; check the cluster |
| `rolledBack` | the try was not kept; the machine holds its old configuration |
| `tryPending` | a try may run that is not kept; apply its own configuration with `--mode no-reboot`, or reboot it |
| `installedNotRebooted` | new Talos installed; boots at the next reboot; `talosctl rollback --nodes NODE` sets it back |
| `cordonKept`, `nodeReplaced` | a node may still be cordoned |
| `rollbackUnconfirmed` | the failed image change may still be on the machine: set the image field back with `talosctl patch machineconfig` |
| `manifestsSyncFailed` | machines done; run `talosctl upgrade-k8s --to VERSION` |
