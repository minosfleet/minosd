# Attach and detach: what is added to your cluster

Attaching a cluster to a minosd hub adds a fixed set of things to it,
listed below for each Talos line with what detach removes. Nothing else is
created: no finalizers, labels or annotations on your objects, no admission
webhooks, no CRD of ours. Your `talosconfig` and `kubeconfig` keep working;
the cluster's CAs, keys and tokens are neither changed nor copied.

The observe mode creates one cluster-wide right, to list Nodes
(`minosd-agent-nodes`). The manage mode adds the ClusterRole and
ClusterRoleBinding `minosd-agent-manage` and a Role and RoleBinding of
that name in `kube-system` and in `minosd-system` (see [the manage
mode](manage.md)).

**What a Kubernetes upgrade leaves is Talos's.** In the manage mode it ends
with the sync of the bootstrap manifests, as `talosctl upgrade-k8s` does:
the objects Talos renders (kube-proxy, CoreDNS, flannel, their RBAC, the
bootstrap token's Secret, and every object of your own inline and extra
manifests, such as a Cilium installed that way) get the field manager
`talos` and the annotation `config.k8s.io/owning-inventory`, the ConfigMap
`kube-system/talos-bootstrap-manifests-inventory` is kept, and an unset
`cluster.proxy.image` is set. All of it stays after detach. The sync
deletes only objects with Talos's annotation; one without it is kept and
the request fails. `talosctl upgrade-k8s --to X` would delete it: to keep it, take
its key out of that ConfigMap, or add `--manifests-no-prune`.

## What attach is

Attach uses the stock Talos feature "Talos API access from Kubernetes":

- **One change of the Talos configuration** of every control plane
  machine: the feature on for the namespace `minosd-system` with the role
  `os:admin`, applied without a reboot.
- **The namespace `minosd-system`** with the agent, which dials out to the
  hub. Nothing dials in.
- **A record of what the feature was before**: the ConfigMap
  `minosd-attach-record` and the file `attach-record.yaml` on your machine.

Only `os:admin` can read the machine configuration. What the agent does
with it is held by its code, pinned by digest. In the manage mode the hub
can ask the agent to update itself to a newer signed release, which the
agent checks.

Supported: Talos 1.13 from 1.13.10, and 1.14. Older 1.13 releases are
refused (GHSA-rjwj-368c-f82r). Detach works on every Talos version.

## The feature before attach, and after detach

Talos 1.13 holds the feature as the field
`machine.features.kubernetesTalosAPIAccess`; Talos 1.14 as the document
`KubeTalosAPIAccessConfig`, and still reads a field kept by an upgrade.

| Before attach | Attach | After detach |
|---|---|---|
| absent | writes the form of the line | absent |
| the field, off | replaces it whole | the field as it was |
| on, letting `minosd-system` in as `os:admin` | nothing | on |
| on, not letting the agent in | refuses | - |

**Keep every `attach-record.yaml`.** Each run records only the machines it
changed, so a cluster can have several. Anyone who may update ConfigMaps in
`minosd-system` can edit the record in the cluster, so detach changes a
machine only where the record and your files agree. Otherwise it prints the
patches, keeps the record and the namespace, and exits with 1.

Detach only writes back a feature that was off; it never switches it on or
widens it. A machine changed since attach is left alone. Without a record
(attach by hand) detach leaves the Talos configuration to you.

## The attach line

```sh
sh -c "$(curl -fsSL https://github.com/minosfleet/minosd/releases/download/VERSION/attach.sh)" attach 'LINK'
```

The script fetches the hub's `minosctl`, checks it against the release's
sums and runs `minosctl attach --wizard`. The wizard claims the link for
this run, asks for your files and contexts, shows the cluster, asks for
the mode (observe with Enter; manage only when typed and confirmed), then
attaches as `--link` does. A stop leaves the link claimed: make a new one.

Reaching only the agents' address, the line takes `--ca-sha256 SUM`:
`/link-ca.pem` must match it, and minosctl then trusts only it.

## From the console: a one-time link

On the Clusters screen, **Attach cluster** asks for the cluster's Talos
version and name, adds the cluster to the hub, makes a one-time link
(valid one hour by default; 15 minutes or 24 hours on request) and shows
the attach line with the link inside. Attach needs an operator of the
whole fleet. The panel then follows six steps: link claimed, cluster
checked, your yes, Talos access on, agent connected, mode. The console
holds the link only while the panel is open.

**A link works once.** The first fetch spends it, also by a chat preview
or a scanner; later fetches get 404. Until used it is a secret. A cluster
with a bound agent gets no link.

With a link, the hub writes what is applied. `minosctl attach --link`
applies nothing that is not byte for byte what it writes itself. By hand,
read the manifest first:

1. On every control plane, unless its configuration already holds the
   field in any form (then use `minosctl attach --apply`):

   ```sh
   talosctl --talosconfig <talosconfig> -n <control plane address> \
     patch machineconfig --mode=no-reboot --patch '<the attach patch of your Talos line>'
   ```

   The API gives each line's patch (`GET /api/v1alpha1/talos-access-patches`).
2. Wait for Talos's CRD:

   ```sh
   kubectl wait --for=condition=Established --timeout=120s crd/serviceaccounts.talos.dev
   ```

3. Save, read, apply, delete (it holds the join token):

   ```sh
   curl -fsS --pinnedpubkey '<pin>' -k -o minosd-attach.yaml https://<hub>/attach/<value>
   less minosd-attach.yaml
   kubectl apply --server-side --field-manager=minosctl -f minosd-attach.yaml
   rm minosd-attach.yaml
   ```

   A curl that cannot check pins fails; use `--cacert` with the CA of the
   hub's public address. A changed pin needs a new link.

**Remove** on a cluster gives `minosctl detach --cluster-id`; run it where
`minosctl attach` ran. The record stays until you remove it: once the hub
heard that the agent detached, **Attach again** on the Attachment tab attaches the
same cluster to it; otherwise use a join token.

A record is of one Kubernetes cluster, known by its CA certificate: another
cluster's agent is refused, and its join token not spent. A cluster made anew,
or whose CA was replaced while detached, needs a new record.

## `minosctl attach`

```sh
minosctl attach --link 'https://HUB/attach/minosd_attach_...' --pin 'sha256//...' \
    --cluster-id ID --kubeconfig FILE --kube-context NAME \
    --talosconfig FILE --talos-context NAME [--yes | --dry-run]
```

It reads the cluster, prints its plan and asks; only then it fetches the
link, shows what the hub chose (address, link CA fingerprint, image) and
asks again. The image is taken only as minosd's release of minosctl's own
version (a development build of minosctl takes any release), its
signature read anonymously from the image's registry over HTTPS and
checked; for your own build, or a mirror without the signatures, compare
its digest and pass `--trust-agent-image IMAGE@sha256:...`. The console
never gives that flag. `--link -` (the console's command) asks for the link
without showing it, or reads it from a pipe; it and `--link-file` (mode
0600) keep the link out of shell history. A cluster whose
agent runs for another record is refused first, and so is one whose agent
is gone while its identity stays.

Without a link:

```sh
minosctl attach --cluster-id ID --hub-url https://HOST --hub-ca-file ca.pem \
    --join-token-file token --agent-image REGISTRY/NAME@sha256:DIGEST \
    --talos-line 1.14
```

writes into `~/.local/state/minosd/attach/ID/<UTC time>/` (or `--out DIR`)
and applies nothing:

| File | What it is |
|---|---|
| `STEPS.md` | the commands by hand |
| `talos-attach-patch.yaml`, `talos-detach-patch.yaml` | the Talos change and its removal |
| `namespace.yaml`, `agent.yaml` | the namespace and the agent |
| `manage.yaml` | with `--agent-manage-image`: the manage switch, never applied |
| `manage-off.yaml` | with `--agent-manage-image`: the way back in one `kubectl apply` ([manage](manage.md)) |

With `--kubeconfig`, `--kube-context`, `--talosconfig`, `--talos-context`
and `--apply`, `minosctl` does the steps itself and writes
`attach-record.yaml` there. It never uses a current context.

- `--cluster-id`: `cl-` and 24 hex digits, as in the console's address.
- The join token is single use, from a 0600 file, `--join-token -` (asked
  on a terminal without showing it, or read from a pipe) or
  `MINOSD_JOIN_TOKEN`, and never printed. Its form is checked before
  anything in the cluster changes, and again by the agent.
- `minosctl link-ca --out ca.pem` saves the hub's CA; compare its
  fingerprint with its log line "a new link CA was created" (first
  start) or "the link CA was loaded" (`info`).
- Images are pinned by digest: `ghcr.io/minosfleet/minosd-agent` and
  `ghcr.io/minosfleet/minosd-agent-manage`. With `--apply`, the
  `--agent-image` is checked as a link's image is (not in a dry run); for
  your own build, name it with `--trust-agent-image`.
- It asks `Apply these changes? [y/N]`; `--yes` skips, `--dry-run`
  changes nothing.
- The machine configuration stays on your machine; only the feature is
  kept.

It refuses, before any change, a cluster it cannot attach safely:
unsupported Talos, files of two clusters, a feature form it cannot record,
a foreign `minosd-system`, a deleted `serviceaccounts.talos.dev` CRD, or a
binding that lets the agent create Secrets or Leases. Over the manage mode,
run `minosctl manage off` first. Exit codes: 0 attached, 1 failed, 2 wrong
usage.

To limit the agent's connections out, add your own NetworkPolicy in
`minosd-system`; it needs the hub, the API server, Talos (`talos.default`,
port 50000 of the API servers), DNS and, in the manage mode, the
registries it checks signatures at.

## What is created in the cluster

The lists are generated from the code; a test fails when they differ.
Each list gives the Talos change, the objects detach removes, and what Talos leaves.

## The inventory, Talos 1.13

<!-- inventory of Talos 1.13: generated from internal/attach/inventory.go, checked by its test -->

**The Talos configuration (Talos 1.13).** One change: the field `machine.features.kubernetesTalosAPIAccess` (enabled, role `os:admin`, namespace `minosd-system`) in the configuration of every control plane machine, applied without a reboot. A field `machine.features.kubernetesTalosAPIAccess` that is there and switched off is replaced, not merged into; a feature that is on already and lets the agent in is not changed at all. `minosctl attach --apply` records what it found, per machine, in the ConfigMap `minosd-system/minosd-attach-record` before it changes a machine. Detach: `minosctl detach`, given `--record-file` once for every `attach-record.yaml` that `attach --apply` wrote on your machine, puts every machine back to exactly what the record says, where the record in the cluster and those files say the same: the form attach wrote is removed, and a field that was there before is written back as it was (an empty field, `enabled: false`, its lists), in one apply of the whole configuration through the Talos API without a reboot. A machine that is no longer as attach left it is not changed. Without the files, or where they and the record differ, no machine is changed and the patch is printed. Without a record (attach by hand) detach does not change the Talos configuration: it never switches off a feature it cannot prove it switched on, and prints the patch to apply by hand. An upgrade to Talos 1.14 keeps the field; detach finds it there.

**Kubernetes objects, removed by detach.**

| Object | Created by | What it is for |
|---|---|---|
| `Namespace minosd-system` | attach | holds everything else attach creates; enforces the Pod Security Standard "restricted" |
| `Deployment.apps minosd-system/minosd-agent` | attach | the agent: two pods, non-root, read-only root filesystem, no capabilities; the one that holds the agent's Lease reports and the other stands by. Rolling update, the new pod before an old one goes; the two placed on different machines and on control planes first when the scheduler can (preferences, read only when a pod is placed: nothing spreads them again later); both modes tolerate a control plane's taint `node-role.kubernetes.io/control-plane`. No PodDisruptionBudget. In the manage mode `manage.yaml` writes it again with the manage image and `--mode=manage`, and the agent may change the image of its own container, and nothing else of it, to the hub's manage image of the same repository, pinned by digest, when the owner asks through the hub, and only to a release of the manage agent newer than its own, by a signature the agent checks itself. In the manage mode its pod also tolerates a cordoned node (`node.kubernetes.io/unschedulable`, `NoSchedule`, as a DaemonSet pod does), so that after the upgrade of the machine it runs on, which goes last with its node cordoned when no standby pod is ready, it can come back to that machine and the request is finished; the observe Deployment tolerates no cordon. Its argument `--config-import=allowed` lets the agent, in either mode, read each machine's configuration when an operator asks the hub for a config import, and send it after Talos's own redaction, with the values Talos redacts and the cluster's identity left out; `--config-import=forbidden` stops it: `minosctl attach --config-import=forbidden` writes it, or you write it there yourself; `minosctl attach` again and a switch of the mode keep the setting the Deployment has, and write it into the files of the attach directory; `kubectl apply` of an attach link writes the one the hub last heard from the agent. The agent refuses a machine whose configuration holds a private key, or a value Talos redacts also written where Talos does not redact it, within the limits the documentation states |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which the owner applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which the owner applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent create Events in this namespace, its record of each step of an apply on a machine and of an agent update, and get and patch its own Deployment, by its name: the rule covers the whole Deployment, and the agent's code changes only the image of its container, to the hub's manage image, a signed release newer than its own; nothing else |
| `NetworkPolicy.networking.k8s.io minosd-system/minosd-agent` | attach | allows no connection into the agent's pod: its list of rules is written out empty, and attach reads it back. It does not limit connections out |
| `ServiceAccount.talos.dev minosd-system/minosd-agent-talos-secrets` | attach | asks Talos for a Talos API certificate with the role `os:admin` |
| `Secret minosd-system/minosd-agent-talos-secrets` | Talos | the Talos API certificate and key of the agent, issued for six hours and renewed by Talos; goes when the object above is deleted |
| `Secret minosd-system/minosd-agent-link` | attach | for the agent's own key and its certificate for the hub. Attach creates it empty; the agent's account may read and update it, by its name, and has no right to create or delete it |
| `Secret minosd-system/minosd-agent-digest-key` | attach | the digest key of the cluster. Attach creates it empty; the agent fills it once with the key under which it digests every value it does not send in clear. The key never leaves the cluster |
| `Secret minosd-system/minosd-agent-join-token` | attach | the join token, created from the owner's file; single use |
| `Lease.coordination.k8s.io minosd-system/minosd-agent` | attach | makes sure one agent pod works at a time. Attach creates it held by nobody; the agent's account may read and update it, by its name, and has no right to create or delete it |
| `ConfigMap minosd-system/minosd-agent-hub` | attach | the hub's CA certificate, the only authority the agent trusts for the hub |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent-digest-key` | attach | gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent-digest-key` | attach | lets the agent read and fill the digest key Secret, by its name, and nothing else |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent` | attach | gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent` | attach | lets the agent's account read and update the Secret for its key for the hub and its Lease, by their names, and read its own Deployment, by its name, to say goodbye to the hub when the Deployment is being deleted; nothing else: no create, no list, no delete |
| `ServiceAccount minosd-system/minosd-agent` | attach | the Kubernetes identity of the agent |
| `ConfigMap minosd-system/minosd-attach-record` | attach | the record of `minosctl attach --apply`: the form in which the configuration of every control plane machine held the Talos feature before attach. Detach puts each machine back to it, then removes it; it stays, with the namespace, while a machine could not be put back. It holds no key, certificate or token |
| `ReplicaSet.apps minosd-system/minosd-agent-*` | Kubernetes | made for the Deployment, as `minosd-agent-<hash>`. Detach knows it by that generated name together with the labels attach's Deployment gives the agent's pods and `pod-template-hash` equal to the hash in the name. It deletes it after the Deployment and waits until it is gone, also when nothing owns it any more. Any other ReplicaSet whose name begins with `minosd-agent-` is not attach's and is left |
| `Pod minosd-system/minosd-agent-*` | Kubernetes | the agent's pods (two; three for a moment during a rollout), made for the Deployment, as `minosd-agent-<hash>-<5 characters>`. Detach knows them as it knows the ReplicaSet, deletes them after the Deployment and waits until they are gone, also when nothing owns them any more. Any other pod whose name begins with `minosd-agent-` is not attach's and is left |
| `ConfigMap minosd-system/kube-root-ca.crt` | Kubernetes | made in every namespace; goes with the namespace |
| `ServiceAccount minosd-system/default` | Kubernetes | made in every namespace; goes with the namespace |
| `Event minosd-system/*` | Kubernetes | records about the objects above, and in the manage mode the agent's record of each step of an apply on a machine (its reason is the state, its message the machine, the state and the reason) and of each agent update (its message the image before and after); expire after the cluster's time to live for Events, an hour by default, and go with the namespace |
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | gives the Role `minosd-agent-components` in `kube-system` to the agent's service account. Not in the namespace: it does not go with it, and detach deletes it by its name |
| `ClusterRoleBinding.rbac.authorization.k8s.io minosd-agent-nodes` | attach | gives the ClusterRole `minosd-agent-nodes` to the agent's service account. It belongs to no namespace: detach deletes it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | lets the agent list the Deployments and DaemonSets of `kube-system`, and nothing else: no get, no watch, no other kind or namespace. The agent asks only for their Table form without the objects (name, ready, desired, images), so no pod template and no environment value reaches it; that is the agent's request, not a bound of the cluster: whoever holds the agent's ServiceAccount token can list them whole, environment values included. Not in the namespace: detach deletes it by its name |
| `ClusterRole.rbac.authorization.k8s.io minosd-agent-nodes` | attach | lets the agent list Nodes, and nothing else: no get, no watch, no other kind. The agent lists them where Talos discovery does not name every machine, and keeps of each Node its name and internal addresses, to reach its Talos API; nothing of a Node leaves but what the agent sends of every machine. It belongs to no namespace: detach deletes it by its name |
| `ClusterRoleBinding.rbac.authorization.k8s.io minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the ClusterRole below to the agent's service account. It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the Role below to the agent's service account. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |
| `ClusterRole.rbac.authorization.k8s.io minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent list and patch Nodes, list Pods in every namespace, and create evictions of Pods, so that an upgrade request with a drain can cordon a machine's node (`spec.unschedulable`), evict its pods through the Eviction API, which every PodDisruptionBudget holds, and uncordon it. The rule covers every field of every Node; the agent's code changes only `spec.unschedulable`, of the node of the machine it upgrades, and evicts no DaemonSet pod, no mirror pod and not itself. The list of Pods reads whole pod objects, their environment values included, into the agent's memory; nothing of them leaves it. The same right, on its own namespace and matched on its own pod's name and UID, gives the agent the image of its own pod, which it says to the hub, and lists the agent's pods to find a standby that is ready on another node before a step on its own machine. It lets the agent list PodDisruptionBudgets in every namespace and delete Pods: with each report, the names and UIDs of the pods budgets hold now, with the budgets, their counts and the pods' controllers, leave the cluster (nothing else of a pod or a budget), so that the hub can say before an upgrade where a drain would pause; it lets the agent list PersistentVolumes and PersistentVolumeClaims in every namespace, which reads whole objects into the agent's memory, so that with each report the names and UIDs of the pods whose claim is bound to a volume only their node can mount leave the cluster, with the claim's name and the pods' controllers (nothing else of a volume, a claim or a pod), and the hub can say before an upgrade which pods a drain could not move; when budgets hold a drain, the request pauses on that machine with the pods named, and the agent deletes, with its own grace period, only a pod picked by its UID, during the wait or in the resume (by an operator, or a token of that role), on that machine's node; no pod is deleted otherwise. It also lets the agent get, list, create, patch and delete ClusterRoles and ClusterRoleBindings, get, list, create and patch CustomResourceDefinitions (no delete), escalate and bind ClusterRoles, get the namespace `kube-system` alone, and list the objects of API versions a minor step removes, so that a Kubernetes upgrade request ends with the sync of the bootstrap manifests as `talosctl upgrade-k8s` does ([ADR-0115](adr/0115-kubernetes-manifests-sync.md)); the owner's inline and extra manifests are among them and may be of any kind, so it lets the agent get, list, create, patch and delete every object of every namespace, Secrets included, and escalate and bind Roles; the agent's code applies only what Talos renders and deletes no CustomResourceDefinition and no Namespace. **These rights have the reach of cluster-admin.** It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent get, create, patch and delete ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets of `kube-system`, list ServiceAccounts, Services, Deployments, DaemonSets and ReplicaSets there, and update Talos's inventory ConfigMap `talos-bootstrap-manifests-inventory` alone, so that the sync of the bootstrap manifests applies what Talos renders there and deletes what Talos no longer renders. It may read every Secret of `kube-system` by its name; the agent's code reads none but those Talos renders or its inventory names. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |

**Created by Talos when the feature is on, or left by a Kubernetes upgrade as `talosctl upgrade-k8s` leaves it; stays after detach.**

| What stays | What it is |
|---|---|
| CustomResourceDefinition `serviceaccounts.talos.dev` | the kind of the Talos ServiceAccount |
| APIService `v1alpha1.talos.dev` | registered by the API server itself for that kind |
| Service `default/talos` | the address of the Talos API inside the cluster |
| EndpointSlices of the Service `default/talos` (seen: `default/talos-ipv4`) | the control plane machines behind that Service |
| IPAddress of the Service `default/talos` | the cluster address Kubernetes allocated for it |
| key `_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition` in ConfigMap `kube-system/talos-bootstrap-manifests-inventory` | Talos's own record that it created the kind; the ConfigMap is Talos's |
| bootstrap manifests, your inline and extra ones included: annotation `config.k8s.io/owning-inventory`, inventory entries, field manager `talos` | left by a Kubernetes upgrade in the manage mode, as `talosctl upgrade-k8s` leaves them, so that its next run takes the objects as its own |
| the stored configuration file of each control plane machine, rewritten | any change through the Talos API rewrites the file: its comments are gone, and empty lists may be added or dropped. The configuration itself is the same as before attach |

**Left by a stopped upgrade, in the manage mode only; stays after detach.** A node's cordon (`spec.unschedulable`), when an upgrade request with a drain stopped and the node could not be uncordoned (the agent's log says so), when the cordon's answer was not heard (`cordonFailed`, and the agent's log says so; where the agent's session ended first the step says `cordoning`: a takeover does not know who cordoned it, and leaves it), when the agent lost its rights during the drain (`minosctl manage off`), or when a run lost its session or Lease and no later session took the request over (the request then ends `agentLost`). After a Talos upgrade, the node of a machine whose reboot Talos did not refuse stays cordoned when the machine did not end done (`rolledBackByTalos`, `rebootNotSeen`, `machineNotBack`, `versionUnexpected`, `gatesFailed`, or a request stopped after the reboot): what it booted is not known to be healthy, and the agent's log says so with the command. After an upgrade request of kind kubernetes, the node of a machine whose kubelet was tried stays cordoned when the machine did not end done (`tryRolledBack`, `rolledBackEarly`, `rollbackUnconfirmed`, `rollbackNotSeen`, or a request stopped after the try): the kubelet is not known to be healthy, and the agent's log says so with the command. A node an agent of an earlier release cordoned in a run that an agent of this release took over also stays cordoned, whatever the request's end: the step says `cordonKept` when the machine went on, otherwise only the agent's log says so. A node cordoned before the request stays cordoned by design. Detach does not uncordon nodes: `kubectl uncordon NODE` does. And the new version on a machine's other boot slot, when the request stopped after its install and before its reboot (`installedNotRebooted`): the installer made that slot the one to boot, so the machine boots the new version at its next reboot, whoever reboots it. To stay on the version it runs, `talosctl rollback --nodes NODE` sets the running slot back as the one to boot and reboots the machine at once (Talos's rollback flips the boot default, with GRUB and systemd-boot alike: read in the source of Talos 1.13.12 and 1.14.6), with no cordon, no drain and no etcd check: on a control plane, pick the moment and drain it yourself first; or upgrade it with `talosctl upgrade` to the version you want.

<!-- end of the inventory of Talos 1.13 -->

## The inventory, Talos 1.14

<!-- inventory of Talos 1.14: generated from internal/attach/inventory.go, checked by its test -->

**The Talos configuration (Talos 1.14).** One change: the document `KubeTalosAPIAccessConfig` (role `os:admin`, namespace `minosd-system`) in the configuration of every control plane machine, applied without a reboot. A field `machine.features.kubernetesTalosAPIAccess` that is there and switched off is replaced, not merged into; a feature that is on already and lets the agent in is not changed at all. `minosctl attach --apply` records what it found, per machine, in the ConfigMap `minosd-system/minosd-attach-record` before it changes a machine. Detach: `minosctl detach`, given `--record-file` once for every `attach-record.yaml` that `attach --apply` wrote on your machine, puts every machine back to exactly what the record says, where the record in the cluster and those files say the same: the form attach wrote is removed, and a field that was there before is written back as it was (an empty field, `enabled: false`, its lists), in one apply of the whole configuration through the Talos API without a reboot. A machine that is no longer as attach left it is not changed. Without the files, or where they and the record differ, no machine is changed and the patch is printed. Without a record (attach by hand) detach does not change the Talos configuration: it never switches off a feature it cannot prove it switched on, and prints the patch to apply by hand. On a cluster that was attached on Talos 1.13 and upgraded since, the change is still the field of Talos 1.13, and that is what detach removes.

**Kubernetes objects, removed by detach.**

| Object | Created by | What it is for |
|---|---|---|
| `Namespace minosd-system` | attach | holds everything else attach creates; enforces the Pod Security Standard "restricted" |
| `Deployment.apps minosd-system/minosd-agent` | attach | the agent: two pods, non-root, read-only root filesystem, no capabilities; the one that holds the agent's Lease reports and the other stands by. Rolling update, the new pod before an old one goes; the two placed on different machines and on control planes first when the scheduler can (preferences, read only when a pod is placed: nothing spreads them again later); both modes tolerate a control plane's taint `node-role.kubernetes.io/control-plane`. No PodDisruptionBudget. In the manage mode `manage.yaml` writes it again with the manage image and `--mode=manage`, and the agent may change the image of its own container, and nothing else of it, to the hub's manage image of the same repository, pinned by digest, when the owner asks through the hub, and only to a release of the manage agent newer than its own, by a signature the agent checks itself. In the manage mode its pod also tolerates a cordoned node (`node.kubernetes.io/unschedulable`, `NoSchedule`, as a DaemonSet pod does), so that after the upgrade of the machine it runs on, which goes last with its node cordoned when no standby pod is ready, it can come back to that machine and the request is finished; the observe Deployment tolerates no cordon. Its argument `--config-import=allowed` lets the agent, in either mode, read each machine's configuration when an operator asks the hub for a config import, and send it after Talos's own redaction, with the values Talos redacts and the cluster's identity left out; `--config-import=forbidden` stops it: `minosctl attach --config-import=forbidden` writes it, or you write it there yourself; `minosctl attach` again and a switch of the mode keep the setting the Deployment has, and write it into the files of the attach directory; `kubectl apply` of an attach link writes the one the hub last heard from the agent. The agent refuses a machine whose configuration holds a private key, or a value Talos redacts also written where Talos does not redact it, within the limits the documentation states |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which the owner applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which the owner applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent create Events in this namespace, its record of each step of an apply on a machine and of an agent update, and get and patch its own Deployment, by its name: the rule covers the whole Deployment, and the agent's code changes only the image of its container, to the hub's manage image, a signed release newer than its own; nothing else |
| `NetworkPolicy.networking.k8s.io minosd-system/minosd-agent` | attach | allows no connection into the agent's pod: its list of rules is written out empty, and attach reads it back. It does not limit connections out |
| `ServiceAccount.talos.dev minosd-system/minosd-agent-talos-secrets` | attach | asks Talos for a Talos API certificate with the role `os:admin` |
| `Secret minosd-system/minosd-agent-talos-secrets` | Talos | the Talos API certificate and key of the agent, issued for six hours and renewed by Talos; goes when the object above is deleted |
| `Secret minosd-system/minosd-agent-link` | attach | for the agent's own key and its certificate for the hub. Attach creates it empty; the agent's account may read and update it, by its name, and has no right to create or delete it |
| `Secret minosd-system/minosd-agent-digest-key` | attach | the digest key of the cluster. Attach creates it empty; the agent fills it once with the key under which it digests every value it does not send in clear. The key never leaves the cluster |
| `Secret minosd-system/minosd-agent-join-token` | attach | the join token, created from the owner's file; single use |
| `Lease.coordination.k8s.io minosd-system/minosd-agent` | attach | makes sure one agent pod works at a time. Attach creates it held by nobody; the agent's account may read and update it, by its name, and has no right to create or delete it |
| `ConfigMap minosd-system/minosd-agent-hub` | attach | the hub's CA certificate, the only authority the agent trusts for the hub |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent-digest-key` | attach | gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent-digest-key` | attach | lets the agent read and fill the digest key Secret, by its name, and nothing else |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent` | attach | gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent` | attach | lets the agent's account read and update the Secret for its key for the hub and its Lease, by their names, and read its own Deployment, by its name, to say goodbye to the hub when the Deployment is being deleted; nothing else: no create, no list, no delete |
| `ServiceAccount minosd-system/minosd-agent` | attach | the Kubernetes identity of the agent |
| `ConfigMap minosd-system/minosd-attach-record` | attach | the record of `minosctl attach --apply`: the form in which the configuration of every control plane machine held the Talos feature before attach. Detach puts each machine back to it, then removes it; it stays, with the namespace, while a machine could not be put back. It holds no key, certificate or token |
| `ReplicaSet.apps minosd-system/minosd-agent-*` | Kubernetes | made for the Deployment, as `minosd-agent-<hash>`. Detach knows it by that generated name together with the labels attach's Deployment gives the agent's pods and `pod-template-hash` equal to the hash in the name. It deletes it after the Deployment and waits until it is gone, also when nothing owns it any more. Any other ReplicaSet whose name begins with `minosd-agent-` is not attach's and is left |
| `Pod minosd-system/minosd-agent-*` | Kubernetes | the agent's pods (two; three for a moment during a rollout), made for the Deployment, as `minosd-agent-<hash>-<5 characters>`. Detach knows them as it knows the ReplicaSet, deletes them after the Deployment and waits until they are gone, also when nothing owns them any more. Any other pod whose name begins with `minosd-agent-` is not attach's and is left |
| `ConfigMap minosd-system/kube-root-ca.crt` | Kubernetes | made in every namespace; goes with the namespace |
| `ServiceAccount minosd-system/default` | Kubernetes | made in every namespace; goes with the namespace |
| `Event minosd-system/*` | Kubernetes | records about the objects above, and in the manage mode the agent's record of each step of an apply on a machine (its reason is the state, its message the machine, the state and the reason) and of each agent update (its message the image before and after); expire after the cluster's time to live for Events, an hour by default, and go with the namespace |
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | gives the Role `minosd-agent-components` in `kube-system` to the agent's service account. Not in the namespace: it does not go with it, and detach deletes it by its name |
| `ClusterRoleBinding.rbac.authorization.k8s.io minosd-agent-nodes` | attach | gives the ClusterRole `minosd-agent-nodes` to the agent's service account. It belongs to no namespace: detach deletes it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | lets the agent list the Deployments and DaemonSets of `kube-system`, and nothing else: no get, no watch, no other kind or namespace. The agent asks only for their Table form without the objects (name, ready, desired, images), so no pod template and no environment value reaches it; that is the agent's request, not a bound of the cluster: whoever holds the agent's ServiceAccount token can list them whole, environment values included. Not in the namespace: detach deletes it by its name |
| `ClusterRole.rbac.authorization.k8s.io minosd-agent-nodes` | attach | lets the agent list Nodes, and nothing else: no get, no watch, no other kind. The agent lists them where Talos discovery does not name every machine, and keeps of each Node its name and internal addresses, to reach its Talos API; nothing of a Node leaves but what the agent sends of every machine. It belongs to no namespace: detach deletes it by its name |
| `ClusterRoleBinding.rbac.authorization.k8s.io minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the ClusterRole below to the agent's service account. It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the Role below to the agent's service account. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |
| `ClusterRole.rbac.authorization.k8s.io minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent list and patch Nodes, list Pods in every namespace, and create evictions of Pods, so that an upgrade request with a drain can cordon a machine's node (`spec.unschedulable`), evict its pods through the Eviction API, which every PodDisruptionBudget holds, and uncordon it. The rule covers every field of every Node; the agent's code changes only `spec.unschedulable`, of the node of the machine it upgrades, and evicts no DaemonSet pod, no mirror pod and not itself. The list of Pods reads whole pod objects, their environment values included, into the agent's memory; nothing of them leaves it. The same right, on its own namespace and matched on its own pod's name and UID, gives the agent the image of its own pod, which it says to the hub, and lists the agent's pods to find a standby that is ready on another node before a step on its own machine. It lets the agent list PodDisruptionBudgets in every namespace and delete Pods: with each report, the names and UIDs of the pods budgets hold now, with the budgets, their counts and the pods' controllers, leave the cluster (nothing else of a pod or a budget), so that the hub can say before an upgrade where a drain would pause; it lets the agent list PersistentVolumes and PersistentVolumeClaims in every namespace, which reads whole objects into the agent's memory, so that with each report the names and UIDs of the pods whose claim is bound to a volume only their node can mount leave the cluster, with the claim's name and the pods' controllers (nothing else of a volume, a claim or a pod), and the hub can say before an upgrade which pods a drain could not move; when budgets hold a drain, the request pauses on that machine with the pods named, and the agent deletes, with its own grace period, only a pod picked by its UID, during the wait or in the resume (by an operator, or a token of that role), on that machine's node; no pod is deleted otherwise. It also lets the agent get, list, create, patch and delete ClusterRoles and ClusterRoleBindings, get, list, create and patch CustomResourceDefinitions (no delete), escalate and bind ClusterRoles, get the namespace `kube-system` alone, and list the objects of API versions a minor step removes, so that a Kubernetes upgrade request ends with the sync of the bootstrap manifests as `talosctl upgrade-k8s` does ([ADR-0115](adr/0115-kubernetes-manifests-sync.md)); the owner's inline and extra manifests are among them and may be of any kind, so it lets the agent get, list, create, patch and delete every object of every namespace, Secrets included, and escalate and bind Roles; the agent's code applies only what Talos renders and deletes no CustomResourceDefinition and no Namespace. **These rights have the reach of cluster-admin.** It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent get, create, patch and delete ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets of `kube-system`, list ServiceAccounts, Services, Deployments, DaemonSets and ReplicaSets there, and update Talos's inventory ConfigMap `talos-bootstrap-manifests-inventory` alone, so that the sync of the bootstrap manifests applies what Talos renders there and deletes what Talos no longer renders. It may read every Secret of `kube-system` by its name; the agent's code reads none but those Talos renders or its inventory names. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |

**Created by Talos when the feature is on, or left by a Kubernetes upgrade as `talosctl upgrade-k8s` leaves it; stays after detach.**

| What stays | What it is |
|---|---|
| CustomResourceDefinition `serviceaccounts.talos.dev` | the kind of the Talos ServiceAccount |
| APIService `v1alpha1.talos.dev` | registered by the API server itself for that kind |
| Service `default/talos` | the address of the Talos API inside the cluster |
| EndpointSlices of the Service `default/talos` (seen: `default/talos-ipv4`) | the control plane machines behind that Service |
| IPAddress of the Service `default/talos` | the cluster address Kubernetes allocated for it |
| key `_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition` in ConfigMap `kube-system/talos-bootstrap-manifests-inventory` | Talos's own record that it created the kind; the ConfigMap is Talos's |
| bootstrap manifests, your inline and extra ones included: annotation `config.k8s.io/owning-inventory`, inventory entries, field manager `talos` | left by a Kubernetes upgrade in the manage mode, as `talosctl upgrade-k8s` leaves them, so that its next run takes the objects as its own |
| the stored configuration file of each control plane machine, rewritten | any change through the Talos API rewrites the file: its comments are gone, and empty lists may be added or dropped. The configuration itself is the same as before attach |

**Left by a stopped upgrade, in the manage mode only; stays after detach.** A node's cordon (`spec.unschedulable`), when an upgrade request with a drain stopped and the node could not be uncordoned (the agent's log says so), when the cordon's answer was not heard (`cordonFailed`, and the agent's log says so; where the agent's session ended first the step says `cordoning`: a takeover does not know who cordoned it, and leaves it), when the agent lost its rights during the drain (`minosctl manage off`), or when a run lost its session or Lease and no later session took the request over (the request then ends `agentLost`). After a Talos upgrade, the node of a machine whose reboot Talos did not refuse stays cordoned when the machine did not end done (`rolledBackByTalos`, `rebootNotSeen`, `machineNotBack`, `versionUnexpected`, `gatesFailed`, or a request stopped after the reboot): what it booted is not known to be healthy, and the agent's log says so with the command. After an upgrade request of kind kubernetes, the node of a machine whose kubelet was tried stays cordoned when the machine did not end done (`tryRolledBack`, `rolledBackEarly`, `rollbackUnconfirmed`, `rollbackNotSeen`, or a request stopped after the try): the kubelet is not known to be healthy, and the agent's log says so with the command. A node an agent of an earlier release cordoned in a run that an agent of this release took over also stays cordoned, whatever the request's end: the step says `cordonKept` when the machine went on, otherwise only the agent's log says so. A node cordoned before the request stays cordoned by design. Detach does not uncordon nodes: `kubectl uncordon NODE` does. And the new version on a machine's other boot slot, when the request stopped after its install and before its reboot (`installedNotRebooted`): the installer made that slot the one to boot, so the machine boots the new version at its next reboot, whoever reboots it. To stay on the version it runs, `talosctl rollback --nodes NODE` sets the running slot back as the one to boot and reboots the machine at once (Talos's rollback flips the boot default, with GRUB and systemd-boot alike: read in the source of Talos 1.13.12 and 1.14.6), with no cordon, no drain and no etcd check: on a control plane, pick the moment and drain it yourself first; or upgrade it with `talosctl upgrade` to the version you want.

<!-- end of the inventory of Talos 1.14 -->

## What stays, and why

Talos creates a few objects for the feature and never removes them; they
are the last table of each inventory. **Do not delete the CRD
`serviceaccounts.talos.dev` by hand**: Talos keeps a key for it and will
not create it again, and the feature stops working. To repair, remove the
key:

```sh
kubectl --kubeconfig FILE --context NAME --namespace kube-system \
    patch configmap talos-bootstrap-manifests-inventory --type=json \
    -p '[{"op":"remove","path":"/data/_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition"}]'
```

Detach cannot undo two things:

- Any Talos API change rewrites the stored configuration file and drops its
  comments. The parsed configuration is as before.
- A copy of the agent's Talos certificate works for up to six hours, also
  after detach, and can mint longer-lived credentials. Treat a copy as a
  compromise: rotate the Talos and Kubernetes CAs.

## What leaves the cluster

The agent sends a snapshot: versions, health, settings. A value not safe
by type leaves only as a digest under a key that never leaves the cluster.
The CAs, keys, tokens and the agent's certificate never leave; the SHA-256 of
the Kubernetes CA certificate, which is public, does. The machine
configuration leaves only in a config import an operator asks for, after
Talos's own redaction, unless you forbid imports. See [the agent](manage.md).

## The manage mode's rights

The manage mode lets the agent drain nodes and sync the bootstrap
manifests, your own inline and extra ones included. **Its rights have
the reach of cluster-admin**: it may read and change every object of the
cluster, Secrets included.

```sh
minosctl manage on  --cluster-id ID --kubeconfig FILE --kube-context NAME \
    --agent-manage-image IMAGE@sha256:DIGEST [--yes | --dry-run]
minosctl manage off --cluster-id ID --kubeconfig FILE --kube-context NAME \
    --agent-image IMAGE@sha256:DIGEST [--yes | --dry-run]
```

Applying `agent.yaml` alone leaves those rights bound. By hand, without
minosd: `manage-off.yaml` in one command ([manage](manage.md)), or, without
that file:

```sh
kubectl --kubeconfig <kubeconfig> --context <context> \
  -n minosd-system delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig <kubeconfig> --context <context> \
  -n kube-system delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig <kubeconfig> --context <context> \
  delete clusterrolebinding,clusterrole -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig <kubeconfig> --context <context> \
  apply --server-side --field-manager=minosctl -f agent.yaml
```

## `minosctl detach`

```sh
minosctl detach --dry-run --kubeconfig FILE --kube-context NAME --talosconfig FILE --talos-context NAME --cluster-id ID
```

shows the plan; without `--dry-run` it asks, then acts. It needs no hub.

- `--cluster-id` takes the record files of `~/.local/state/minosd/attach/ID/`.
  Otherwise give each with `--record-file`.
- It removes only the inventory, by name and attach's label (the agent's
  Secrets and Lease by name alone); anything else in `minosd-system` is
  listed and left.
- The agent goes first: its Deployment, then its ReplicaSets and pods,
  waited for, so no agent runs while its rights go. In one run detach
  deletes at most 32 ReplicaSets and pods of the agent; if something keeps
  making them, it says so, takes the agent's rights away and exits 1.
- The agent goes first, the namespace last. Finalizers on inventory
  objects are removed.
- What does not go is listed with `kubectl` commands, and detach exits
  with 1. Run it again.
- A pod on a node that does not answer stays. Forcing its delete may leave
  it running with its certificate for up to six hours.

## Detach by hand

```sh
kubectl --kubeconfig FILE --context NAME --namespace minosd-system \
    delete deployment minosd-agent --wait
kubectl --kubeconfig FILE --context NAME \
    delete clusterrolebinding,clusterrole -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig FILE --context NAME --namespace kube-system \
    delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig FILE --context NAME delete namespace minosd-system --ignore-not-found
kubectl --kubeconfig FILE --context NAME --namespace kube-system \
    delete rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io minosd-agent-components \
    --ignore-not-found
kubectl --kubeconfig FILE --context NAME \
    delete clusterrolebindings.v1.rbac.authorization.k8s.io,clusterroles.v1.rbac.authorization.k8s.io minosd-agent-nodes \
    --ignore-not-found
talosctl --talosconfig FILE -n EVERY-CONTROL-PLANE-ADDRESS \
    patch machineconfig --patch @talos-detach-patch.yaml --mode=no-reboot
```

This needs no hub. Delete the Deployment first so the agent reports it detached.
Deleting the namespace also deletes the attach record and anything of
your own in it. Use a `talosctl` of the cluster's Talos line or newer, and
patch every control plane.
Skip the patch if the feature was on before attach or something else uses
it. The patch for a cluster attached on Talos 1.13 (also after an upgrade):

```yaml
machine:
  features:
    kubernetesTalosAPIAccess:
      $patch: delete
```

and on Talos 1.14:

```yaml
apiVersion: v1alpha1
kind: KubeTalosAPIAccessConfig
$patch: delete
```

Write back a field of your own from before attach as `attach-record.yaml`
says. A cordoned node stays cordoned: `kubectl uncordon NODE`.

**If the namespace does not go**, run the `talosctl` command anyway; then
find the finalizers:

```sh
kubectl --kubeconfig FILE --context NAME --namespace minosd-system \
    get secrets,leases.coordination.k8s.io,configmaps,deployments.apps,pods \
    -o custom-columns=KIND:.kind,NAME:.metadata.name,DELETED:.metadata.deletionTimestamp,FINALIZERS:.metadata.finalizers
kubectl --kubeconfig FILE --context NAME --namespace minosd-system \
    patch secret minosd-agent-link --type=merge -p '{"metadata":{"finalizers":null}}'
```

Do not strip finalizers from the agent's Deployment or ReplicaSet: the pod
would keep running.

## Limits

- The cluster bounds the agent's account; only its code bounds its
  `os:admin` Talos certificate.
- The agent's account can rewrite or remove its two Secrets and its Lease;
  apply `agent.yaml` again.
- Attach by hand writes no record; detach then leaves Talos to you.
- Detach changes a machine only with the `attach-record.yaml` that names
  it.
- Record files match by machine names only.
- Do not install the hub into `minosd-system`.
- Your own configuration applied while attached removes attach's change.
- A feature left on after detach lets anyone who creates `minosd-system`
  get `os:admin`.
- The NetworkPolicy needs a plugin that enforces it, and blocks only
  incoming connections.
- The agent's resource requests and limits are not measured.
- The agents' address serves the attach only where the API and the agent
  link run in one process (role `all`).
