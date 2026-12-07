# Attach and detach: what is added to your cluster

Attaching a cluster to a minosd hub adds a fixed set of things to it. This
page is the whole list, for each supported Talos line, with what becomes of
each on detach. Nothing outside the list is created: no finalizers, labels
or annotations on your own objects, no admission webhooks, and no
CustomResourceDefinition of ours. Attach creates no cluster-wide role; the
manage mode, when you switch it on, creates exactly two objects of no
namespace, the ClusterRole and ClusterRoleBinding `minosd-agent-manage`,
and a Role and RoleBinding of that name in `kube-system`, which `minosctl
manage off` and detach delete.

A Kubernetes upgrade request in the manage mode ends with the sync of the
bootstrap manifests, as `talosctl upgrade-k8s` does, and what it does is
Talos's, not the attach's: it takes over objects that have the names of
the objects Talos renders (kube-proxy, CoreDNS, flannel, their RBAC, the
bootstrap token's Secret), setting the fields Talos sets with Talos's
field manager `talos` and Talos's inventory annotation
`config.k8s.io/owning-inventory`, and keeps the ConfigMap
`kube-system/talos-bootstrap-manifests-inventory`. Where the
configuration left kube-proxy's image unset, it is now set
(`cluster.proxy.image`). All of this stays after detach, as it would after
`talosctl upgrade-k8s`. The sync deletes only an object that carries
Talos's inventory annotation: an object in Talos's inventory without it
(Talos itself lists existing objects so, and one of yours with a name
Talos once rendered looks the same) is kept, and the request ends
`manifestsSyncFailed` with the reason `manifestsNotOwned`. `talosctl
upgrade-k8s --to X` deletes it; to keep it, take its key out of the
ConfigMap `kube-system/talos-bootstrap-manifests-inventory` first, or add
`--manifests-no-prune`.

The lists below are generated from the code that attaches and detaches
(`internal/attach/inventory.go`). A test fails when this page and the code
differ, and another when the manifests create something the list does not
name.

Comparing the cluster with an intent you set in the hub adds nothing to
these lists: the agent keeps the intent in its memory, reads the machines
as it does for its snapshots, and writes nothing in the cluster.

## What attach is

- **One change of the Talos configuration** of the control plane machines.
  It switches on the stock Talos feature "Talos API access from Kubernetes"
  for one namespace, `minosd-system`, with the role `os:admin`. It is
  applied without a reboot.
- **One namespace, `minosd-system`**, with the agent in it. The agent dials
  out to the hub; nothing dials in.
- **A record of what the feature was before**, in that namespace. Before
  `minosctl attach --apply` changes a machine, it writes down in which form
  the configuration of every control plane machine held the feature, and
  writes the same into a file on your machine, `attach-record.yaml`.
  `minosctl detach --record-file attach-record.yaml` puts every machine
  back to exactly that. Keep every `attach-record.yaml` that `attach
  --apply` wrote for the cluster and give them all to detach: without them
  detach changes no machine.

The agent holds `os:admin` because only that role can read the machine
configuration. What it may do with it is held by its code, which you
install at a version you pin by digest. In the observe mode the hub cannot
change the image; in the manage mode it can ask the agent to update itself
to a newer signed release of the manage agent, which the agent checks
itself ([the agent](agent.md#the-manage-mode)).
Your own `talosconfig` and `kubeconfig` keep working, and nothing of your
cluster's CAs, keys or tokens is changed or copied.

Supported for attach: Talos 1.13 from 1.13.10, and Talos 1.14. Below
1.13.10 the feature lets a certificate without roles become `os:admin`
(GHSA-rjwj-368c-f82r); `minosctl` refuses to attach such a cluster. Detach
works on every Talos version.

## The feature before attach, and after detach

Talos holds the feature in one of two forms. On Talos 1.13 it is the field
`machine.features.kubernetesTalosAPIAccess`. Talos 1.14 has a document of
its own, `KubeTalosAPIAccessConfig`, and still reads the field: an upgrade
from 1.13 keeps the field as it is and turns nothing into a document. Talos
1.14 refuses a configuration that holds both, also when the field says
`enabled: false`.

Talos reports only what the feature does, on or off and for whom. A field
that is absent and a field that says `enabled: false` are both "off", and
they are not the same configuration. So `minosctl attach --apply` reads the
form from the machine configuration itself, on every control plane machine,
and then does this:

| Before attach | What attach does | After detach |
|---|---|---|
| neither the field nor the document | writes the form of the machine's line: the field on 1.13, the document on 1.14 | neither |
| the field, switched off: empty, `enabled: false`, or without `enabled`; with or without lists of its own | replaces it with the form of the line. It is deleted and written in one apply of the whole configuration through the Talos API, never merged into: merged, your lists would be switched on with attach's added | the field exactly as it was, with its `enabled` and its lists |
| on already, the field or the document, and it lets `minosd-system` in with `os:admin` | nothing; it says so | as it is: on |
| on already, and it does not let the agent in | refuses: attach never edits a feature that is on. Add the namespace and the role yourself | - |

What it found goes into the ConfigMap `minosd-system/minosd-attach-record`
before a machine is changed, and into `attach-record.yaml` next to the
files it wrote. If attach stops halfway, the record is already there.

The file holds only the machines on which that run of attach did not find
attach's form already: what it read there and did to them itself. A
machine that already holds exactly what attach writes was switched on by
someone this run cannot name (an earlier attach, an attach by hand, or
you), whatever the record in the cluster says and whether there is one.
Attach writes nothing of such a machine into the file and names it (`NOT
IN THE attach-record.yaml OF THIS RUN`); detach changes it back only with
the file of the attach that switched it on. A run that found no other
machine writes no file. So one cluster can have several files, each from
one run: keep them all.

**The record in the cluster is not enough on its own.** It is a ConfigMap:
whoever may update ConfigMaps in `minosd-system` can make it say anything
attach could have written. The file `attach-record.yaml` is on your
machine, where nothing in the cluster can edit it. `minosctl detach` takes
it with `--record-file`, and acts on what the record in the cluster says of
a machine only where the file says the same of that machine: what the
feature was before attach, and what attach wrote. Give `--record-file`
once for every file you hold; they are put together machine by machine,
and two files that say different things of one machine stop detach before
it asks the cluster anything. Where no file is given, no file names the
machine, or file and record differ, detach does not
change that machine and does not take "attach changed nothing here" for an
answer about a machine that holds what attach writes, or that it cannot
read. It says so, prints the two patches that remove attach's form (one
text for all machines, not a file per machine), keeps the record and the
namespace, and exits with 1. If the file is lost, look at the machine,
apply that patch by hand if the change is attach's, and run detach again:
a machine that is as the record says it was needs no file. A field of
your own that was there before attach (`enabled: false`, lists) is then
not written back by any patch detach prints: detach shows what the record
in the cluster says it was, as text, and writing it back is yours.

Where a file of yours names a machine and the record in the cluster does
not (the entry was taken out, or the record is gone) while the machine
holds what attach writes or cannot be read, detach says so, leaves the
machine, keeps the namespace and the record if there is one, and exits
with 1.

`minosctl detach` reads the machines again and compares:

- **The record says attach changed nothing on the machine** (the feature
  was on before attach and let the agent in), and your file says the same:
  the machine is left as it is, whatever it holds now, also if you have
  since brought your own feature to exactly what attach writes or the
  machine does not answer. Nothing about such a machine keeps the record or
  the namespace in the cluster. Without the file's word this holds only
  for a machine that was read and holds something else than exactly what
  attach writes.
- **The machine holds exactly what attach wrote** (one role, `os:admin`,
  one namespace, `minosd-system`), in whichever form, and your file agrees
  with the record: it is put back to what the record says, in one apply of
  the whole configuration through the Talos API, without a reboot. After an upgrade from Talos 1.13 to 1.14
  that form is still the field.
- **The machine is as the record says it was**: nothing to do.
- **Anything else**: someone changed it since attach. It is left as it is,
  and detach says what it found.
- **No record** (attach by hand, or the record was deleted): the Talos
  configuration is not changed at all. Detach never switches off a feature
  it cannot prove it switched on. Where the feature is on exactly as attach
  writes it, detach says so, prints the patch to apply by hand, and exits
  with 1 after it has removed everything else.

Detach writes back only a feature that was off. Whatever a record says, it
cannot make detach switch the feature on or widen it. A record that attach
cannot have written (it says attach wrote nothing where the feature was off
or did not let the agent in, or wrote over a feature that was on) is not
used at all: the cluster is then treated as one without a record.

## The inventory, Talos 1.13

<!-- inventory of Talos 1.13: generated from internal/attach/inventory.go, checked by its test -->

**The Talos configuration (Talos 1.13).** One change: the field `machine.features.kubernetesTalosAPIAccess` (enabled, role `os:admin`, namespace `minosd-system`) in the configuration of every control plane machine, applied without a reboot. A field `machine.features.kubernetesTalosAPIAccess` that is there and switched off is replaced, not merged into; a feature that is on already and lets the agent in is not changed at all. `minosctl attach --apply` records what it found, per machine, in the ConfigMap `minosd-system/minosd-attach-record` before it changes a machine. Detach: `minosctl detach`, given `--record-file` once for every `attach-record.yaml` that `attach --apply` wrote on your machine, puts every machine back to exactly what the record says, where the record in the cluster and those files say the same: the form attach wrote is removed, and a field that was there before is written back as it was (an empty field, `enabled: false`, its lists), in one apply of the whole configuration through the Talos API without a reboot. A machine that is no longer as attach left it is not changed. Without the files, or where they and the record differ, no machine is changed and the patch is printed. Without a record (attach by hand) detach does not change the Talos configuration: it never switches off a feature it cannot prove it switched on, and prints the patch to apply by hand. An upgrade to Talos 1.14 keeps the field; detach finds it there.

**Kubernetes objects, removed by detach.**

| Object | Created by | What it is for |
|---|---|---|
| `Namespace minosd-system` | attach | holds everything else attach creates; enforces the Pod Security Standard "restricted" |
| `Deployment.apps minosd-system/minosd-agent` | attach | the agent: two pods, non-root, read-only root filesystem, no capabilities; the one that holds the agent's Lease reports and the other stands by. Rolling update, the new pod before an old one goes; the two placed on different machines and on control planes first when the scheduler can (preferences, read only when a pod is placed: nothing spreads them again later); both modes tolerate a control plane's taint `node-role.kubernetes.io/control-plane`. No PodDisruptionBudget. In the manage mode `manage.yaml` writes it again with the manage image and `--mode=manage`, and the agent may change the image of its own container, and nothing else of it, to the hub's manage image of the same repository, pinned by digest, when the owner asks through the hub, and only to a release of the manage agent newer than its own, by a signature the agent checks itself. In the manage mode its pod also tolerates a cordoned node (`node.kubernetes.io/unschedulable`, `NoSchedule`, as a DaemonSet pod does), so that after the upgrade of the machine it runs on, which goes last with its node cordoned, it can come back to that machine and the request is finished; the observe Deployment tolerates no cordon |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which the owner applies: gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which the owner applies: lets the agent create Events in this namespace, its record of each step of an apply on a machine and of an agent update, and get and patch its own Deployment, by its name: the rule covers the whole Deployment, and the agent's code changes only the image of its container, to the hub's manage image, a signed release newer than its own; nothing else |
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
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | gives the Role below to the agent's service account. Not in the namespace: it does not go with it, and detach deletes it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | lets the agent list the Deployments and DaemonSets of `kube-system`, and nothing else: no get, no watch, no other kind or namespace. The agent asks only for their Table form without the objects (name, ready, desired, images), so no pod template and no environment value reaches it; that is the agent's request, not a bound of the cluster: whoever holds the agent's ServiceAccount token can list them whole, environment values included. Not in the namespace: detach deletes it by its name |
| `ClusterRoleBinding.rbac.authorization.k8s.io minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: gives the ClusterRole below to the agent's service account. It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: gives the Role below to the agent's service account. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |
| `ClusterRole.rbac.authorization.k8s.io minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: lets the agent list and patch Nodes, list Pods in every namespace, and create evictions of Pods, so that an upgrade request with a drain can cordon a machine's node (`spec.unschedulable`), evict its pods through the Eviction API, which every PodDisruptionBudget holds, and uncordon it. The rule covers every field of every Node; the agent's code changes only `spec.unschedulable`, of the node of the machine it upgrades, and evicts no DaemonSet pod, no mirror pod and not itself. The list of Pods reads whole pod objects, their environment values included, into the agent's memory; nothing of them leaves it. The same right, on its own namespace and matched on its own pod's name and UID, gives the agent the image of its own pod, which it says to the hub. No delete of a Pod: a pod a budget protects is waited for, never removed. It also lets the agent get, list, create, patch and delete ClusterRoles and ClusterRoleBindings, get, list, create and patch CustomResourceDefinitions (no delete), escalate and bind ClusterRoles, get the namespace `kube-system` alone, and list the objects of API versions a minor step removes, so that a Kubernetes upgrade request ends with the sync of the bootstrap manifests as `talosctl upgrade-k8s` does ([ADR-0115](adr/0115-kubernetes-manifests-sync.md)); the agent's code applies only what Talos renders. **These rights are close to cluster-admin:** an account that may write ClusterRoles and their bindings with escalate and bind can grant itself any right. It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: lets the agent get, create, patch and delete ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets of `kube-system`, list ServiceAccounts, Services, Deployments, DaemonSets and ReplicaSets there, and update Talos's inventory ConfigMap `talos-bootstrap-manifests-inventory` alone, so that the sync of the bootstrap manifests applies what Talos renders there and deletes what Talos no longer renders. It may read every Secret of `kube-system` by its name; the agent's code reads none but those Talos renders or its inventory names. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |

**Created by Talos when the feature is on, or left by a Kubernetes upgrade as `talosctl upgrade-k8s` leaves it; stays after detach.**

| What stays | What it is |
|---|---|
| CustomResourceDefinition `serviceaccounts.talos.dev` | the kind of the Talos ServiceAccount |
| APIService `v1alpha1.talos.dev` | registered by the API server itself for that kind |
| Service `default/talos` | the address of the Talos API inside the cluster |
| EndpointSlices of the Service `default/talos` (seen: `default/talos-ipv4`) | the control plane machines behind that Service |
| IPAddress of the Service `default/talos` | the cluster address Kubernetes allocated for it |
| key `_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition` in ConfigMap `kube-system/talos-bootstrap-manifests-inventory` | Talos's own record that it created the kind; the ConfigMap is Talos's |
| bootstrap manifests: annotation `config.k8s.io/owning-inventory`, inventory entries, field manager `talos` | left by a Kubernetes upgrade in the manage mode, as `talosctl upgrade-k8s` leaves them, so that its next run takes the objects as its own |
| the stored configuration file of each control plane machine, rewritten | any change through the Talos API rewrites the file: its comments are gone, and empty lists may be added or dropped. The configuration itself is the same as before attach |

**Left by a stopped upgrade, in the manage mode only; stays after detach.** A node's cordon (`spec.unschedulable`), when an upgrade request with a drain stopped and the node could not be uncordoned (the agent's log says so), when the cordon's answer was not heard before the agent's session ended (`cordoning`: a takeover does not know who cordoned it, and leaves it), when the agent lost its rights during the drain (`minosctl manage off`), or when a run lost its session or Lease and no later session took the request over (the request then ends `agentLost`). After an upgrade request of kind kubernetes, the node of a machine whose kubelet was tried stays cordoned when the machine did not end done (`tryRolledBack`, `rolledBackEarly`, `rollbackUnconfirmed`, `rollbackNotSeen`, or a request stopped after the try): the kubelet is not known to be healthy, and the agent's log says so with the command. A node an agent of an earlier release cordoned in a run that an agent of this release took over also stays cordoned, whatever the request's end: the step says `cordonKept` when the machine went on, otherwise only the agent's log says so. A node cordoned before the request stays cordoned by design. Detach does not uncordon nodes: `kubectl uncordon NODE` does. And the new version on a machine's other boot slot, when the request stopped after its install and before its reboot (`installedNotRebooted`): the installer made that slot the one to boot, so the machine boots the new version at its next reboot, whoever reboots it. To stay on the version it runs, `talosctl rollback --nodes NODE` sets the running slot back as the one to boot and reboots the machine at once (Talos's rollback flips the boot default, with GRUB and systemd-boot alike: read in the source of Talos 1.13.12 and 1.14.6), with no cordon, no drain and no etcd check: on a control plane, pick the moment and drain it yourself first; or upgrade it with `talosctl upgrade` to the version you want.

<!-- end of the inventory of Talos 1.13 -->

## The inventory, Talos 1.14

<!-- inventory of Talos 1.14: generated from internal/attach/inventory.go, checked by its test -->

**The Talos configuration (Talos 1.14).** One change: the document `KubeTalosAPIAccessConfig` (role `os:admin`, namespace `minosd-system`) in the configuration of every control plane machine, applied without a reboot. A field `machine.features.kubernetesTalosAPIAccess` that is there and switched off is replaced, not merged into; a feature that is on already and lets the agent in is not changed at all. `minosctl attach --apply` records what it found, per machine, in the ConfigMap `minosd-system/minosd-attach-record` before it changes a machine. Detach: `minosctl detach`, given `--record-file` once for every `attach-record.yaml` that `attach --apply` wrote on your machine, puts every machine back to exactly what the record says, where the record in the cluster and those files say the same: the form attach wrote is removed, and a field that was there before is written back as it was (an empty field, `enabled: false`, its lists), in one apply of the whole configuration through the Talos API without a reboot. A machine that is no longer as attach left it is not changed. Without the files, or where they and the record differ, no machine is changed and the patch is printed. Without a record (attach by hand) detach does not change the Talos configuration: it never switches off a feature it cannot prove it switched on, and prints the patch to apply by hand. On a cluster that was attached on Talos 1.13 and upgraded since, the change is still the field of Talos 1.13, and that is what detach removes.

**Kubernetes objects, removed by detach.**

| Object | Created by | What it is for |
|---|---|---|
| `Namespace minosd-system` | attach | holds everything else attach creates; enforces the Pod Security Standard "restricted" |
| `Deployment.apps minosd-system/minosd-agent` | attach | the agent: two pods, non-root, read-only root filesystem, no capabilities; the one that holds the agent's Lease reports and the other stands by. Rolling update, the new pod before an old one goes; the two placed on different machines and on control planes first when the scheduler can (preferences, read only when a pod is placed: nothing spreads them again later); both modes tolerate a control plane's taint `node-role.kubernetes.io/control-plane`. No PodDisruptionBudget. In the manage mode `manage.yaml` writes it again with the manage image and `--mode=manage`, and the agent may change the image of its own container, and nothing else of it, to the hub's manage image of the same repository, pinned by digest, when the owner asks through the hub, and only to a release of the manage agent newer than its own, by a signature the agent checks itself. In the manage mode its pod also tolerates a cordoned node (`node.kubernetes.io/unschedulable`, `NoSchedule`, as a DaemonSet pod does), so that after the upgrade of the machine it runs on, which goes last with its node cordoned, it can come back to that machine and the request is finished; the observe Deployment tolerates no cordon |
| `RoleBinding.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which the owner applies: gives the Role below to the agent's service account |
| `Role.rbac.authorization.k8s.io minosd-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which the owner applies: lets the agent create Events in this namespace, its record of each step of an apply on a machine and of an agent update, and get and patch its own Deployment, by its name: the rule covers the whole Deployment, and the agent's code changes only the image of its container, to the hub's manage image, a signed release newer than its own; nothing else |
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
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | gives the Role below to the agent's service account. Not in the namespace: it does not go with it, and detach deletes it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-components` | attach | lets the agent list the Deployments and DaemonSets of `kube-system`, and nothing else: no get, no watch, no other kind or namespace. The agent asks only for their Table form without the objects (name, ready, desired, images), so no pod template and no environment value reaches it; that is the agent's request, not a bound of the cluster: whoever holds the agent's ServiceAccount token can list them whole, environment values included. Not in the namespace: detach deletes it by its name |
| `ClusterRoleBinding.rbac.authorization.k8s.io minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: gives the ClusterRole below to the agent's service account. It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `RoleBinding.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: gives the Role below to the agent's service account. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |
| `ClusterRole.rbac.authorization.k8s.io minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: lets the agent list and patch Nodes, list Pods in every namespace, and create evictions of Pods, so that an upgrade request with a drain can cordon a machine's node (`spec.unschedulable`), evict its pods through the Eviction API, which every PodDisruptionBudget holds, and uncordon it. The rule covers every field of every Node; the agent's code changes only `spec.unschedulable`, of the node of the machine it upgrades, and evicts no DaemonSet pod, no mirror pod and not itself. The list of Pods reads whole pod objects, their environment values included, into the agent's memory; nothing of them leaves it. The same right, on its own namespace and matched on its own pod's name and UID, gives the agent the image of its own pod, which it says to the hub. No delete of a Pod: a pod a budget protects is waited for, never removed. It also lets the agent get, list, create, patch and delete ClusterRoles and ClusterRoleBindings, get, list, create and patch CustomResourceDefinitions (no delete), escalate and bind ClusterRoles, get the namespace `kube-system` alone, and list the objects of API versions a minor step removes, so that a Kubernetes upgrade request ends with the sync of the bootstrap manifests as `talosctl upgrade-k8s` does ([ADR-0115](adr/0115-kubernetes-manifests-sync.md)); the agent's code applies only what Talos renders. **These rights are close to cluster-admin:** an account that may write ClusterRoles and their bindings with escalate and bind can grant itself any right. It belongs to no namespace: `minosctl manage off` and detach delete it by its name |
| `Role.rbac.authorization.k8s.io kube-system/minosd-agent-manage` | attach | only in the manage mode, from `manage.yaml`, which `minosctl manage on` applies: lets the agent get, create, patch and delete ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets of `kube-system`, list ServiceAccounts, Services, Deployments, DaemonSets and ReplicaSets there, and update Talos's inventory ConfigMap `talos-bootstrap-manifests-inventory` alone, so that the sync of the bootstrap manifests applies what Talos renders there and deletes what Talos no longer renders. It may read every Secret of `kube-system` by its name; the agent's code reads none but those Talos renders or its inventory names. Not in attach's namespace: `minosctl manage off` and detach delete it by its name |

**Created by Talos when the feature is on, or left by a Kubernetes upgrade as `talosctl upgrade-k8s` leaves it; stays after detach.**

| What stays | What it is |
|---|---|
| CustomResourceDefinition `serviceaccounts.talos.dev` | the kind of the Talos ServiceAccount |
| APIService `v1alpha1.talos.dev` | registered by the API server itself for that kind |
| Service `default/talos` | the address of the Talos API inside the cluster |
| EndpointSlices of the Service `default/talos` (seen: `default/talos-ipv4`) | the control plane machines behind that Service |
| IPAddress of the Service `default/talos` | the cluster address Kubernetes allocated for it |
| key `_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition` in ConfigMap `kube-system/talos-bootstrap-manifests-inventory` | Talos's own record that it created the kind; the ConfigMap is Talos's |
| bootstrap manifests: annotation `config.k8s.io/owning-inventory`, inventory entries, field manager `talos` | left by a Kubernetes upgrade in the manage mode, as `talosctl upgrade-k8s` leaves them, so that its next run takes the objects as its own |
| the stored configuration file of each control plane machine, rewritten | any change through the Talos API rewrites the file: its comments are gone, and empty lists may be added or dropped. The configuration itself is the same as before attach |

**Left by a stopped upgrade, in the manage mode only; stays after detach.** A node's cordon (`spec.unschedulable`), when an upgrade request with a drain stopped and the node could not be uncordoned (the agent's log says so), when the cordon's answer was not heard before the agent's session ended (`cordoning`: a takeover does not know who cordoned it, and leaves it), when the agent lost its rights during the drain (`minosctl manage off`), or when a run lost its session or Lease and no later session took the request over (the request then ends `agentLost`). After an upgrade request of kind kubernetes, the node of a machine whose kubelet was tried stays cordoned when the machine did not end done (`tryRolledBack`, `rolledBackEarly`, `rollbackUnconfirmed`, `rollbackNotSeen`, or a request stopped after the try): the kubelet is not known to be healthy, and the agent's log says so with the command. A node an agent of an earlier release cordoned in a run that an agent of this release took over also stays cordoned, whatever the request's end: the step says `cordonKept` when the machine went on, otherwise only the agent's log says so. A node cordoned before the request stays cordoned by design. Detach does not uncordon nodes: `kubectl uncordon NODE` does. And the new version on a machine's other boot slot, when the request stopped after its install and before its reboot (`installedNotRebooted`): the installer made that slot the one to boot, so the machine boots the new version at its next reboot, whoever reboots it. To stay on the version it runs, `talosctl rollback --nodes NODE` sets the running slot back as the one to boot and reboots the machine at once (Talos's rollback flips the boot default, with GRUB and systemd-boot alike: read in the source of Talos 1.13.12 and 1.14.6), with no cordon, no drain and no etcd check: on a control plane, pick the moment and drain it yourself first; or upgrade it with `talosctl upgrade` to the version you want.

<!-- end of the inventory of Talos 1.14 -->

## What stays, and why

Talos creates a few objects of its own when the feature is switched on.
Switching the feature off removes none of them, and Talos has no code that
would. Detach leaves them and lists them; they are the last table of each
inventory above. Nothing uses them once the feature is off.

**Do not delete the CustomResourceDefinition by hand.** Talos keeps a record
of what it created, the key in its ConfigMap, and never creates again what
is on record. With the CustomResourceDefinition deleted and the key still
there, switching the feature on again does not bring it back: the feature
is then unusable, for attach and for anything else. (Seen on Talos 1.14.5;
the code that decides it is the same in 1.13.12.) The Service and its
EndpointSlices are different: deleted by hand, they come back when the
feature is switched on.

`minosctl attach --apply` checks for this before it changes anything and
refuses. To repair such a cluster, remove the key, so that Talos's record
is true again; Talos then creates the kind when the feature is switched on:

```sh
kubectl --kubeconfig FILE --context NAME --namespace kube-system \
    patch configmap talos-bootstrap-manifests-inventory --type=json \
    -p '[{"op":"remove","path":"/data/_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition"}]'
```

This edits an object Talos owns, which is why `minosctl` does not do it for
you.

Two more things detach cannot undo:

- **The stored configuration file is rewritten.** Any change through the
  Talos API rewrites `/system/state/config.yaml` of the machine: comments in
  it are lost, and empty lists may be added or dropped. The configuration
  itself, parsed, is the same after detach as before attach.
- **A copy of the agent's Talos certificate works until it expires.** Talos
  issues it for six hours and cannot revoke it. The certificate stays in
  the agent's pod and in the Secret Talos keeps for it; if a copy was taken
  from there, it is an `os:admin` credential for up to six hours, also
  after detach, and in that time it can make longer-lived admin
  credentials (the CA keys in the machine configuration, a year-long
  Kubernetes admin kubeconfig from Talos). Treat a copy as a compromise:
  rotate the Talos and Kubernetes CAs.

## From the console: a one-time link

In the console this is the Clusters screen: **Attach cluster** opens a panel
with the cluster's Talos version at the top, then its name and labels. It
adds the cluster to the hub, makes the link (one hour unless you pick 15
minutes or 24 hours next to the command; another choice makes a new link),
and gives one command,
[`minosctl attach --link`](#minosctl-attach), with the link, the pin of the
hub's certificate, the cluster's id and your kubeconfig, kube context,
talosconfig and Talos context as you type them (the contexts start as
`admin@NAME` and `NAME`; the browser keeps the four for the cluster, and
never the link). `minosctl` prints its plan and asks before it changes
anything. Under the command the panel ticks four steps on what the hub
sees, from its live events: the command ran (the link was fetched, which
`minosctl` does only after your yes), Talos API access switched on (the
agent's first report carries the Talos versions it could read only through
it), the agent installed (it joined with the link's join token), and
connected (its first report). It says when the link expired unused, when no
agent came two minutes after the fetch (with two `kubectl` checks on the
kubeconfig and context typed), and when the join token the fetch issued
expired before an agent joined. Folded under the steps, "Without minosctl"
points here: the commands below are the way by hand, which also works when
the hub is gone. A cluster's **Remove** opens the same panel with one
command, [`minosctl detach --cluster-id`](#minosctl-detach), on the same
four fields; run it on the machine where `minosctl attach` ran, which keeps
the record of attach there. After the agent's goodbye it offers "Remove
from the hub"; a cluster whose agent is silent, or that is gone, is removed
with its name typed, and the way by hand ([detach by hand](#detach-by-hand))
is one fold away. While the
panel holds a link nothing has fetched, or a name typed and not sent,
neither Esc nor a click outside closes it: its foot says why, and its
close button closes it. The panel
holds the link's address only while it is open: it is in no read of the
API, no address of the console and no browser storage.

A client of the API attaches a cluster
with plain commands and no file of the hub's on your machine. It asks the
hub for an attach link of the cluster ([attach links](hub.md#attach-links)):
one address that serves the agent's manifest once, within the life chosen
for it (15 minutes to 24 hours, one hour by default). A new link ends the
cluster's links that were not fetched, and an agent's enrolment ends them
all. A cluster whose agent is bound to the hub gets no link: its join token
would replace that agent. Detach the cluster first.

**What you trust on this path.** With `minosctl attach` the manifest is
written on your machine, from the templates of the `minosctl` you run, and
you can read every file before you apply it. With a link, the hub writes
what your `kubectl` applies, with your rights in the cluster. A hub that
works as it should serves exactly the objects `minosctl attach` writes (a
test holds them byte for byte equal); a hub someone else controls could
serve more. Read the manifest before you apply it (the form "save, read,
apply" below), or use `minosctl attach`, which does not trust the hub with
the manifest. `minosctl attach --link` takes the link itself: it applies
nothing the hub serves unless it is byte for byte what that `minosctl`
writes, does the Talos part as well, and asks before it changes anything
([`minosctl attach`](#minosctl-attach)). The commands below are the way by
hand, with `talosctl`, `curl` and `kubectl`.

1. **Talos first**, on every control plane machine: the one change of
   attach, for the Talos line you pick. The API gives the patch of each
   line as data (`GET /api/v1alpha1/talos-access-patches`,
   the files `talos-attach-patch.yaml` and `talos-detach-patch.yaml` of
   `minosctl attach`).

   ```sh
   talosctl --talosconfig <talosconfig> -n <control plane address> \
     patch machineconfig --mode=no-reboot --patch '<the attach patch of your Talos line>'
   ```

   Use a `talosctl` of the cluster's Talos line or newer. `--patch` takes
   the patch inline; it holds no quote of its own. Look at
   the machine configuration first. If it already holds the field
   `machine.features.kubernetesTalosAPIAccess`, in any form, also switched
   off, this patch is not what you want. On Talos 1.13 Talos merges the
   patch into the field: the role `os:admin` and the namespace
   `minosd-system` are added to the lists that are there, and all of it is
   switched on. On Talos 1.14 Talos refuses the `KubeTalosAPIAccessConfig`
   document next to the field. Remove the field first, or use `minosctl
   attach --apply`, which records what the feature was and puts it back on
   detach. Nothing is recorded on this path.

2. **Wait for Talos**: it creates the kind the agent's manifest uses once
   the feature is on. Apply the manifest only when this answers; a
   `NotFound` means Talos has not created it yet: run it again.

   ```sh
   kubectl wait --for=condition=Established --timeout=120s crd/serviceaccounts.talos.dev
   ```

3. **Then the agent**, with your own `kubectl`, in one of three forms:

   - **Save, read, apply.** The manifest is on your disk before anything
     is applied:

     ```sh
     curl -fsS --pinnedpubkey '<pin>' -k -o minosd-attach.yaml https://<hub>/attach/<value>
     less minosd-attach.yaml
     kubectl apply --server-side --field-manager=minosctl -f minosd-attach.yaml
     rm minosd-attach.yaml
     ```

     The file holds the join token (single use) until it is removed.

   - **In one line, with a pin.** The create response of the link gives the pin of
     the hub's certificate as curl takes it, `sha256//` and the base64 SHA-256 of its
     public key (the field `fetchTrust.pin` of the API), and curl checks the hub against
     it instead of against an authority (that is what `-k` hands over to
     the pin):

     ```sh
     curl -fsS --pinnedpubkey '<pin>' -k https://<hub>/attach/<value> \
       | kubectl apply --server-side --field-manager=minosctl -f -
     ```

   - **Where the hub's certificate is publicly trusted** (the hub was
     started with `--public-tls-trusted`):

     ```sh
     kubectl apply --server-side --field-manager=minosctl -f https://<hub>/attach/<value>
     ```

   The pin comes from the hub over the API client's own connection, so the
   fetch is checked, not trusted on first use. A pin holds for the first
   address only; the hub never redirects this path, and curl is not told to
   follow. curl checks a pin only with some of its TLS libraries: OpenSSL
   (and LibreSSL), GnuTLS, wolfSSL, mbedTLS, Schannel and, on macOS, Secure
   Transport. When this was written, curl 8.7.1 of macOS (with either of its
   two libraries) and curl 8.18.0 with OpenSSL 3.5 on Ubuntu refused a wrong
   pin. Where your curl cannot check one, it fails with an error instead of
   fetching. Then fetch with `curl -fsS --cacert <file> https://<hub>/attach/<value>`,
   where the file holds the certificate authority of the hub's **public
   address**: the one that signed the certificate your browser sees at the
   hub (your company's CA, or the proxy's), not the link CA in the agent's
   manifest, which signs only the link's certificate.

   **When the pin changes.** The pin is of the key of the certificate at the
   hub's public address. When that key changes (the hub's certificate is
   renewed with a new key, or a proxy in front renews its own), commands
   printed before fail with "public key does not match pinned public key"
   and fetch nothing. Create a new link: its command carries the new pin.

The manifest is the one `minosctl attach` writes for the cluster, the same
objects from the same templates, with one difference: the join token Secret
is in it, with the value of a single-use join token the hub issued at that
fetch. The inventory below is the same; detach removes the same.

**A link works once.** Whatever fetches it first spends it: a chat that
shows a preview of the address, a proxy, a scanner. The next fetch, yours
included, gets "no such attach link" (404), the same answer as for a link
that never existed, expired or was revoked; the hub's audit log records the
first refused fetches under the link's id and the address they came from.
Create a new link: it ends the ones not fetched, and an issued join token
that was not used is revoked when the agent enrols with another, or on the
cluster's Attachment tab.

The link is a secret for as long as it is unused: it is in your shell
history and in the console's page until then, and it grants the join of one
agent to this cluster.

**Detach on this path** is the detach by hand: delete the agent's
Deployment first, so that the agent sees it going and says goodbye to the
hub; after the goodbye, the namespace, then the agent's Role and RoleBinding
`minosd-agent-components` in `kube-system` and, from the manage mode, the
Role and RoleBinding `minosd-agent-manage` in `kube-system` and the
ClusterRole and ClusterRoleBinding `minosd-agent-manage` (they are not in
the namespace and do not go with it; the commands pass when they are not
there); then take
attach's change out of the Talos configuration. A cluster attached on
Talos 1.13 and upgraded keeps the field of 1.13, so remove both forms, the
field first (the API gives both patches as above), and read the feature
back:

```sh
kubectl --context KUBE_CONTEXT -n minosd-system delete deployment minosd-agent --wait
kubectl --context KUBE_CONTEXT delete namespace minosd-system --ignore-not-found
kubectl --context KUBE_CONTEXT --namespace kube-system delete rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io minosd-agent-components --ignore-not-found
kubectl --context KUBE_CONTEXT --namespace kube-system delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --context KUBE_CONTEXT delete clusterrolebinding,clusterrole -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
talosctl --context TALOS_CONTEXT -n CONTROL_PLANE_IPS \
  patch machineconfig --mode=no-reboot --patch '<the detach patch of 1.13: the field>'
talosctl --context TALOS_CONTEXT -n CONTROL_PLANE_IPS \
  patch machineconfig --mode=no-reboot --patch '<the detach patch of 1.14: the document>'
talosctl --context TALOS_CONTEXT -n CONTROL_PLANE_IPS get kubernetesaccessconfig -o yaml
```

`--ignore-not-found` lets the second and third commands pass where there
is nothing to delete: a cluster attached by an earlier version has no Role
in `kube-system`, and the add panel's commands may have stopped before the
namespace was made. The first command has no such flag: a Deployment that
is not there will say no goodbye. Run the two patches as two commands: Talos 1.13 does not know the document
and refuses a patch that names it ("duplicate document /v1alpha1/ is not
allowed"), changing nothing; the field's removal works on both lines and
is skipped where there is no field. `enabled: false` in the last command's
answer means the setting is off; it prints no key. Skip both patches if the
feature was on before you attached, or if anything else in the cluster
uses "Talos API access from Kubernetes"; what stays after detach is listed
[below](#what-stays-and-why). Then remove the cluster from the hub.
`minosctl detach` stays the careful path: it deletes by name only what
attach made, and writes back what `attach --apply` recorded ([detach by
hand](#detach-by-hand) has the case of a namespace that does not go).

## `minosctl attach`

```sh
minosctl attach --cluster-id ID --hub-url https://HOST --hub-ca-file ca.pem \
    --join-token-file token --agent-image REGISTRY/NAME@sha256:DIGEST \
    --talos-line 1.14
```

writes five files into a new directory and applies nothing, and a sixth,
`manage.yaml`, when `--agent-manage-image` names the image of the manage
mode:

| File | What it is |
|---|---|
| `STEPS.md` | the commands to attach and to detach by hand, and to switch to the manage mode and back when `manage.yaml` is written |
| `talos-attach-patch.yaml` | the change of the Talos configuration |
| `talos-detach-patch.yaml` | the patch that removes it again |
| `namespace.yaml` | the namespace |
| `agent.yaml` | the agent and what it needs |
| `manage.yaml` | only with `--agent-manage-image`: the switch to the manage mode, which attach never applies ([the agent](agent.md#the-manage-mode)) |

- **The directory is a new one for every run**:
  `~/.local/state/minosd/attach/ID/<UTC time>/`, or under
  `$XDG_STATE_HOME/minosd/attach/ID/` when that variable holds an absolute
  path; the same on Linux and macOS. Each directory is for its owner only
  (mode 0700), and a second run in the same second gets `<time>-2`. The
  command prints the directory. `--out DIR` names another one, which must
  not exist yet or be empty: a directory that holds anything is refused
  and nothing in it is overwritten. Keep these directories: the record
  files of `--apply` are in them, and `minosctl detach --cluster-id ID`
  takes every one of them.
- **`--cluster-id` is the hub's id of the cluster**, `cl-` followed by 24
  lower-case hexadecimal digits, not its name. It is in the address of the
  cluster's page in the console (`/clusters/ID/attachment`) and in
  `GET /api/v1alpha1/clusters`; anything else is refused before a file is
  read or a tool is run.
- **The join token is single use and expires.** The hub shows it once,
  when it is issued, and keeps only a hash of it; a token issued and not
  copied is revoked on the cluster's Attachment tab.
- **The join token is in none of them.** It is given one way of these:
  - `--join-token-file FILE`. `minosctl` checks from the outside that it
    is a regular file of at most 1024 bytes that nobody but you may read or
    change (mode 0600 or stricter, also no bit for the group); with
    `--apply` it reads the file when it creates the Secret, and only then.
    A file others may read is refused with the command that fixes it,
    `chmod 600 FILE`.
  - `--join-token -`, with `--apply` only: read from standard input, a
    pipe or a file (`--join-token - < token`); a terminal is refused,
    because it would show the token as you type or paste it.
  - The environment variable `MINOSD_JOIN_TOKEN`, with `--apply` only.
    `minosctl` takes it out of its environment once read, and no tool it
    runs inherits it. Typed in front of the command
    (`MINOSD_JOIN_TOKEN=... minosctl attach`) it lands in the shell's
    history like any command line.
  - `--join-token VALUE`, with `--apply` only. It works, and says once that
    a value on the command line is kept in your shell's history and shown
    to anyone who lists the processes of the machine; the forms above avoid
    that.

  Two of them at once are refused. A token given by value must have the
  form the hub issues (`minosd_join_` and 43 letters, digits, `-` or `_`;
  white space around it is dropped, as the agent drops it from its file).
  It goes into the cluster the way a file's token does: the same Secret,
  in the request that creates it. It is never on a command line, never
  written to a file (`STEPS.md` then
  says that it was given by value), and never printed, not with
  `--verbose` and not in an error. Without `--apply` only the file form is
  taken: the steps you run by hand read the token from a file.
- **The hub's CA certificate** in `--hub-ca-file` is the only authority the
  agent trusts for the hub. The file must hold CA certificates that are
  valid now and nothing else; a file with a key in it is refused.
  `minosctl link-ca --out ca.pem` saves it from the hub's API
  (`GET /api/v1alpha1/link-ca`, for anyone with a grant) and prints its
  SHA-256 fingerprint: compare that with the hub's log line "the link CA
  was loaded" (field `fingerprint`) before you give the file to attach. It
  takes the credential of `minosctl login`, or `--token-file` with
  `--hub-url`, and never overwrites a file. The hub serves the certificate
  only, never its key.
- **The agent image must be pinned by digest.**
- **The digest key Secret is created empty.** The agent fills it once, in
  the cluster, with the key under which it digests what it does not send in
  clear. It may read and update that one Secret by its name, through a Role
  of its own, and cannot create, replace or delete it.
- **In the observe mode the agent's Kubernetes account can create
  nothing.** The Secret for its
  own key and certificate for the hub and the Lease that keeps one of its two pods
  working at a time are created by `agent.yaml` too, the Secret empty and
  the Lease held by nobody. The Role `minosd-agent` allows `get` and
  `update` on those two objects by their names, and `get` on its own
  Deployment `minosd-agent` by its name, to tell a detach from a restart
  and say goodbye to the hub; nothing else: no `create`, no `list`, no
  `delete`. Kubernetes cannot limit `create` to a
  name, so a Role that allowed it would let the account leave objects this
  page does not list. In the manage mode, which the owner switches on by
  applying `manage.yaml`, the Role `minosd-agent-manage` adds `create` on
  Events in `minosd-system`, and `get` and `patch` on the agent's own
  Deployment `minosd-agent` by its name, and nothing else; Events are in
  the inventory and go with the namespace. The `patch` covers the whole
  Deployment: that the agent changes only its image, and only to a signed
  newer release of the manage agent, is held by the agent's code
  ([the agent](agent.md#the-manage-mode)), not by the cluster. The manage
  mode also adds the ClusterRole `minosd-agent-manage`, of no namespace:
  `list` and `patch` on Nodes, `list` on Pods in every namespace and
  `create` on `pods/eviction`, nothing else, for the drain of an upgrade
  ([the drain](agent.md#the-drain-of-an-upgrade)), and the rights of the
  sync of the bootstrap manifests: on ClusterRoles, ClusterRoleBindings
  and CRDs in the ClusterRole, and on the namespaced kinds Talos renders in
  a Role `minosd-agent-manage` in `kube-system` (the
  [inventory](#the-inventory-talos-114) lists each right). They do not go with
  the namespace, and `minosctl manage off` and detach delete them, and
  their bindings, by their names. This is what
  the cluster enforces. It bounds
  the account, not the pod: see "What bounds the agent" under "Limits".
- **Attach again over the manage mode refuses**, and changes nothing:
  `agent.yaml` would switch the agent back to the observe mode and leave
  the manage mode's Role and ClusterRole behind. Run `minosctl manage off`
  (or delete the two Roles and two RoleBindings `minosd-agent-manage`, in
  `minosd-system` and `kube-system`, and the ClusterRole and
  ClusterRoleBinding of that name) first and attach again, which leaves the agent in
  the observe mode; to stay in the manage mode, apply `manage.yaml` again
  after that.
- With `--kubeconfig`, `--kube-context`, `--talosconfig` and
  `--talos-context` the Talos line is read from the nodes instead of
  `--talos-line`.
- `--join-token-file FILE` is checked from the outside first (a regular
  file of at most 1024 bytes, mode 0600 or stricter); with `--apply`
  `minosctl` reads it when it creates the Secret.

`--apply`, with your cluster files, carries out the steps of `STEPS.md`
itself and writes the record (a sixth file, `attach-record.yaml`, is its
copy). **No `kubectl` and no `talosctl` is started**: `minosctl` talks to
the Kubernetes API through client-go and to the Talos API through the Talos
client library built into it (`minosctl version` names its version), with
your files. Both contexts are always named: `--kube-context` and
`--talos-context` are required, and neither `KUBECONFIG`, `TALOSCONFIG`, a
default file nor a file's own current context is ever used; a context that
is not in its file is refused. Kubernetes objects are applied server-side
under the field manager `minosctl`, as the steps by hand apply them. The
Talos patch is made on your machine by that library, with Talos's own
patcher, and applied without a reboot; the library must be of the
cluster's Talos line or newer (one `minosctl` works on 1.13 and 1.14), and
`minosctl` refuses to send a configuration that differs from what the
machine runs in anything but the feature (the field
`machine.features.kubernetesTalosAPIAccess` and the document
`KubeTalosAPIAccessConfig`): the patcher writes the whole configuration
again, and a library that does not know a field of a newer Talos must not
change it by that. `minosctl` does only the commands this page describes,
and refuses any other before a request is made.

**It says what it will do, and asks first.** After every read and before
the first change, `attach --apply`, `attach --link`, `detach` and `manage`
print their plan: per control plane machine the change of its Talos
configuration (for example "add the document KubeTalosAPIAccessConfig
(on, roles os:admin, namespaces minosd-system)"), or why it is not
changed; per Kubernetes object `create`, `update` or `delete`, with its
kind, namespace and name, in the order they are applied. Then:

```text
Apply these changes? [y/N]
```

on the terminal. Only `y` or `yes` goes on; anything else, an empty line or
the end of the input stops with nothing changed. `--yes` takes the plan as
confirmed (for scripts); without a terminal on standard input and without
`--yes` the command refuses before it reads the cluster (so `--join-token -`,
which takes standard input, needs `--yes`). The plan holds names only: no
value of a Secret, no join token, nothing of a machine configuration.

**`--dry-run` prints the plan and then, in full, what would be applied**:
the Talos patch of each machine that would change (in the order it is
applied), the record of attach, `namespace.yaml` and `agent.yaml` as this
`minosctl` writes them, and the join token Secret with its value replaced by
`(the join token, not shown)`. It changes nothing and writes no directory.
With `--link` the manifests are not printed: their values come with the
link, and fetching it spends it, so a dry run does not fetch it; it prints
the plan, the Talos patches and the record, and says so. For `manage`,
`--dry-run` prints the Role, the RoleBinding and the Deployment it would
apply.

**`minosctl attach --link`** takes the console's one-time link ([below](#from-the-console-a-one-time-link)):

```sh
minosctl attach --link 'https://HUB/attach/minosd_attach_...' --pin 'sha256//...' \
    --cluster-id ID --kubeconfig FILE --kube-context NAME \
    --talosconfig FILE --talos-context NAME [--yes | --dry-run]
```

- **The link is a credential until it is fetched.** `--link URL` works,
  and says once that a link on the command line is kept in your shell's
  history and shown to anyone who lists the processes of the machine.
  `--link-file FILE` reads it from a regular file that nobody but you may
  read (mode 0600 or stricter), and `--link -` from standard input, a pipe
  or a file (`--link - < link`; a terminal is refused, and `--yes` or
  `--dry-run` is then needed, as nobody can be asked). Two of them at once
  are refused. No message names the link.
- **The fetch goes to the link's address**, the hub's `publicURL`, from
  the machine that runs `minosctl`: run it where that address reaches the
  hub. It goes through the proxy that `HTTPS_PROXY` (and `NO_PROXY`) name,
  as Go's HTTP client reads them.

- The order is: read the cluster, print the plan, ask, and only after the
  yes **fetch the link**, which spends it. A plan you decline, a dry run,
  and every refusal before the fetch leave the link unfetched and good
  until it expires.
- **Then the values the hub chose are shown and asked about again**, before
  the first change: the address the agent will dial, the SHA-256
  fingerprint of each certificate of the hub's link CA, the agent's image
  with its digest, and the manage mode's image when you gave one; then
  `Apply with these? [y/N]`. A no changes nothing in the cluster and says
  that the link is spent. `--yes` answers both questions.
- The fetch checks the hub by `--pin` (the pin the console shows: of the
  key of the hub's certificate, as curl's `--pinnedpubkey` takes it), or
  by `--link-ca-file` (the authority of the hub's public address), or,
  with neither, by the authorities this machine trusts. It follows no
  redirect, sends no query, and no message names the link.
- **What the hub serves is not applied as it came.** `minosctl` reads its
  values (the hub's address and link CA, the agent's image, the join
  token), refuses the manifest unless it is byte for byte what this
  `minosctl` writes for those values, and then applies its own material, as
  `--apply` does, record included. A hub that serves more than the
  inventory is refused. So is a hub of another version, whose manifest
  differs: use the `minosctl` the hub offers for download. The cluster id
  of the manifest must be `--cluster-id`.
- A refusal after the fetch says that the link is spent: create a new one
  (the console's Attach cluster, or the API) and run the command it gives.
  The join token the fetch issued is revoked when the agent enrols with
  another one, or on the cluster's Attachment tab.
- `--hub-url`, `--hub-ca-file`, the join token and `--agent-image` are not
  given with `--link`: the link carries them. `--agent-manage-image` and
  `--out` are taken as with `--apply`.

**The machine configuration passes through `minosctl` here, and only
here.** To learn the form of the feature, `--apply` and `detach` read the
machine configuration of each control plane machine through the Talos API,
on your machine and with your talosconfig, and to patch it they read it
again and send the patched whole back. `minosctl` takes the feature out of
what it read and keeps nothing else: the rest is not stored, not printed,
not written to a file or the record, and not quoted in an error, also not
when the configuration cannot be understood or Talos refuses it (Talos's
own message is not shown: it can quote the configuration). Nothing of it
goes to the hub: `minosctl attach` and `detach` do not talk to the hub,
and `attach --link` only fetches the link.

**Secrets in `minosctl`'s memory.** The join token is read from its file by
`minosctl` and sent in the request that creates its Secret (with the token
by value or from a link, the same); no error carries what the API server
answered to that request, as an admission webhook's message could quote the
object. To tell whether the Secrets the agent writes into hold anything,
`minosctl` reads each of them and keeps only the number of its keys and
whether it is immutable; their values are decoded into nothing. When
`kubectl` and `talosctl` did this, those values were in their memory
instead; they stay on your machine either way.

Before it changes anything, `--apply` refuses when:

- a node is on an unsupported Talos line or below the safe patch release,
  did not answer, or the control plane machines are on two lines;
- the two files are not of one cluster: every control plane machine is
  asked, through the talosconfig, for the name under which it is a node,
  and that must be the node the kubeconfig's cluster has at its address;
- the configuration of a control plane machine cannot be read, holds the
  feature in a shape this version does not know (a key it has not seen, the
  field and the document together), holds a role or a namespace that is not
  a plain name, or does not agree with what Talos reports: then `minosctl`
  could not put back what it found;
- the feature is already switched on in a form that does not let the agent
  in. `minosctl` never edits a feature that is on: add the namespace and
  the role to it yourself;
- the namespace `minosd-system` exists and attach did not create it, or it
  holds objects attach did not create;
- a record of an earlier attach is in the cluster and cannot be read;
- the namespace, or an object of the inventory in it, is being deleted and
  is not gone yet;
- **no record of an earlier `attach --apply` is in the cluster, and one of
  the three objects the agent writes into is already there and carries
  anything at all**: the Secret `minosd-agent-link` or
  `minosd-agent-digest-key` with a key or marked immutable, the Lease
  `minosd-agent` with a holder or anything else in its `spec`, or any of the
  three with a finalizer, an owner reference or an annotation. Attach
  creates these empty. Without a record nothing says whose content it is,
  and the agent would take a key for the hub, a digest key or a holder of
  its Lease from an unknown hand. Attach names the object and prints the
  command that deletes it; delete it, or run `minosctl detach` first. To
  tell, `minosctl` asks `kubectl` for the number of keys of a Secret and
  for whether it is immutable, never for a key or a value. The same is
  looked at a second time after the agent's Roles were applied, because an
  agent under an earlier Role could create such an object until then;
- the CustomResourceDefinition `serviceaccounts.talos.dev` was deleted by
  hand after an earlier use of the feature (see "What stays, and why").

`agent.yaml` is applied in three parts, each with server-side apply under
the field manager `minosctl`. The first part and the question that follows
it come **before the first machine is changed**: a cluster in which the
agent cannot be bounded does not get the Talos feature from that run.

- **What bounds the agent goes first, with `--force-conflicts`**: its
  ServiceAccount, its three Roles and RoleBindings (two in `minosd-system`,
  one in `kube-system`), and the NetworkPolicy, like the namespace before
  them. Attach owns these outright and nothing of
  the agent's or of yours lives in them. A forced apply sets every field
  the file names, whoever wrote it before (an earlier `agent.yaml` applied
  with plain `kubectl apply`, an edit by hand). It does not take away a
  field the file does not name. So the NetworkPolicy names its empty list
  of rules, `ingress: []`, which removes a rule someone added; and attach
  then **reads the eight objects back and compares** everything in them but
  their metadata with the file. If one holds a field the file does not
  have (rules for connections out in the NetworkPolicy, a pull secret on
  the ServiceAccount), attach stops, names the object and the field, and
  has changed no machine. Take the field out and run attach again.
- **To limit the agent's connections out**, add a NetworkPolicy of your own
  in `minosd-system` that selects the pod (`app.kubernetes.io/name:
  minosd-agent`) and lists `Egress`. Do not edit attach's: it is applied
  with force, its policy types go back to `Ingress`, and with an `egress`
  field in it attach refuses to go on. Detach leaves a policy of yours
  alone, and the namespace with it, until you remove it. The agent
  connects out to the hub, to the cluster's API server, to Talos at
  `talos.default` and at port 50000 of each API server's address (the
  addresses of the `default/kubernetes` EndpointSlices: without them the
  agent reaches Talos only while the cluster's DNS works), to the
  cluster's DNS, and, in the manage mode, to each control plane's API
  server port and to the registries it checks signatures at (see
  [limits](limits.md)). A policy that leaves one out makes that part
  refuse.
- **Then `--apply` asks the cluster** whether the agent's account may
  create a Secret or a Lease in `minosd-system`, with a
  SubjectAccessReview, which the API server answers and does not store. If
  the answer is yes, attach stops there and says so: some binding that is
  not attach's gives the account that right. It stops as well when the
  answer is not a clean yes or no: when the question fails, when an
  authorizer of the cluster reports an error with its answer, when the
  answer says both or nothing. No machine is changed and the agent is not
  started by that run. You need the right to create SubjectAccessReviews;
  a cluster administrator has it. The question is about Secrets and
  Leases, the two kinds an earlier Role let the agent create; it is not
  asked for every kind.
- **Then the machines are changed**, the join token is put into the
  cluster, and **what the agent keeps and is given is applied without
  force**: the two Secrets and the Lease, whose content is the agent's, and
  the hub's CA and the Talos ServiceAccount, which carry what you gave. If
  someone else wrote one of their fields differently, or the cluster
  refuses one of them, attach stops and `kubectl` names the field and the
  writer.
- **The Deployment is applied last, without force**, and only when
  everything before it was applied and Talos has issued the agent's
  certificate. An agent is never started without what it runs with.

**What it prints.** By default a few lines: where the files went, that
the cluster is being attached, which record file to keep, and last one
line on standard output, `✓ Attached ID. It should show as connected in
the hub in about 120 s; if not, see the agent's log: kubectl -n
minosd-system logs deploy/minosd-agent`. 120 s is two periods of the
agent's report (60 s); attach does not wait for the agent to enrol. When it
fails the last line is `✗ Failed:` with the reason and what to do, on
standard error, after every step it took. A note that must be read (a
machine detach will leave on, a machine the record file of this run does
not name) is printed in any case. `--verbose` prints every step on
standard error as it happens. The mark is in colour only on a terminal,
never when `NO_COLOR` is set or `TERM` is `dumb`. The exit codes are
unchanged: 0 attached, 1 failed or refused, 2 wrong usage.

Whenever attach stops after it began, it says whether a machine was changed
by that run and that the agent was not started by it. On a cluster that was
attached before it also says that the agent of the earlier attach is still
in the cluster and keeps running: a failed second attach does not stop it.

The record is not forced either: it is applied before any machine is
changed, and a record someone else wrote into stops attach there.

Run a second time on an attached cluster, `--apply` keeps what the record
of the first run says of every machine that is still as attach left it:
what such a machine was before the first attach stays the truth. It says
whether the record was kept as it was or brought up to date (a machine's
new address or Talos version, a machine added since). It changes no
machine that is as attach left it. What the agent wrote into its Secrets
and its Lease stays as it is, and attach prints one line for each of them that holds something.

### A cluster attached with an earlier version

Before the agent's Secret for the hub and its Lease were created by attach,
the Role `minosd-agent` allowed `create` for Secrets and Leases in
`minosd-system`. A cluster attached then keeps that Role until you replace
it. `kubectl auth can-i create secrets --namespace minosd-system --as
system:serviceaccount:minosd-system:minosd-agent` answers `yes` on such a
cluster, and `no` once it is brought to this version. How to get there
depends on how the cluster was attached.

**Attached with `minosctl attach --apply`.** The cluster holds the record
(`kubectl get configmap minosd-attach-record --namespace minosd-system`).
Run attach again with this version, with the same arguments (without
`--out` it writes into a new directory of its own):

```sh
minosctl attach --cluster-id ID --hub-url https://HOST --hub-ca-file ca.pem \
    --join-token-file token --agent-image REGISTRY/NAME@sha256:DIGEST \
    --kubeconfig FILE --kube-context NAME --talosconfig FILE --apply
```

A join token has to be given, the token of the first attach or a new one;
`minosctl` does not open its file. The Role is replaced by the one
without `create`, also when another field manager wrote its rules. The two
objects are created if they are not there; one that is there keeps what it
holds and gets attach's labels, and attach says so. The record and the
machines are not changed, and `minosctl detach` later puts the machines
back as the record says.

**Attached by hand, with the steps of `STEPS.md`.** The cluster holds no
record. Write the files with this version, without `--apply`, and apply the
new `agent.yaml` (step 4 of `STEPS.md`). If the earlier one was applied
with plain `kubectl apply`, without `--server-side`, add
`--force-conflicts`: the fields of the Role then belong to another field
manager, and `kubectl` refuses to change them otherwise. Then ask `kubectl
auth can-i` as above. The cluster is still one without a record: detach
leaves its Talos configuration to you, as before.

`--apply` on such a cluster is the other way, and it has a price. With no
record and the feature on exactly as attach writes it, `--apply` cannot
know that an attach by hand switched it on. It writes a record into the
cluster that says attach changed nothing on that machine, writes nothing
about that machine into `attach-record.yaml`, prints a note that begins
with `NOTE` and says `"minosctl detach" WILL LEAVE Talos API access from
Kubernetes ON`, once where it decides and once more as its last lines, and
goes on. `minosctl detach` then leaves the feature on, says how to switch
it off (the patch is `talos-detach-patch.yaml`), keeps the record and the
namespace, and exits with 1 while the machine holds that form; once you
have switched it off, detach ends clean. And if
the agent has already put something into its Secret or its Lease, `--apply`
refuses, as on any cluster without a record: detach first, then attach.

`minosctl detach` of this version detaches a cluster of either kind as it
is, without any of these steps. A Secret `minosd-agent-link` or a Lease
`minosd-agent` that the agent created itself under the earlier Role
carries no label. These two are among the three objects that are attach's
by their kind and name alone, whatever their labels say (see "What detach
removes"), and are removed. Any other object
the account created
under that Role is not in the inventory: detach names it and leaves it,
with the namespace, and exits with 1; attach refuses to share the namespace
with it.

## `minosctl detach`

```sh
minosctl detach --dry-run --kubeconfig FILE --kube-context NAME --talosconfig FILE --talos-context NAME --cluster-id ID
```

lists what would be removed, what in the namespace is not attach's, what
the record says of each control plane machine and what would be done to its
Talos configuration, and which of Talos's own objects are in the cluster
and stay. It changes nothing. Without `--dry-run` the same list is printed
on standard error and `minosctl` asks `Apply these changes? [y/N]` (or takes
`--yes`) before it carries it out, as attach does. It needs no hub and
works when the hub is gone. Like attach it talks to both APIs itself, with
`--kubeconfig`, `--kube-context`, `--talosconfig` and `--talos-context` all
required.

Without `--dry-run` it prints one line of progress and, last, one line on
standard output: `✓ Detached the cluster of the kube context NAME (ID),
with N record files from DIR. What Talos itself made for the feature stays
(...)`: the kube context it acted on, the id when `--cluster-id` was
given, and where the record files came from. What it found and did is printed on standard error with
`--verbose`, and also without it when detach does not end well, followed
by what is left, what to do, and `✗ Failed: detach is not finished.`.
What must be read after a detach that ended well (a machine on a Talos
line this version was not tried on, a machine that keeps the feature on)
is printed as a `note:` line in any case, and so is the warning that the
agent may still be running with a certificate that works for at most six
hours. Colour and exit codes as for
attach.

- **`--cluster-id ID`** takes every `attach-record.yaml` that `minosctl
  attach --apply` wrote for the cluster into its default directory
  (`~/.local/state/minosd/attach/ID/*/`), as if each were given with
  `--record-file`, and says how many it took and from where. It refuses,
  and changes nothing, when:
  - the cluster of the kube context is not that cluster: detach reads the
    `--cluster-id` the agent's Deployment `minosd-system/minosd-agent`
    (attach's, by its mark) was started with, and it must be `ID`. When
    there is no such Deployment (the agent is gone already), give the
    files with `--record-file`;
  - no record file is found there, or none that a detach has not taken
    already (the directory searched is named);
  - the directory of the cluster, of a run, or a record file belongs to
    another user or may be written by the group or others, or a run's
    directory is a link. On Windows, where minosctl cannot read who owns a
    file, `--cluster-id` is refused: use `--record-file`.

  Only the hub's form of an id is taken; another is wrong usage (exit 2).
  After a detach that ended well, the directory of each run whose record
  file it took is renamed to `<run>.detached`, and a later `--cluster-id`
  takes only what a later attach writes; a run made while detach ran is
  not renamed.

  After a detach that did not finish, the agent's Deployment is usually
  gone already, because detach removes the agent first. That is the normal
  state, and `--cluster-id` is then refused. The run that did not finish
  prints the command to go on, with your cluster files and every record
  file it took, each with `--record-file`; the refusal names the directory
  and the record files in it as well. A record file that attach wrote into a directory
  named with `--out` is not there: give it with `--record-file` too.

- **`--record-file`** names your own copy of the record: a file
  `attach-record.yaml` from the `--out` directory of a `minosctl attach
  --apply`. Give the flag once for every such file of this cluster, not
  only the newest: a later run writes only the machines it decided about
  itself. Detach changes the Talos configuration of a machine only where
  your files and the record in the cluster say the same of it (see
  "The record in the cluster is not enough on its own" above). Without the
  flag detach still removes attach's objects, changes no machine, and exits
  with 1 where a machine holds what attach writes. A file that is given and
  is not such a file (also a pipe or a directory), or two files that say
  different things of one machine, stop detach before it asks the cluster
  anything; the paths are named and nothing of the content is printed.

- **It removes only** the objects the inventory names and the ReplicaSets
  and pods Kubernetes made for the agent's Deployment. The list of names
  and kinds is fixed in the program. Every kind on it lives in a namespace
  but two: the manage mode's ClusterRole and ClusterRoleBinding
  `minosd-agent-manage`, deleted by their kind and name, and only with
  attach's mark. Each other object is deleted by its kind, its name and its
  namespace (`minosd-system`, or `kube-system` for the agent's Role and
  RoleBinding there and the manage mode's), given to `kubectl` as
  arguments. The manage mode's rights go right after the agent's
  Deployment, the bindings first, before the objects of `minosd-system`. Nothing an object
  says about another object (an owner reference) makes detach delete it,
  and no object of another kind or name of the whole cluster is ever named
  to `kubectl`.
- **A name is necessary and not enough.** Once attach's own object is
  gone, anyone can create one under its name, and a Helm release called
  `minosd-agent-eu` gets a ReplicaSet and pods whose names begin like the
  agent's. So detach asks for more than the name:
  - An object under a name of the inventory is attach's only with attach's
    mark, the label `app.kubernetes.io/managed-by=minosctl`, which attach
    puts on everything it creates. Two exceptions. The three objects the
    agent's own account may update (its Secret for the hub, its Secret for
    the digest key, its Lease) are attach's by kind and name alone: the
    account writes their labels, so a label on them proves nothing, and
    detach removes them whatever they carry. And the Secret
    `minosd-agent-talos-secrets` is made by
    Talos, which puts no label on it. It is attach's while attach's own
    Talos ServiceAccount of that name, with the mark, is in the namespace
    and the Secret names it as its owner, as Talos writes it.
  - A ReplicaSet or a pod is the agent's only with the name Kubernetes
    generates for attach's Deployment (`minosd-agent-<hash>`,
    `minosd-agent-<hash>-<5 characters>`), with the labels attach gives
    the agent's pods (`app.kubernetes.io/name=minosd-agent`,
    `app.kubernetes.io/part-of=minosd`) and with `pod-template-hash` equal
    to the hash in its name. A pod whose ReplicaSet is gone keeps all of
    that.
  - Anything else under such a name, or under one that begins with
    `minosd-agent-`, is listed as not attach's with the reason, is left,
    and keeps the namespace. Detach never says of it that the agent may be
    running, and prints no command that deletes it.
- **What is left of that limit.** A ReplicaSet or a pod that someone names
  and labels exactly like one Kubernetes made for the agent, or an object
  under a name of the inventory on which someone put attach's mark, cannot
  be told from attach's own, and detach deletes it. The other way round:
  a pod of the agent from which someone who may update pods took one of
  those labels is no longer taken for the agent's. Detach leaves it, keeps
  the namespace, exits with 1 and tells you to look at it; it does not say
  that the agent may be running. The agent's own account cannot do that:
  its Roles give it no right on a pod or a ReplicaSet. It can write the
  labels of the three objects it may update, which is why detach does not
  go by their labels; a Secret or a Lease of someone else under one of
  those three names would be deleted with them.
- **A label makes no object attach's either.** Attach puts
  `app.kubernetes.io/part-of=minosd` on what it creates, and so may
  anything else: the hub's own Helm chart puts it on every object of a
  release. An object in `minosd-system` that carries it, or carries
  attach's mark, and is not named by the inventory is listed as not
  attach's and left, like any other.
- **Detach is done when the namespace is gone.** While the namespace
  attach created is still in the cluster, with attach's labels and the Pod
  Security label attach set, the cluster is not as it was before attach.
  So whenever the namespace stays, for whatever reason, detach exits with
  1, does not say "Detached", says what keeps the namespace, and prints
  what you can do. Where objects that are not attach's keep it, that is
  one of two things: take them out of the namespace and run detach again,
  or keep the namespace as your own and take attach's labels off it with
  the `kubectl label` command detach prints, with your kubeconfig and
  context. See "Do not install the hub into `minosd-system`" below.
- **What the cluster says is read as JSON** and taken as hostile. A name is
  given to `kubectl`, or printed as it is, only when it is made of
  lower-case letters, digits, `-` and `.`; Kubernetes lets a Role be called
  nearly anything, and an object with such a name is never attach's. Any
  other string of the cluster is printed in quotes with its control
  characters written as escapes. Of a Secret only the metadata is asked
  for.
- **In a namespace that does not carry attach's label, detach changes
  nothing.** If `minosd-system` is in the cluster without the label
  `app.kubernetes.io/part-of=minosd`, attach did not create it, or the
  label was taken off. Detach then deletes nothing, removes no finalizer,
  changes no Talos configuration on the word of a record in that
  namespace, and exits with 1. It prints the command that puts the label
  back, for the case that the namespace is attach's after all.
- **The label is read again before every change.** Immediately before
  each delete, each finalizer it takes off and each patch of a machine,
  detach reads the namespace again. Once it sees the label gone, or cannot
  read it, it changes nothing further: no object, no machine, not the
  namespace. It exits with 1 and says where it stopped; with the label
  back, a second run goes on from what is left. Between that read and the
  change there is still a moment, as short as detach can make it.
- **The agent goes first.** Its Deployment is deleted, then every
  ReplicaSet and pod of the agent's own, whether or not something
  still owns it, and they are waited for, so that no agent runs while its
  rights and the Talos feature are taken away. A pod whose ReplicaSet is
  gone runs the agent all the same: detach lists it as the agent's, says
  that nothing owns it, and deletes it itself. In one run detach asks for
  the delete of at most 32 ReplicaSets and pods of the agent. If it
  reaches that number and another is there, something in the cluster makes
  them again: detach says so, deletes no more of them, takes away what the
  agent works with, and exits with 1. The namespace is then read again, and the other objects of the
  inventory are deleted one by one, also one that was not there when
  detach printed its list.
- **A finalizer on an object of the inventory is removed, and detach says
  which, from which object.** A finalizer is a name in
  `metadata.finalizers`; while one is there, a delete of the object does
  not end. Attach puts none on anything. Whoever may update an object can,
  and the agent's account may update its two Secrets and its Lease. Attach
  owns the objects the inventory names, and no program of yours has a
  reason to be asked before one of them goes, so detach takes such a
  finalizer away. It asks for the delete first, without waiting, and
  removes the finalizer second: the API server lets nobody put a finalizer
  on an object that is being deleted, so none comes back. Then it waits.
  It never removes a finalizer from an object the inventory does not name,
  whatever labels that object carries, not from a ReplicaSet or
  a pod of the agent, and never the two finalizers of Kubernetes's own
  garbage collector (`foregroundDeletion`, `orphan`). The dry run
  names every finalizer it finds, says for each object whether detach
  would remove it, and says which objects are already being deleted.
- **An object that does not go does not stop the rest.** If a delete is
  refused or does not end, detach says so and goes on: the other objects,
  then the Talos configuration, then the record. The namespace stays while
  an object of attach is in it. Detach then exits with 1, lists what is
  still there, and prints `kubectl` commands for each: one that shows what
  holds it, one that removes its finalizers, one that deletes it. The
  commands name the kubeconfig and the context of that run and are quoted
  for a shell. Run detach again afterwards.
- **If the agent itself does not go** (its Deployment cannot be deleted, or
  a ReplicaSet or a pod of its own stays), detach says `THE AGENT MAY
  STILL BE RUNNING`, exits with 1, and never says "Detached" while one of
  them is in the cluster. It still removes the agent's Talos certificate
  and its Roles and puts the Talos configuration back. Stopping there
  instead would leave a running agent with `os:admin` for as long as nobody
  looks. The account of a pod that is left has lost the Roles attach gave
  it, and the Talos certificate the pod holds is a copy like any other: it
  works until it expires, at most six hours (see "What stays, and why").
- **A pod on a node that does not answer** stays, being deleted: Kubernetes
  keeps it until the node says that its containers have stopped, and
  nothing in the cluster can tell whether they still run. Detach says
  exactly that, run after run. Bring the node back, or switch the machine
  off. `kubectl delete pod ... --grace-period=0 --force`, which detach
  prints for this case, takes the pod out of the API without the node's
  word: on a node that is only cut off, the container may keep running,
  with a certificate that works for at most six hours after the Talos
  configuration was put back, and detach then reports a clean cluster,
  because nothing in the cluster shows that pod any more. Detach does not
  do this itself. A pod that a finalizer holds is left as well: the
  finalizer is some program's of yours.
- **The Talos configuration** is put back as described under "The feature
  before attach, and after detach". Each machine and the record are read
  again immediately before the machine's configuration is changed; what is
  there then decides. After the patch the configuration is read back and
  must be what the record says.
- **The record goes after the Talos configuration, the namespace last.**
  The namespace is deleted only if it carries the label and holds nothing
  but what Kubernetes puts into every namespace. Anything else in it is
  listed and left alone, and then the namespace stays and detach exits
  with 1.
- **An object that names an object of attach's as its owner is waited
  for, and never deleted.** Kubernetes's garbage collector removes it some
  time after its owner is gone. Detach waits for that at its end, for at
  most two minutes. What is still there then (an object that a finalizer
  of some program of yours holds, or one that names a second owner) keeps
  the namespace: detach names it, prints a command that shows what holds
  it, and exits with 1. Detach removes no finalizer from it.
- **Only control plane machines are asked** through the Talos API, each on
  its own. Workers have no part in the feature: one that is down, or on
  another Talos line, does not matter.
- **It works on every Talos version.** On a control plane machine of a line
  other than 1.13 and 1.14 (1.15 and later, pre-releases, patch releases
  below 1.13.10) it does the same work, with a `minosctl` whose Talos
  library is of that line or newer (`minosctl version`). It
  says what it could not verify there: that this Talos holds the feature in
  one of the two forms, and that it accepts the patch. If the form is not
  one it knows, or Talos refuses the patch, the machine is left as it was.
- **Where it does not change the Talos configuration back**, detach still
  removes every other object, names the machine and the reason, prints the
  patch to apply by hand, and exits with 1. That is the case for a control
  plane machine that does not answer or whose configuration cannot be read,
  one on a newer line than the Talos library of the `minosctl` at hand
  (use a newer `minosctl`), and one that holds attach's form without a
  record. One case
  is the exception: a machine on which `attach --apply` found the feature
  on exactly as attach writes it, with no record of an earlier attach. Its
  record says that attach changed nothing, so detach leaves it and says
  how to switch it off by hand, and that alone does not make detach exit
  with 1. **The
  record, and the namespace that holds it, stay** while a machine the
  record names is not back as it was: a second run of detach finishes the
  work. A record that is there and cannot be used also stays while a
  machine may still hold what attach wrote (it holds the feature exactly as
  attach writes it, does not answer, or cannot be read), and no run of
  detach will use it: look at it and at the machine, then delete it
  (`kubectl delete configmap minosd-attach-record --namespace
  minosd-system`) and run detach again. Detach prints this command with
  your kubeconfig and context.
- **When a read of the Kubernetes side fails** there is no list, and
  nothing is removed. The same when `kubectl` prints something that is not
  what was asked for, or an object that says it is of another namespace,
  and when the two files turn out not to be of one cluster. One case to know: `kubectl api-resources` fails while an
  aggregated API of the cluster (a metrics server, for one) is unavailable,
  and detach then stops before it removes anything. Bring that API back or
  remove its APIService, and run detach again.

Detaching by hand, without `minosctl`, is six commands: delete the
agent's Deployment, then the manage mode's ClusterRole and
ClusterRoleBinding and its Role and RoleBinding in `kube-system`, then the
namespace, then the agent's Role and RoleBinding in `kube-system`, then
apply the detach patch. They
are in [detach by hand](#detach-by-hand), with what to do when the
namespace does not go.

## How this is checked

- The files `minosctl attach` writes are pinned byte for byte for both
  lines, and every value given on the command line is read back from the
  parsed manifests.
- **Every form the feature can have before attach is pinned in a file**
  (`internal/attach/testdata/golden/forms/`), on Talos 1.13, on Talos 1.14
  and across an upgrade from 1.13 to 1.14 between attach and detach: the
  patches of each call that changes a configuration, the record, and the
  configuration after detach, which must be the one before attach.
- **`minosctl` does every command itself, and only those.** The model of a
  cluster the tests run against answers the commands of attach, detach and
  the switch of the mode in the words of `kubectl` and `talosctl`; every
  command it is given must be one `minosctl`'s own runner takes, or the test
  fails. The runner is tested on its own for what it prints for each read,
  for refusing any other command before a request, for going on past a
  refused object as `kubectl apply` does, for never putting the join token
  into an error, and for refusing a patched configuration that differs from
  the machine's in more than the feature (with Talos's own patcher, on
  generated configurations of 1.13 and 1.14). The one-time link is fetched
  only after the yes, checked by its pin, never redirected, and a served
  manifest with anything changed in it is refused.
- **The agent's rights are pinned rule by rule**: every rule of its two
  Roles in `minosd-system` names its objects and allows `get` and `update`
  only (`get` alone on its Deployment); its one Role in `kube-system` allows
  `list` of `apps` `deployments` and `daemonsets` and nothing else; each RoleBinding
  refers to a Role of its namespace by kind, group and name, every object
  a Role names is created by the manifest, and created empty, with a
  name, a namespace and attach's three labels as its only metadata. The
  inventory names no object as created by the agent.
- Attach, detach and the dry run are tested against a model of a cluster
  on every change. Attach run again over what an earlier version left
  replaces the Role that allowed `create`, also when another field manager
  owns its rules, and creates the two objects or keeps them with what they
  hold; it stops when the cluster says the account may still create, and
  when an object it does not force was written by someone else; without a
  record it refuses an object of the agent's that holds something. Detach
  deletes the inventory and nothing else: the model fails a test when the
  namespace is deleted while anything but what Kubernetes puts into every
  namespace is in it. Foreign objects are left alone, a machine changed
  since attach is left alone, a cluster without a record keeps its Talos
  configuration, a record cannot switch the feature on, and no command
  ever carries the join token. The model has finalizers, objects that are
  being deleted, owners, and a delete that does not end: detach removes a
  finalizer from each kind of object the inventory names and from no
  other, goes on past an object it cannot remove, puts the Talos
  configuration back all the same, and says what is left. What the model
  says about objects it says as `kubectl` does, as JSON written from
  values, so that a name, a label, a finalizer or an owner reference of
  the model can be any string. A table of hostile strings (tabs and
  newlines that form lines of a listing, quotes, shell syntax, terminal
  escape sequences, very long values) is put into every place the agent's
  account can write and into every name someone with rights in the
  namespace can choose; after each, the objects that are not attach's must
  be untouched and nothing printed may carry a control character or the
  string unquoted. In the model a pod that is being deleted is there until
  its node has stopped it, or for good on a node that does not answer, and
  an object whose owner is gone is there until the garbage collector comes
  by: an agent pod without an owner must be listed as the agent's, deleted
  by detach, and keep detach from ending clean while it is there. The
  model keeps the two forms apart, merges a patch into what is there as
  `talosctl` does (the model is written by hand; the forms of the field
  that are on before attach, and the document as a prior form, were not
  tried on a cluster), takes the patches of one call together or not at all,
  and refuses the document next to the field as Talos 1.14 does.
- The machine configuration the model returns carries a marker in every
  place around the feature. No report, listing, error, file, record or
  argument of a command may contain it.
- `make stand-check` runs on real Talos clusters of both lines: the dry
  run, which may issue reading commands only, and attach followed by
  detach, once with a configuration that does not mention the feature and
  once with each of four forms of the switched-off field: `enabled: false`,
  the empty field (`{}`), `enabled: false` with lists of its own, and lists
  without `enabled`. After detach each machine must hold the feature in
  exactly the form it held before attach. A snapshot of every Kubernetes
  object and of every machine's parsed configuration taken before attach
  must equal the one taken after detach, except for exactly the objects of
  the table "stays after detach"; the Leases of `minosd-system` are part
  of it, the Leases of other namespaces are not, because they are renewed
  every few seconds whatever attach does. While attached, the cluster
  itself is asked what the agent's account may do, and an answer that is
  neither yes nor no fails the run. Creating a Secret, a ConfigMap and a
  Lease is tried twice: as an account that may, which must work, and with
  the agent's rights, which the API server must refuse as forbidden. With
  the forms of the switched-off field the cluster first gets what an
  earlier version left. With two of them that is an attach by hand: no
  record, the earlier Role applied with plain `kubectl apply`, and a Secret
  and a Lease the agent made and filled under it; attach must refuse each
  of the two by name and change nothing, and after they are deleted take
  the Role from the other field manager. With the other two it is an
  `attach --apply`: the record, the earlier Role, and the same two
  objects, which attach must keep with what they hold and say so. Attach
  run again must leave what the agent wrote. Then the agent's three
  objects are changed with the agent's own rights: a finalizer on each,
  the garbage collector's two next to it, labels that are not attach's, a
  Secret marked immutable with a value of 640 kB, and with two of the
  forms an owner reference that makes the delete of the Deployment wait
  for a Secret a finalizer holds. With the agent's rights again, the
  agent's Secret gets an owner reference whose name is written as lines of
  a listing that name a ClusterRole, a Namespace and a ConfigMap of the
  test's own as attach's; after detach all three must be there, unchanged.
  Then each of the agent's two pods is held by a finalizer and their
  Deployment and ReplicaSet are deleted without them (with two of the
  forms so that the pods run on and name no owner, with the others so that
  they name a ReplicaSet that is gone): detach must say that the agent may be running
  and end with an error, with everything else of attach removed and the
  Talos configuration back. The test has also put objects of a hub, with
  the labels of the hub's chart, into `minosd-system`, and two workloads
  of yours whose names begin like the agent's (a Deployment
  `minosd-agent-proxy` with its ReplicaSet and pod, and a bare pod
  `minosd-agent-debug`). After the pod is let go, a second run must
  remove what is left of attach, leave those objects as they are, not
  say that the agent may be running, and end with the error of a kept
  namespace whose way out deletes and changes nothing. Once they are
  removed, a third run must end clean and leave nothing, and the
  snapshots must agree. What bounds
  the agent is read back from the real API server and compared with the
  file. In the parsed configuration an empty list or map is no
  difference, as Talos writes or omits them, except the empty field
  `kubernetesTalosAPIAccess: {}`, which is one of the forms. No object
  may carry a label, annotation or finalizer of minosd afterwards.
  A fault can be planted for the checks to catch: a label on an object of
  yours, a record changed to lie about the form (whichever form was there),
  or a machine that does not exist in the last `talosctl health` of the
  run. The run must then fail, and its log names the check that caught the
  fault; a fault that none of the checks meant for it caught fails the run
  by name. It is not part of `make check`: it needs the clusters.
- `make stand-upgrade` attaches a cluster of virtual machines on Talos 1.13,
  upgrades its control plane to Talos 1.14 with `talosctl upgrade`, and
  detaches it there. The feature must be back in the form it had, and no
  object may carry a mark of minosd; the whole snapshot is not compared,
  because the upgrade changes it. It leaves the control plane on 1.14.
- `make stand-upgrade-after-detach` attaches and detaches a cluster of
  virtual machines on Talos 1.13, with every check of `make stand-check`,
  and then upgrades every machine to Talos 1.14 with `talosctl upgrade`
  alone: no `minosctl`, no hub, nothing of minosd in the cluster. The
  cluster must then pass `talosctl health`, every machine must be on 1.14
  and the feature in the form you gave it. An upgrade planted to install
  the version the machines already run must fail at the check of the
  versions. It leaves the cluster on 1.14.
- `make stand-e2e` goes the whole way once, on a cluster of virtual
  machines, with the hub and the agent's own image. It starts a registry
  that lives for the test and the hub, the registry and the hub's agent
  link on the address the test's machine has in the cluster's network
  (the hub's API on the loopback address), and has the image built into that
  registry: it must be the image `make agent-image-build` built and
  checked. Every machine gets a `RegistryMirrorConfig` document for that
  address, so that it pulls from there over plain HTTP. The test signs in
  to the hub as a person does, at an identity provider that runs in the
  test, creates a token of the role operator, and calls the API with it:
  it creates the cluster and a join token, and runs `minosctl attach
  --apply` with the token's file. It waits until the API shows what the
  agent observed and holds it against what `talosctl` and `kubectl` read
  directly: the machines with their addresses and roles, the Talos version
  of each, the kubelet's and the Kubernetes version, readiness, the health
  after `talosctl health` passed, and the number of etcd members. Then the
  agent's Deployment must be two pods of a rolling update, both running,
  on different machines. Then it deletes the pod that holds the agent's
  Lease at least five times, at least twice on each machine (cordoning
  the holder's machine for the delete in the observe mode, so that the
  replacement goes to the other one): the hub must never show the cluster
  detached (a restart says no goodbye), and must show a report of the
  new holder within 15 seconds of each delete. With `make
  stand-e2e-drain`, a worker that runs one of the agent's pods is then
  rebooted with `talosctl reboot --drain`: the reboot must not wait on the
  agent's pods, the hub must show the cluster connected throughout, a
  report must come within two minutes of the reboot, and the two pods
  must run again. Then `minosctl
  detach` runs with the record file, the hub must show the cluster
  detached within 30 seconds of its end (the agent's goodbye), and the
  checks of
  `make stand-check` after a detach follow: the snapshot before attach
  must equal the one after, and no object may carry a mark of minosd. The
  cluster is deleted in the hub. At the end the image is removed from the
  machines, the mirror document from their configuration, the registry
  and the hub with its files, and the cluster is compared with a snapshot
  taken before the test changed anything. Neither token may be in the
  hub's log, in its store or in the agent's log, and no log or output of
  a tool is printed before it was held against both. Three faults can be
  planted: a Talos version no machine runs in what the test expects, the
  mirror left in the configuration, and the join token in what the test
  read of the agent's log; the run must fail, and a fault counts as
  caught only when the check names what was planted. It was seen passing
  on two stands of two virtual machines each (one control plane, one
  worker), on Talos 1.13.12 and on 1.14.5, and the view was there 4 to 7
  seconds after `minosctl attach` began. It runs one prior form (the
  feature not in the configuration) and holds the view against the
  cluster once. It is not part of `make check`.

  Every such run also reads the cluster's keys from the owner's side at
  its start (the CA keys, the service account key, the cluster secret and
  the tokens, in memory only) and scans the hub's store and log, the
  agent's log, what `minosctl` printed and what the API answered for them
  in several encodings; a fourth plant puts a piece of the Kubernetes CA
  key into what the test read of the agent's log
  ([the stand checks of a lost store](design/wipe-stand.md#the-scan-for-the-clusters-key-material)).

  A run that is interrupted (`SIGINT`, `SIGTERM`, `SIGHUP`), or that
  comes within twelve minutes of its time limit (an hour for each line),
  tries to clean up before it fails; `make stand-e2e` runs the test
  binary itself for that, because the `go` command kills a test it
  interrupts. That
  cleanup has not been seen working on a stand: after any run that did
  not end by itself, check the list below. A run that is killed outright
  (SIGKILL, a machine that goes down) cleans up nothing. What a run can
  leave on the test's machine and in the stand, and how each goes:

  1. the hub: a process `minosd` started from `tmp/_store/minosd`, which
     listens on the stand's network. On Linux it ends with the test; if it
     is still there, end it by its process id;
  2. the directory `minosd-stand-e2e-*` under the temporary directory of
     the run, with the join token, the key of the test hub's link CA, its
     store and `attach/attach-record.yaml`. Detach first (step 3), then
     remove it;
  3. the agent in the cluster: `minosctl detach` with the stand's files
     and `--record-file` of that `attach-record.yaml`. If the file is
     gone, detach prints the patch to apply by hand;
  4. the container `minosd-registry-<8 hex digits>`: `docker rm --force
     --volumes`. The next run refuses to start while one is there;
  5. the document `RegistryMirrorConfig` named for the test machine's
     address and a port, in the configuration of every machine: `talosctl
     patch machineconfig --mode=no-reboot` with the same `apiVersion`,
     `kind` and `name` and the line `$patch: delete`. The next run refuses
     to start while one is there;
  6. the agent's image on the machine its pod ran on: `talosctl image
     list` shows it under that same address, `talosctl image remove`
     takes it away.

- `make stand-wipe` is the run of `make stand-e2e` with the hub's store
  lost twice before the detach, once with the link CA's files kept and
  once with them lost: each time the cluster is detached with the owner's
  record, attached to the new hub, and the view the API shows must be the
  view before the loss, less the hub's own ids and times
  ([design](design/wipe-stand.md)).

## Limits

- **Agent images by digest.** A release publishes
  `ghcr.io/minosfleet/minosd-agent` and `ghcr.io/minosfleet/minosd-agent-manage`;
  `make agent-image-build` and `make agent-manage-image-build` build them
  locally (the manage image is the same command with the tag `manage`).
  `--agent-image` and `--agent-manage-image` take either, pinned by digest. A cluster attached through a hub's one-time link has no
  `manage.yaml`: run `minosctl attach` with the same `--cluster-id`,
  `--hub-url`, `--hub-ca-file` (the certificate in the ConfigMap
  `minosd-system/minosd-agent-hub`, or saved by `minosctl link-ca`),
  `--agent-image` (the image of the
  Deployment `minosd-agent`) and the line, any `--join-token-file` (only
  its path is checked, and only `manage.yaml` of that run is applied), and
  `--agent-manage-image`. `make stand-check` runs a pause image in its place;
  `make stand-e2e` runs the agent's own. The agent keeps its
  key and certificate for the hub in the Secret `minosd-agent-link` and
  holds the Lease `minosd-agent` ([the agent](agent.md)); the pod has no
  volume it can write, and a pod that is replaced reads its identity from
  the Secret. A manifest written before this version still passes
  `--state-dir` and mounts a memory volume for it: the agent of this
  version refuses that argument, so write the manifest again with this
  version's `minosctl attach`.
- **Without its Secret or its Lease an agent that uses them does not
  work**, and cannot make them: if one of the two is deleted by hand, apply
  `agent.yaml` again. Nothing else in the cluster depends on either.
- **What bounds the agent.** Two different things, and only the first is
  enforced by your cluster.
  - *Its Kubernetes account* is bound by three Roles: `get` and `update`
    on its Secret and its Lease, `get` on its own Deployment (to tell a
    detach from a restart), each by name, in `minosd-system`; and `list` of
    the Deployments and DaemonSets of `kube-system`. The API server refuses
    everything else, whatever the agent's code does. The `list` is the
    whole object as far as the cluster is concerned: that the agent asks
    only for the Table without the objects is its code, not a bound of the
    cluster, and whoever holds the agent's ServiceAccount token can list
    those Deployments and DaemonSets whole, the values of their environment
    included.
  - *Its pod* also holds a Talos certificate with the role `os:admin`.
    Talos has no narrower role that can read a machine configuration.
    With `os:admin` a program can do to a machine whatever the Talos API
    allows, which includes reading the cluster's keys. What the agent does
    with the certificate is held by the agent's code alone, at the version
    you pin by digest. The Role does not limit a pod that misuses it, and
    "the agent can create nothing" (in the manage mode: nothing but Events)
    is true of the account, not of such a pod.
- **What `update` lets the account do to its own three objects.** `update`
  reaches the whole object, not only what the agent is meant to write. On
  the Secret `minosd-agent-link`, the Secret `minosd-agent-digest-key` and
  the Lease `minosd-agent`, and on nothing else, the account can write any
  content up to the size Kubernetes allows, change or remove labels and
  annotations, set owner references and finalizers, and mark a Secret
  immutable. It cannot rename or create them, and a delete call is
  refused. It can make one go all the same: an object that names an owner
  which does not exist is deleted by Kubernetes's garbage collector within
  seconds (seen on Kubernetes 1.36.3). The agent then has no Secret or
  Lease until `agent.yaml` is applied again. Detach copes with each of
  these (see "`minosctl detach`"); a Secret marked immutable cannot be
  filled again and has to be deleted and created anew with `agent.yaml`.
- **Tried on clusters with one control plane machine**: Talos 1.13.12 and
  1.14.5 in containers, and for the upgrade virtual machines taken from
  1.13.12 to 1.14.5 with `talosctl upgrade`, once while attached and once
  after detach. While attached, the field attach wrote on 1.13 was still
  the field on 1.14, and detach put back an `enabled: false` that was
  there before attach. The change is applied to
  every control plane machine, one after the other; more than one is
  covered by the model only.
- **Attach by hand writes no record.** `minosctl detach` then removes the
  objects, leaves the Talos configuration as it is, and exits with 1 where
  the feature is on as attach writes it. Undo it with the patch of
  `STEPS.md`. `attach --apply` run later on such a cluster does not mend
  this: it records that attach changed nothing, and detach then leaves the
  feature on (see "A cluster attached with an earlier version").
- **On a first attach, what is already in a namespace that carries
  attach's label is taken over**, except the three objects of the agent's
  when they hold something. Attach writes the fields of its manifests and
  does not look at what else such an object already holds. Whoever can
  create that namespace and put objects into it before you attach can
  already do more than that in your cluster; look at the namespace first
  if it exists and you did not make it.
- **Detach needs every `attach-record.yaml` to change a machine.**
  Whoever may change a ConfigMap in `minosd-system` may change the record
  in the cluster, so detach acts on it only where your files agree. Given
  all of them, a changed record makes detach stop with exit code 1 and
  leave the machine to you. If a file is lost, the Talos side of detach
  for its machines is by hand: the delete patch is printed, and a field of
  your own from before attach is yours to write back.
- **A feature you hold yourself in exactly attach's form keeps detach
  from ending clean.** Attach cannot tell it from its own change and
  writes nothing of it into your file, so detach leaves the machine, keeps
  the record and the namespace, and exits with 1 for as long as the
  machine holds that form.
- **Two files that differ about a machine are both refused.** Detach
  names the two files and the machine: look at both, and give the one that
  is right about that machine.
- **The record file is tied to a cluster by machine names only.** A file
  of another cluster whose control plane machines have the same names and
  the same history says the same and is accepted.
- **A cluster attached with an earlier version keeps the old Role**, which
  allows the agent's account to create Secrets and Leases in
  `minosd-system`, until attach is run again (see "A cluster attached with
  an earlier version"). Until then the cluster does not stop a misbehaving
  agent from creating another Secret or Lease there. One under a name
  the inventory does not have keeps the namespace: detach names it, leaves
  it, and exits with 1 until you have removed it.
- **Do not install the hub into `minosd-system`.** That namespace is the
  agent's, on every cluster you attach, also on the cluster the hub runs
  on. Attach refuses a namespace `minosd-system` that holds a hub already.
  If a hub is installed into it after attach, `minosctl detach` removes
  attach's objects and the record, puts the Talos configuration back,
  leaves every object of the hub untouched, whatever its release is
  called, and the namespace with them, and exits with 1: it says that the namespace is kept because of objects
  that are not attach's. The namespace then still carries attach's two
  labels and enforces the Pod Security Standard "restricted". Either move
  the hub to a namespace of its own (`docs/install.md` uses `minosd`) and
  run detach again, or keep the namespace and take attach's labels off it
  with the command detach prints. Without the label the namespace is
  yours: detach changes nothing in it, and a later attach refuses it while
  it exists. A version of `minosctl` before this one deleted such a hub's
  Deployment, NetworkPolicy and ServiceAccount, and any Secret, ConfigMap,
  Role or RoleBinding that carried the chart's labels, on detach: it took
  every object with that label for attach's.
- **Your own configuration, applied again while attached, wins.** If you
  apply a machine configuration of your own to a control plane machine
  while the cluster is attached, attach's change is gone with it and the
  agent gets no new certificate. Detach then finds the machine as it was
  before attach, or changed, and leaves it. On Talos 1.14 a patch that adds
  the field of 1.13 is refused while attach's document is there.
- **A configuration that `minosctl` cannot write down is refused, not
  attached**: the field with a key this version does not know, or with a
  role or namespace that is not a plain name.
- **Two things about the form are not kept.** An empty list
  (`allowedRoles: []`) and a list that is not there are the same to Talos
  and to the record. And between attach and detach the stored file is
  rewritten, as by any change through the Talos API (see "What stays, and
  why").
- **A Talos line after 1.14 may drop the field.** If the record says a
  switched-off field was there and the machine's Talos no longer takes it,
  the patch fails, the machine is left with attach's form, and detach says
  so; remove it by hand.
- **While the feature stays on after detach** (because it was on before, or
  detach did not change it back) and still lets `minosd-system` in, whoever
  may create a namespace of that name in the cluster can get `os:admin`
  through a Talos ServiceAccount there. Detach prints this.
- **Talos ServiceAccounts of others** are named by detach and do not stop
  it: what attach writes lets in `minosd-system` alone, so one in another
  namespace was never served by it. One that someone put into
  `minosd-system` loses its certificate when detach puts the machines back.
- **Two clusters on the same addresses with the same node names** cannot
  be told apart by the check of the two files.
- **The NetworkPolicy** is enforced only if the cluster's network plugin
  enforces policies. It allows no connection in and does not limit
  connections out. What attach reads back is the object, not what the
  network does.
- **`kubectl`.** Both commands were tried with `kubectl` 1.37.1. They name
  every kind to it with its version and group (`secrets.v1.`,
  `deployments.v1.apps`), and ask it to print the metadata of Secrets as
  JSON through a JSONPath expression. A `kubectl` that prints that in
  another form, or does not know such a name, makes attach and detach stop
  at their first read, before they change anything.
- **Reading the bounds back is a comparison at one moment.** Whoever may
  change the agent's ServiceAccount, Roles, RoleBindings or NetworkPolicy
  can change them after attach has compared them. Run attach again to
  compare again.
- **A cluster that adds fields to these objects by itself** (a controller
  that puts a pull secret on every ServiceAccount, for one) makes attach
  stop at the comparison, every time. Exempt `minosd-system` from it.
- **An object in `minosd-system` that names an object of attach's as its
  owner** and is of a kind attach does not create (a network plugin's
  record of a pod, for one) is not deleted by detach. Kubernetes removes it
  with its owner, and detach waits up to two minutes for that. If it is
  still there then, the namespace stays, detach lists it and exits with 1;
  run detach again. This was not tried on a cluster that has such objects.
- **The requests and the memory limit** of the agent's container are
  starting values; they were not measured.
- **Deleting the hub's record of the cluster** is a call to the hub's API
  and not part of these two commands.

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
talosctl --talosconfig FILE -n CONTROL-PLANE-ADDRESS \
    patch machineconfig --patch @talos-detach-patch.yaml --mode=no-reboot
```

The Deployment goes first, while the agent's Role is still there: the agent
sees its own Deployment being deleted and says goodbye to the hub, which then
shows the cluster as detached. Deleting the namespace alone ends the agent
before its Deployment is marked as going, so the agent takes it for a
restart and the goodbye is lost. The second and third delete the manage
mode's ClusterRole and ClusterRoleBinding, which belong to no namespace,
and its Role and RoleBinding in `kube-system`, only where they carry
attach's mark, before the namespace and the agent's ServiceAccount go; a
cluster that was never in the manage mode has none, and the commands pass.
The fourth deletes everything in the namespace, also the record of attach
and anything of your own you put there. The fifth deletes the agent's
Role and RoleBinding in `kube-system`, which are not in the namespace and
do not go with it; an attach of an earlier version did not create them,
and `--ignore-not-found` lets the command pass then. The detach patch is
`talos-detach-patch.yaml` of `minosctl attach`, or the one the API gives
(`GET /api/v1alpha1/talos-access-patches`). A node a stopped upgrade left cordoned stays so: detach does
not uncordon nodes (`kubectl uncordon NODE` does). Skip the sixth if the
feature was on before you attached, or if anything else in the cluster uses
"Talos API access from Kubernetes". Use a `talosctl` of the cluster's Talos
line or newer: an older one cannot read the configuration of a newer Talos
and changes nothing.

**If the namespace does not go**, something in the namespace is held
by a finalizer: a name in `metadata.finalizers` that makes Kubernetes keep
an object until whoever put the name there removes it. Attach puts none on
anything; the agent's account can put one on its two Secrets and its Lease.
Do not wait for it: run the talosctl command now, in another terminal. It
does not depend on the first, and it is the one that ends the agent's Talos
role. Then find what is held:

```sh
kubectl --kubeconfig FILE --context NAME --namespace minosd-system \
    get secrets,leases.coordination.k8s.io,configmaps,deployments.apps,pods \
    -o custom-columns=KIND:.kind,NAME:.metadata.name,DELETED:.metadata.deletionTimestamp,FINALIZERS:.metadata.finalizers
```

For each object that shows finalizers, and only if no program of yours
waits for them, remove them; the object then goes at once, and the
namespace after the last of them:

```sh
kubectl --kubeconfig FILE --context NAME --namespace minosd-system \
    patch secret minosd-agent-link --type=merge -p '{"metadata":{"finalizers":null}}'
```

`minosctl detach` does the same for the objects the inventory names, also
on a namespace that is already being deleted, and lists what else is held.

A pod of the agent (`minosd-agent-<hash>-<5 characters>`) that is still listed after the
namespace was asked to go, with no finalizer on it, waits for its node. See
"A pod on a node that does not answer" under "`minosctl detach`" before you
delete it with `--force`. Do not remove finalizers from the agent's
Deployment or ReplicaSet to hurry them: they then go without their pod,
which keeps running until it is deleted itself.

The patch for a cluster attached on Talos 1.13, also after it
was upgraded to 1.14, is

```yaml
machine:
  features:
    kubernetesTalosAPIAccess:
      $patch: delete
```

and for a cluster attached on Talos 1.14

```yaml
apiVersion: v1alpha1
kind: KubeTalosAPIAccessConfig
$patch: delete
```

If your configuration held the field before attach (`enabled: false`, or
lists of your own), `attach-record.yaml` says in which form; write it back
after the delete.

An agent installed from another manifest is removed by deleting by that
same file with kubectl; check that manifest for objects outside the
namespace, which deleting the namespace does not remove.

Compare what is there before and after:

```sh
kubectl get all,serviceaccounts,secrets,configmaps,leases,roles,rolebindings,networkpolicies -n minosd-system
kubectl get clusterroles,clusterrolebindings,customresourcedefinitions -o name | grep -i -e minosd -e talos.dev
```
