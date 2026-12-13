# 0144. A worker's taint is refused; a taint is read back from the Node

Date: 2026-12-13

## Context

Talos sets a machine's node labels, annotations and taints on its Node in
one update. On a control plane it uses an administrator's credentials; on
a worker it uses the kubelet's own, and Kubernetes (NodeRestriction) never
lets a kubelet change taints. The update fails whole, labels included,
and Talos only logs it. The apply engine read labels back through Talos,
which holds no taints, and let a change with a taint pass on the settling
time: an apply could say "confirmed" while the Node had neither.

## Decision

- The agent refuses a machine whose change sets or changes a taint on a
  worker (`taintOnWorker`) while the rollout is planned, so no machine
  changes. Removing a taint is let through.
- A change of labels, annotations and taints alone waits until the Node
  shows it. Taints are read from the Node in Kubernetes with the manage
  mode's existing right to list Nodes. A Node that does not show the
  change within the wait fails the gates, and Talos takes the try back.

## Consequences

- Workers are tainted with `kubectl`, outside minosd.
- No new right. An agent without a Node read keeps the settling time.
- A change with a taint and any other field still waits the settling time
  and does not read the Node back.
- The comparison reads the machine's configuration, not the Node: a taint
  set by hand on a worker's configuration still reads as met.
