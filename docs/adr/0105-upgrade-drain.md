# 0105. The drain of an upgrade: our own eviction loop on client-go, and a ClusterRole of the manage mode

Date: 2026-12-04

Status: accepted. Builds on [ADR-0104](0104-upgrade-engine.md) and
[ADR-0096](0096-agent-update.md).

## Context

The upgrade engine (ADR 0104) cordons, drains and uncordons the node of
each machine through an interface, `Nodes`, that had no Kubernetes
implementation. A drain needs rights the agent's account never had: the
observe agent may create nothing, and the manage mode's Role is limited to
the agent's own namespace. Draining reaches every namespace and the Nodes,
which belong to none.

Two ways to drain were weighed, measured on the agent's manage build
(linux/amd64, stripped, as the images build it):

- **kubectl's drain helper** (`k8s.io/kubectl/pkg/drain` v0.37.2,
  Apache-2.0, released with client-go v0.37.2 on 2026-10-28). It pulls 19
  modules into `go.mod` (among them `k8s.io/cli-runtime`, `k8s.io/component-base`
  and both kustomize modules) and 144 packages into the manage build, and
  makes it 2.61 MB larger (67,403,900 to 70,017,148 bytes). It needs more
  rights than a drain does: `get` on Pods (its wait for each pod), `get` on
  DaemonSets (its filter), and the discovery API, and it links a pod
  `Delete` (its path without eviction) into the binary.
- **An eviction loop of our own on client-go**, which the module already
  holds, following kubectl's rules: about 300 lines, no new module, and
  only the calls listed below.

## Decision

- **Our own loop** (`internal/agent/nodes`), in the manage build only. It
  is what `kubectl drain --ignore-daemonsets --delete-emptydir-data` does
  without `--force`: eviction through `policy/v1` (every
  PodDisruptionBudget holds), a refused eviction asked again every five
  seconds as kubectl does, each eviction bound to the pod's UID, a pod
  being deleted waited for, no pod ever deleted by the agent. It leaves
  DaemonSet pods, mirror pods and the agent's own pod, named by its
  namespace and name; a pod no controller would make again refuses the
  drain before anything is evicted. A drain that has not ended in its time
  answers `ErrDrainTimeout` and leaves the node cordoned.
- **The node** of a machine is the one Node whose `InternalIP` is the
  machine's address; none or two refuses.
- **Cordon and uncordon** change `spec.unschedulable` only, by a merge patch
  that carries the `resourceVersion` it decided on, so that a node someone
  cordoned meanwhile is never taken for the run's own. No annotation:
  Talos's `talos.dev/cordoned` and `talos.dev/client-cordoned` are Talos's.
- **The ClusterRole `minosd-agent-manage`** and its ClusterRoleBinding to
  the agent's ServiceAccount, with attach's labels: `get`, `list` and
  `patch` on `nodes`; `list` on `pods`; `create` on `pods/eviction`.
  Nothing else. `minosctl manage on` applies them from `manage.yaml` and
  reads them back; `manage off` deletes them by name; detach deletes them
  by name and attach's mark, also when the namespace and the hub are gone;
  attach refuses to go on over them. The observe mode never has them.
- A static test holds the package's calls of client-go to that list, the
  two writes once each; another that the observe build never reaches it.

## Consequences

- The rule lets the agent patch every field of every Node: that it changes
  only `spec.unschedulable` of the machine it upgrades is held by its code,
  not by the cluster. A compromised hub of a cluster in the manage mode
  could already change node labels and taints through the configuration;
  this adds cordoning and evicting pods.
- A cluster with a pod that has no controller cannot be drained until the
  owner deletes the pod or runs the upgrade without a drain.
- `minosctl manage off` during a drain leaves the node cordoned.
- A cluster switched to the manage mode by an earlier minosctl lacks the
  ClusterRole until `manage on` runs again; an earlier minosctl's detach
  does not remove it.
- Nothing uses this yet: the agent does not take upgrade requests in this
  version.
