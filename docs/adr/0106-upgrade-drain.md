# 0106. The drain of an upgrade: our own eviction loop on client-go, and a ClusterRole of the manage mode

Date: 2026-12-04

## Context

The upgrade engine ([0104](0104-upgrade-engine.md)) cordons, drains and
uncordons through an interface with no Kubernetes implementation, and the
agent held no right to do it. Measured on the manage build, kubectl's drain
helper (Apache-2.0) adds 19 modules and 2.61 MB and needs more rights. An eviction loop
on client-go, already held, is about 300 lines.

## Decision

- Our own loop (`internal/agent/nodes`), manage build only, does what
  `kubectl drain --ignore-daemonsets --delete-emptydir-data` does without
  `--force`: `policy/v1` evictions (every disruption budget holds), retried
  every five seconds, bound to each pod's UID; no pod is ever deleted. It
  leaves DaemonSet, mirror and its own pod; a pod no controller would remake
  refuses the drain first.
- The report says who cordoned: `cordoning` before the call, then
  `cordonedByRun` or `cordonedBefore`. A takeover uncordons only after
  `cordonedByRun`. When a run ends, a node it cordoned whose machine ended
  before being asked to reboot is given back; one cordoned before stays.
- Cordon changes `spec.unschedulable` only, at the `resourceVersion` it read.
- The ClusterRole `minosd-agent-manage` grants `list` and `patch` on nodes,
  `list` on pods, `create` on `pods/eviction`, nothing else. `minosctl
  manage on` applies and reads it back; `manage off`, attach and detach
  remove it by name and attach's mark and ask the cluster that no grant is
  left.
- Static tests hold the calls to that list.

## Consequences

- The agent may patch every field of every Node; that it changes only one
  is held by its code.
- `manage off` mid-drain, a takeover after `cordoning` or a failed uncordon
  leaves the node cordoned.

Later: 2026-12-04, [0107](0107-upgrade-wiring.md): used by the agent; the
only schedulable node is never drained. 2026-12-06: a machine whose every
Reboot was refused gets its node back;
[0109](0109-upgrade-reports-revision-and-node-uid.md): only a Node of the
cordoned UID is uncordoned.
2026-12-09, [0123](0123-held-drain-pause-and-picked-pods.md): a held drain
pauses the request on its machine, and the agent deletes the pods a person
picks there.
