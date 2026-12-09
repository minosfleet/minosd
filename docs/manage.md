# The agent and the manage mode

`minosd-agent` is the program `minosctl attach` puts into your cluster. It
connects outward to the hub, reads the machines through the Talos API and
sends what it read. It changes machines only after you switch it to the
manage mode, in the cluster.

The manage mode is experimental and has run on small test clusters only.
Do not switch it on in production yet.

## The agent

There are two images:

- `minosd-agent` observes. It is built without the code that applies a
  configuration, refuses `--mode=manage`, and its Kubernetes account may
  create nothing. Nothing the hub says can make it change a machine.
- `minosd-agent-manage` adds the apply and upgrade engines. It acts only
  on requests made through the hub's API and checks each before it acts.

**Two pods on one Lease.** The Deployment `minosd-agent` runs two pods.
The one that holds the Lease `minosd-agent` reports; the other stands by
and takes over when the first stops. An orderly stop hands the session
over at once; when a pod's machine dies, the other takes
over within 30 to 90 seconds.
The pods prefer control planes and different machines, but after a reboot
or a drain both may land on one machine; `kubectl rollout restart
deployment/minosd-agent -n minosd-system` spreads them again. No
PodDisruptionBudget holds them. Both pods hold the agent's credentials in
memory.

**What it reads.** From Talos: each machine's version, status, services,
etcd's own status and its configuration, from which secrets are removed
at once with Talos's own redaction. From Kubernetes: its own Secrets,
Lease and Deployment, and the Deployments and DaemonSets of `kube-system`
as tables only. In the manage mode also: every Node, every Pod in every
namespace as whole objects (environment values included, kept in memory
only), and the objects and Secrets of `kube-system` that Talos's
bootstrap manifests name.

**What leaves the cluster**, only to the pinned hub: the snapshot
(allowed values in clear, the rest as keyed digests), the comparison with
your intent as path states, never values, the machines' host names, the
reports of apply and upgrade requests (steps and paths per machine), in
the manage mode the names of pods disruption budgets hold with their
budgets and counts, the
agent's version, its certificate request and the join token. The Talos certificate, the machine
configurations and the agent's keys never leave the pod. The agent
listens on nothing and writes no file. What attach creates is listed in
[the attach inventory](attach.md).

## Switching the manage mode on and off

Only you switch it, in the cluster, with your own kubeconfig. The hub has
no right to change anything in the cluster.

```sh
minosctl manage on --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-manage-image REGISTRY/minosd-agent-manage@sha256:DIGEST
minosctl manage off --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-image REGISTRY/minosd-agent@sha256:DIGEST
```

Both print a plan and ask first (`--yes` skips the question, `--dry-run`
only prints). The console shows both images the hub hands out. Both wait
up to five minutes for the agent's rollout.

`on` creates six objects named `minosd-agent-manage`, then runs the
manage image:

| Objects | Rights |
|---|---|
| Role and RoleBinding in `minosd-system` | create Events; get and patch the agent's own Deployment |
| ClusterRole and ClusterRoleBinding | list and patch Nodes, list and evict Pods; write ClusterRoles and their bindings with `escalate` and `bind`; create and patch CRDs |
| Role and RoleBinding in `kube-system` | read and write ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets |

**These rights are close to cluster-admin**: an account that may write
ClusterRoles with `escalate` and `bind` can grant itself anything. That
the agent uses them only as this page says is held by its code, not by
the cluster.

**Taking it back.** `minosctl manage off` deletes the six objects, runs
the observe image and checks that the rights are gone. It needs no hub.
By hand it takes four commands today:

```sh
kubectl --kubeconfig FILE --context NAME -n minosd-system delete rolebinding,role \
  -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig FILE --context NAME -n kube-system delete rolebinding,role \
  -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig FILE --context NAME delete clusterrolebinding,clusterrole \
  -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig FILE --context NAME apply --server-side --field-manager=minosctl -f agent.yaml
```

Applying `agent.yaml` alone removes the write code but leaves the
cluster-wide rights bound to the agent's account. One manifest that takes
everything back is planned. Detach removes the six objects too.

## The intent

The intent is the configuration you want on the machines, written as
Talos configuration patches. It is kept in the hub; what is applied lives
in the machines.

- **Base and layers.** The base reaches every machine. Layers target a
  role, node labels or one machine. Each machine gets base, role layers,
  label layers and its own layer, in that order; a later part wins.
- **Versions.** Every save makes a numbered, read-only version. The hub
  keeps the newest 100 per cluster.
- **Validation.** The hub checks a text with Talos's own patcher and
  validation for each Talos line before a save or an apply. It is advice:
  Apply is held back where a machine finds the text invalid.
- **Comparison.** The agent compares each machine with what reaches it
  and reports per path `matches`, `differs`, `absent` or `invalid`.

**Refused as a secret:** any field Talos redacts (CA keys, tokens,
service-account and encryption keys, registry credentials) and a private
key in PEM form, or its base64, anywhere in the text.

**Your free text is stored as written.** Files, environments, manifests
and extension configuration are your text; the hub does not judge them.
Only operators and admins of the cluster read the text back.

## Apply requests

An apply request asks the agent to apply the current intent version. Two
switches must both be on: the agent in the manage mode, and the cluster's
setting `apply` at `onRequest`. The console shows both as the
**Management** slider.

1. The agent checks every machine first. If any cannot take the change,
   nothing changes.
2. Control planes go first, one at a time, then one worker alone, then the
   rest one at a time or in batches (`workersAtOnce`).
3. Each machine gets the intent patched into its running configuration
   and applied in Talos's **try** mode, which Talos reverts by itself
   after 2.5 minutes (5 when a control-plane component restarts).
4. The agent reads **health gates** until they pass three times in a row:
   the machine and its kubelet are healthy, and on control planes etcd is
   healthy and the API server answers `/readyz`. Every control plane is
   gated again before each control plane and each batch.
5. If the gates pass, the configuration is kept (no-reboot mode). If not,
   Talos rolls the try back and the rollout stops.

An apply never reboots. It may be limited to chosen machines.

**What it may change.** Every patch Talos accepts, except secrets and
the cluster's identity (CAs, tokens, `machine.type`, service-account and
encryption keys, the agent's own access, SideroLink), arguments Talos sets
itself and arguments that would cut you or the agent off. On Talos 1.13
the fields Talos changes only at boot are refused. Each changed path
carries warnings; the console shows them before Apply and the request
must acknowledge them (`acknowledgedWarnings`), or the hub answers 409.
It manages Talos 1.13 and 1.14.

| Warning | Meaning |
|---|---|
| `mayCutNetwork` | network or firewall: the machine may stop answering; the try rolls back |
| `renamesNode` | the node's name changes; a Node of the old name may stay |
| `restartsKubelet`, `restartsContainerd`, `restartsControlPlanePods` | that component restarts |
| `nextBoot`, `nextUpgrade`, `nextEtcdStart` | kept now, in effect only then |
| `notUndone` | a revert does not take it back; remove it with `talosctl` |
| `mayBlockImages` | registries: pulls may fail |
| `createdOnlyIfMissing` | a manifest Talos creates once; an existing object is not changed |
| `noEffect` | Talos ignores it after install |
| `notTriedByMinosd` | not classified; Talos accepts it, nothing more is known |

After each try the agent also opens new connections to the machine's
Talos API and kubelet; a port that stops answering fails the gates.

**Gates read Talos and Kubernetes, not workloads.** A label that moves a
workload passes them. That is why workers go one at a time by default.

**Cancel and loss.** A cancel stops the run after the current machine. The
agent calls the run off after two minutes without the hub; the hub shows
a request it has not heard of for ten minutes as `agentLost`, even if the
rollout went well. An apply does not survive a hand-over between the
agent's pods: ask again.

**Revert** makes a new intent version that takes the latest apply back.
Earlier values come back. A field only the reverted version set is
removed only when it is a scalar no machine held before; otherwise it
stays and the revert says so. Apply the new version like any other.
Deleting a line from the text removes nothing from the machines.

**Your own `talosctl` wins or loses.** Talos has no locking: a
`talosctl apply-config` during the agent's window can overwrite its
change, or be overwritten.

## Upgrades

An upgrade request moves Talos (kind `talos`) or Kubernetes (kind
`kubernetes`) to a version: control planes one at a time, one worker
alone, then the rest. Before a step on the machine the agent runs on, the
agent hands the request to its standby pod on another node, which goes on
in the same order; with no standby ready, that machine goes last. A cluster of two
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
machines with `talosctl`, never through minosd. A
machine left `installedNotRebooted` boots the new version at its next
reboot; `talosctl rollback --nodes NODE` sets it back.

**Kubernetes.** The agent moves only the image tags of the API server,
controller manager, scheduler, kube-proxy and kubelet, as `talosctl
upgrade-k8s` does, each in try mode behind the gates. Nothing reboots.
The target is the same or the next minor, never lower; on a minor step it
runs `upgrade-k8s`'s pre-checks.

- **Signatures.** Before any machine changes, every image must come from
  `registry.k8s.io` or `ghcr.io/siderolabs/kubelet` and its tag resolve to
  a digest signed by the Kubernetes release or Sidero Labs. There is no
  override: with a private registry, upgrade with `talosctl`.
- **Early rollback.** If a changed static pod crash-loops or the kubelet
  fails, the agent restores the previous configuration at once rather
  than waiting for Talos's window. Not on a single control plane's API
  server, which waits for the window. On Talos 1.13 and 1.14.0 Talos may
  refuse that restore and also end its own rollback: the machine keeps
  the failed change and the request ends `rollbackUnconfirmed`.
- **The manifests sync** ends the request: the agent applies what Talos
  renders (kube-proxy, CoreDNS, the network, their RBAC) as `talosctl
  upgrade-k8s` does. It deletes only objects with Talos's inventory mark,
  never a CRD, and sets back fields Talos owns that you changed by hand.
  If it fails, `talosctl upgrade-k8s --to VERSION` finishes it. What it
  leaves (the ConfigMap `talos-bootstrap-manifests-inventory`, the field
  manager `talos`) stays after detach as Talos's own.

**Drain.** With `drain`, each node is cordoned and drained like `kubectl
drain --ignore-daemonsets --delete-emptydir-data` without `--force`:
disruption budgets hold. Before a machine's cordon the agent reads the
budgets over its pods; if one holds, it waits up to the drain timeout with
the node untouched, then pauses the request on that machine with the pods
and budgets named (`pausedFor: drainHeld`). A drain still held at its
bound gives the node back and pauses the same way. On Continue you may
pick pods of that machine to delete: the agent deletes exactly those, by
UID, with their own grace period, and evicts the rest. Nothing is deleted
unless someone picks it, and a pick counts for that retry only: if the
drain is held again, or another agent pod takes the request over, it
pauses again and asks anew. In a batch of workers the pause comes once
every machine of the batch has ended or is held, and you may pick pods on
each held machine in one Continue. Such a pause says since when and rings
the bell once; it has no time bound. The wizard's Checks step shows the
pods budgets hold now, from the agent's last report. An agent installed by an earlier `minosctl
manage on` lacks the rights for this (run it again) and ends such a
machine `drainBlocked`. The only schedulable node
is never drained. A node cordoned before stays cordoned. When the agent
cannot prove a cordon is its own, the machine says `cordonKept` or
`nodeReplaced`: check the node and run `kubectl uncordon NODE`. A hub
running in the cluster with one replica may stay Pending behind the
cordon; upgrade its machine without a drain.

**Step mode and pause.** In step mode a request pauses after every step
(a machine, or a kubelet) and each resume runs one step. A pause on a
running request lets the current step finish. While paused nothing is
cordoned or tried, and nothing times out. Stopping is not a rollback:
upgraded machines stay upgraded. If the agent's pod changes, the next pod
takes the upgrade over.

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
back. Run the command the console shows:

```sh
minosctl manage on --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-manage-image <the image the update came from>
```

The same command updates an agent that refuses the hub's offer (an older
built-in root, an image set by `kubectl edit`, your own build).

## What a compromised hub can do

In the observe mode, nothing to the cluster. In the manage mode it can:

- change the configuration within the fields above, registry mirrors and
  the kubelet image included, and so steer what machines pull;
- upgrade Talos and add official extensions; on a machine with no readable
  schematic, an acknowledged override drops what else its image carried;
- upgrade Kubernetes by one minor, draining nodes;
- update the agent to a newer signed release.

It cannot read the cluster's secrets, add kernel arguments or an overlay,
move the agent back, run agent code the release workflow did not sign, or
switch the manage mode on.

With the cluster-wide rights it could strip attach's mark from the six
objects or add bindings of its own, which `manage off` and detach would
leave. After a compromise, delete the six by name and look for other
bindings to the agent's ServiceAccount. A strict mode, in which the agent
applies only what you signed with a key the hub never holds, is planned.

## Words you will see

| Word | Meaning |
|---|---|
| `done` | every machine confirmed or already on target |
| `failed` | ended with a reason; see each machine |
| `refused` | nothing was changed; `refusedBecause` says why |
| `agentLost` | the hub heard nothing for ten minutes; check the cluster |
| `rolledBack` | the try was not kept; the machine holds its old configuration |
| `tryPending` | the machine runs a try it does not keep; apply its own configuration with `--mode no-reboot`, or reboot it |
| `installedNotRebooted` | new Talos installed; boots at the next reboot |
| `cordonKept`, `nodeReplaced` | a node may still be cordoned |
| `rollbackUnconfirmed` | the failed image change may still be on the machine: set the image field back with `talosctl patch machineconfig` |
| `manifestsSyncFailed` | machines done; run `talosctl upgrade-k8s --to VERSION` |
