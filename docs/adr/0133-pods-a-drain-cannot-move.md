# 0133. The upgrade checks name the pods a drain cannot move

Date: 2026-12-11

## Context

A StatefulSet on node-local volumes (local-path, `local` PVs, CSI local
drivers) with two pods on one node deadlocks a drain: the first eviction
passes, the pod made again waits Pending, because its volume's node
affinity names only the cordoned node, and the budget then refuses the
second pod until the node is uncordoned. A test stand showed it with
CloudNativePG and NATS. kubectl, Cluster API and the upgrade controllers
read never look at a volume's affinity.

## Decision

- A pod is pinned when a claim of it is bound to a PersistentVolume whose
  required node affinity, matched on node labels with the scheduler's own
  matcher (`k8s.io/component-helpers`), fits its node and no other Node
  without a NoSchedule or NoExecute taint the pod does not tolerate (a
  cordon's own taint does not count: a cordon ends). A generic ephemeral
  volume never pins. No source type, provisioner or
  label key is assumed.
- The manage agent reads pinned pods once a pass, as it reads the pods
  budgets hold, and sends only names: pod, UID, claim, controller.
- The upgrade targets gain a `volumes` check and `pinnedPods`; the
  wizard's Checks step shows them in their own row, which points to the
  drain option. The drain stays on by default.
- The manage ClusterRole may list PersistentVolumes and
  PersistentVolumeClaims.

## Consequences

- An owner sees before the start which machines a drain would leave pods
  waiting on, and that a request without a drain leaves them in place.
- Owners run `minosctl manage on` again for the right; until then the
  check says it was not read.
- A pod whose volume fits a few nodes, all cordoned in turn, is not named.
- What the pause says when it happens follows in a later change.

Later: 2026-12-11, a pause on a held drain names the pods that drain
evicted whose volume only the node can mount, in a machine step's
`waiting`, read by the agent when the drain is held; the console shows
them under the held pods and says that Continue repeats the drain.
