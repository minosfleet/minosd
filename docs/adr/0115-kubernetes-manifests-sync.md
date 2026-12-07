# 0115. A Kubernetes upgrade request ends with the sync of the bootstrap manifests, done by the manage agent as `talosctl upgrade-k8s` does it

Date: 2026-12-07

Status: accepted. Amends [ADR-0111](0111-kubernetes-upgrade-requests.md)
and [ADR-0113](0113-kubernetes-upgrade-engine.md); builds on
[ADR-0114](0114-upgrade-step-mode.md).

## Context

A Kubernetes upgrade request moved the image fields of every machine and
ended there: kube-proxy's DaemonSet, CoreDNS, flannel and their RBAC stayed
on the old version until the owner ran `talosctl upgrade-k8s --to X`
(ADR 0111). Talos renders these bootstrap objects on each control plane
from its own configuration and applies one only when it is absent, so a
change reaches the cluster only by a sync. `talosctl upgrade-k8s` (Talos
1.13 and later) syncs them by server-side apply through Sidero Labs'
go-kubernetes library: Talos's field manager `talos`, an inventory in the
ConfigMap `kube-system/talos-bootstrap-manifests-inventory`, adoption of
objects no inventory holds, a prune of what the inventory holds and Talos
no longer renders, ConfigMaps and Secrets applied before the workloads
that read them, then a wait for readiness. Before a minor step it runs
pre-checks: flags and admission plugins the target removes, on the control
planes' static pods and the kubelets, and objects of API versions it
removes.

What the sync reads holds the cluster's kubelet bootstrap token (a Secret
Talos renders) and whatever the owner's inline manifests hold, and applying
Talos's RBAC needs rights close to cluster-admin. The manage mode already
lets whoever controls minosd change the cluster's configuration; the agent
already holds the cluster's secrets in memory there.

## Decision

- **The sync is the request's last step.** Once every machine ended done or
  at the version, the agent reads the `controlplane` Manifest resources of
  a control plane it has just read to run the target in every component
  and applies them with go-kubernetes's `ssa` package exactly as
  `talosctl upgrade-k8s` does (the options above), then waits for the
  objects it created or changed to be ready (but Secrets and ConfigMaps,
  which the library's status poller would read by listing every one of the
  namespace), failing on the first that fails. A control plane whose
  rendered kube-proxy DaemonSet is not at the target, or that does not
  give its manifests, is passed over for the next one; each read of a
  control plane is bounded to the agent's read timeout, and since every
  attempt reads every control plane, one that does not answer ends each
  attempt `manifestsUnread`. So that this cannot be every
  control plane, the image step sets a kube-proxy field that is not set to
  `registry.k8s.io/kube-proxy` at the target, as `talosctl upgrade-k8s`
  does on every upgrade (unset, Talos renders kube-proxy at its own default
  version); a configuration that disables kube-proxy renders none and is
  left alone. Each stage of the apply waits
  at most five minutes, as `talosctl`'s default. The readiness wait is
  five minutes and 15 seconds for each member of the cluster, and the
  whole sync ten minutes and 15 seconds a member: kube-proxy and flannel
  roll their pods one node at a time, so a fixed bound (`talosctl` waits
  five minutes whatever the size) would fail an ordinary upgrade of a
  cluster beyond a few dozen nodes. The library waits for the CRDs and
  ClusterRoles it applies first on a context of its own, so neither the
  sync's bound nor the end of the agent's Lease cuts that wait short: the
  sync can end up to five minutes after either, reading those objects in
  that time and writing nothing. The library is used as it is.
- **Its own step.** Reports carry `manifests` (`pending`,
  `syncingManifests`, `done`, `failed`, `skipped`, with a word of a closed
  list and the control plane's address). In step mode the run pauses before
  it and names the step `manifests` with that control plane; the pause
  after the first worker does not apply. A call-off before it begins skips
  it (`canceled`); once begun it runs to its end. A takeover runs it again.
- **A failed sync leaves the machines done.** The request ends `failed`
  with the new reason `manifestsSyncFailed`; `talosctl upgrade-k8s --to X`
  finishes it. The hub takes that end only when every machine is done and
  the sync, as reported or as the hub kept it from an earlier report, is
  failed or skipped; an end `done` of a Kubernetes request only with the
  sync done; and an end on a machine only with no sync done or running.
- **Checks before any machine changes**, on every Kubernetes request: every
  member runs Talos 1.13 or later (`talosTooOld`); every control plane
  gives its manifests (`manifestsUnread`) and all render the same objects
  by kind, namespace and name (`manifestsDiffer`); what they render and
  the entries of Talos's inventory are of the kinds the sync applies
  (ConfigMap, Secret, ServiceAccount, Service, Deployment and DaemonSet in
  `kube-system`; ClusterRole, ClusterRoleBinding and
  CustomResourceDefinition), and what the sync would prune holds no
  CustomResourceDefinition, or the request is refused
  `manifestsOutsideSync`. The sync reads all of it again right before its
  apply and refuses the same way. On a minor step the library's pre-checks pass
  (`removedFlagsInUse`, `removedKubeletFlagsInUse`, `removedApisInUse`,
  `preCheckUnread`, or `pathRefused` for a step the library does not know).
  A patch step runs no pre-check.
- **Rights, exactly what the library calls.** A test runs the sync through
  the agent's own constructor against an API server that records every
  request, and holds the requests and the rights equal, both ways.
  - A Role and RoleBinding `minosd-agent-manage` in `kube-system`: get,
    create, patch and delete of ConfigMaps, Secrets, ServiceAccounts,
    Services, Deployments and DaemonSets (a server-side apply that creates
    an object is also a create); list of the kinds whose readiness is
    waited on and of ReplicaSets; update of the ConfigMap
    `talos-bootstrap-manifests-inventory` alone.
  - The manage mode's ClusterRole: get, list, create, patch and delete of
    ClusterRoles and ClusterRoleBindings; escalate and bind on
    ClusterRoles; get, list, create and patch of CRDs (no delete: the sync
    never prunes one); get of the namespace `kube-system` alone; list of
    the objects of API versions a supported minor step removes
    (`podschedulingcontexts.resource.k8s.io`, `workloads` and `podgroups`
    of `scheduling.k8s.io`).
  - These are close to cluster-admin (escalate and bind let the account
    grant itself any right) and are said so in the template, in the plan
    `minosctl manage on` asks yes to, in its help, in the console and in
    the docs. `manage off` and detach remove the Role and RoleBinding with
    the ClusterRole and its binding, the bindings first; detach removes
    them before the objects of the agent's namespace. The agent asks for
    these rights at the start of a Kubernetes request only; a Talos
    request does not need them.
- **Nothing of an object leaves the sync.** The library's logger and its
  printing are never used; the agent silences the standard logger (the
  library's retry writes errors there), klog and controller-runtime's
  logger, and drops the API server's warnings (they name objects). Its own log says counts, kinds,
  namespaces and names, never a Secret's name (it holds the token's id),
  never a value, a diff or the text of an error, only the error's class.
  The engine hears one word.
- **Only the manage build.** The new package `internal/agent/msync` is
  imported by the manage build only; the observe binary holds none of its
  symbols, of go-kubernetes, fluxcd or controller-runtime, and reads no
  Manifest, StaticPod or KubeletSpec. The sync reads exactly those three
  resources, through the library.
- **The library.** go-kubernetes v0.2.41 (MPL-2.0, 2026-07-15), the
  version Talos 1.14 pins, so that the agent applies as `talosctl` 1.14
  does. Later versions raise the COSI runtime or gRPC, both held back. It
  does not know the step 1.37 to 1.38; such a request is refused
  `pathRefused` until it is raised.

## Consequences

- A Kubernetes request done through the agent leaves nothing for
  `talosctl upgrade-k8s --to X` to apply: its dry run shows no difference.
- **The first sync brings everything Talos changed since the last one**,
  not only the target's versions: on a cluster whose Talos was upgraded
  without `upgrade-k8s`, for example a newer flannel image and the
  architecture affinity removed from kube-proxy and CoreDNS, which restarts
  their pods.
- **Forced ownership:** a field Talos sets that the owner changed by hand
  (CoreDNS's `replicas`) is taken back to Talos's value; fields Talos does
  not set are left as they are.
- **The prune** deletes what Talos's inventory holds and Talos no longer
  renders, never a CustomResourceDefinition: deleting one deletes every
  object of its kind. Talos API access is a document of each control
  plane's configuration, and Talos renders the CRD
  `serviceaccounts.talos.dev` only where it is on; a control plane without
  it would have the CRD, and every Talos ServiceAccount with the agent's own
  credential, pruned. So the renderings of all control planes must be the
  same (`manifestsDiffer` otherwise), a prune that would delete a CRD is
  refused, and the delete the library calls refuses a CRD and anything
  outside the sync's kinds as well. Such a cluster is synced by its owner
  with `talosctl upgrade-k8s`.
- **Only annotated objects are deleted.** The library deletes an object
  of the inventory that carries no inventory annotation (it adopts
  objects no inventory holds). Whose such an object is cannot be told:
  Talos's manifest controller writes objects that already exist into its
  inventory without the annotation, so every bootstrap object of a
  cluster born before Talos 1.13 is unannotated until its first sync, and
  an object of the owner's with a name Talos once rendered looks the
  same. The delete the library calls refuses an object whose
  `config.k8s.io/owning-inventory` is not Talos's inventory: it is kept,
  the agent logs its kind, namespace and name (no name for a Secret), and
  the request ends `manifestsSyncFailed` with `manifestsNotOwned`. This is
  stricter than `talosctl upgrade-k8s --to X`, which deletes it; the
  owner keeps it by taking its key out of the inventory ConfigMap first,
  or with `--manifests-no-prune`.
- A cluster with inline or extra manifests of other kinds or namespaces
  (a CNI installed that way, a Namespace) is refused before any machine;
  its owner upgrades it with `talosctl upgrade-k8s`.
- The agent binaries grow: 61,829,244 to 61,837,436 bytes for
  the observe binary, 77,357,180 to 81,612,924 (4.3 MB, 5.5 per cent more) for the manage binary
  (stripped, linux/amd64).
- The contract grows additively: `UpgradeRequest.manifests`, the step part
  `manifests`, the reason `manifestsSyncFailed`, new machine and refusal
  words.
