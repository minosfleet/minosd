# 0106. The drain of an upgrade: our own eviction loop on client-go, and a ClusterRole of the manage mode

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
  seconds as kubectl does, each eviction bound to the pod's UID, no pod
  ever deleted by the agent. The pods it evicts are those of its first
  listing, by UID; a newcomer to the node is not evicted, and a pod is gone
  only when a later listing no longer holds it (an eviction's 404 or 409
  says nothing). It leaves DaemonSet pods of `apps`, mirror pods and the
  agent's own pod, named by its namespace, name and UID from the Downward
  API (environment of the manage Deployment) and found in the cluster
  before the first eviction; a pod no controller would make again refuses
  the drain before anything is evicted. A drain that has not ended in its
  time while a budget refuses an eviction answers `ErrDrainTimeout`
  (`drainBlocked`); otherwise `ErrDrainStalled` (`drainFailed`); a listing
  that fails is tried again within the time.
- **Who cordoned is said in the report.** The machine's step carries
  `cordoning` before the call, then `cordonedByRun` or `cordonedBefore`,
  to its end, also while a takeover begins the machine again. A takeover
  uncordons only after `cordonedByRun`; after `cordoning` it cannot tell,
  and leaves the node cordoned. When the run ends, every machine whose node
  the request cordoned (this run, or the session taken over) and that
  ended in that run before it was asked to reboot (an install skipped or
  failed, a cordon or a drain that failed, a call-off, a stop, a refused
  takeover), has its node uncordoned again; it still runs its old version.
  A run that ends at once because the session it took over had ended a
  machine, and a refusal before the takeover is judged, give nothing back:
  those nodes stay cordoned, the safe side.
  The machine keeps its reason; an uncordon that fails is said in the
  agent's log, and the node stays cordoned. A node cordoned before stays
  cordoned.
- **The node** of a machine is the one Node whose `InternalIP` is the
  machine's address; none or two refuses.
- **Cordon and uncordon** change `spec.unschedulable` only, by a merge patch
  that carries the `resourceVersion` it decided on, so that a node someone
  cordoned meanwhile is never taken for the run's own. No annotation:
  Talos's `talos.dev/cordoned` and `talos.dev/client-cordoned` are Talos's.
- **The ClusterRole `minosd-agent-manage`** and its ClusterRoleBinding to
  the agent's ServiceAccount, with attach's labels: `list` and `patch` on
  `nodes`; `list` on `pods`; `create` on `pods/eviction`. Nothing else.
  `minosctl manage on` reads them after the owner's yes, applies the roles,
  reads them back, then the bindings, reads them back, and when a check
  fails asks to delete only what it created and what carries attach's
  mark; `manage off` deletes them by name, applies the observe Deployment,
  then asks the cluster (SubjectAccessReview of no namespace and no name)
  that the agent's account may neither patch Nodes nor evict Pods, and
  ends with an error naming a grant it finds; attach asks the same and
  refuses; every delete minosctl prints carries attach's mark as a label
  selector; detach deletes them by name and
  attach's mark, also when the namespace and the hub are gone; attach
  refuses to go on over them. They exist from `manage on` to `manage off`:
  for the seconds between the bindings and the Deployment's switch, an
  observe agent's account holds them, and its code has no call that uses
  them.
- A static test holds the package's calls of client-go to that list, the
  two writes once each, and the ClusterRole of the template to exactly the
  rights those calls need; another that the observe build never reaches
  the package.

## Consequences

- The rule lets the agent patch every field of every Node: that it changes
  only `spec.unschedulable` of the machine it upgrades is held by its code,
  not by the cluster. A compromised hub of a cluster in the manage mode
  could already change node labels and taints through the configuration;
  this adds cordoning and evicting pods.
- A cluster with a pod that has no controller cannot be drained until the
  owner deletes the pod or runs the upgrade without a drain.
- `minosctl manage off` during a drain leaves the node cordoned, and so
  does a takeover after `cordoning`, and an uncordon that fails.
- Listing Pods reads whole pod objects, environment values included, into
  the agent's memory; nothing of them leaves it.
- A cluster switched to the manage mode by an earlier minosctl lacks the
  ClusterRole until `manage on` runs again; an earlier minosctl's detach
  does not remove it.
- Nothing uses this yet: the agent does not take upgrade requests in this
  version.

Later: 2026-12-04, the manage agent runs upgrade requests and uses this drain ([ADR-0107](0107-upgrade-wiring.md)); the manage Deployment tolerates a cordoned node, and the cluster's only node that takes pods is neither cordoned nor drained.

Later: 2026-12-06, "before it was asked to reboot" includes a machine whose every Reboot call Talos refused: its node is given back too ([ADR-0104](0104-upgrade-engine.md)).

Later: 2026-12-06, [ADR-0109](0109-upgrade-reports-revision-and-node-uid.md): the cordon carries the Node's UID, and only a Node of that UID is uncordoned.
