# 0083. Role bindings by labels; a cluster's labels change only by a fleet admin

Date: 2026-11-29

## Context

With many clusters, grants by chosen cluster do not scale. Kubernetes label
selectors, cloud IAM tag conditions and Argo CD projects grant by a property
of the target. A grant that follows labels makes labels part of access:
whoever changes them can move a cluster into a wider grant, and an operator
could change them.

## Decision

- A role binding has a third scope, `labels`, with `clusterLabels`: one to
  16 key-value pairs, all required. It is decided at each request against
  the cluster's labels then; nothing caches it. `admin` stays fleet-only; a
  token never has this scope but is narrowed by its creator's grants at use.
- Changing a cluster's labels, or creating one with labels, needs fleet
  `admin`. The audit entry `changeClusterLabels` names the bindings that
  gained or lost the cluster.
- `GET /clusters/{clusterId}/access` lists who reaches a cluster, with what
  role and from which grants, read by the rule that decides requests;
  viewers of the cluster may read it.
- The console's Access screen shows access by cluster and by person, gives
  it in one side panel, and every cluster has an Access tab.

## Consequences

- An operator can no longer change a cluster's labels (upgrade notes).
- A principal with a labels binding costs one query per request.
- A cluster's viewers learn who else may act on it.
- An open event stream follows a label change at its next credential check.

Later (2026-11-30): a binding the hub cannot read fails the binding list,
its read and replace with 500 naming its id, and is removed by `DELETE`; the
store refuses labels on scopes `fleet` and `clusters`.

Later: 2026-12-22: an open stream whose caller's grants changed since the
last check sends a reset: the events of a cluster that came under them had
passed unsaid.
