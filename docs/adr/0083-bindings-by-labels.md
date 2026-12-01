# 0083. Role bindings by labels; a cluster's labels change only by a fleet admin

Date: 2026-11-29

Status: accepted. Builds on [ADR-0073](0073-a-users-access-and-where-it-comes-from.md).

## Context

With many clusters, grants by chosen cluster do not scale: every new
cluster needs every binding edited. Comparable consoles grant by a
property of the target (Kubernetes label selectors, cloud IAM conditions on
tags, Argo CD projects by destination) and show both "who reaches this"
and "what does this person reach", with where each right comes from.

A grant that follows labels makes labels part of access: whoever may change
them may move a cluster into a wider grant. Until now an operator of a
cluster could change its labels.

## Decision

- A role binding has a third scope, `labels`, with `clusterLabels`: one to
  16 labels, each with the value it must have (equality on every key). It
  is decided at each request against the cluster's labels then; nothing
  caches what it covers. `admin` stays on the fleet only. A token never has
  scope `labels`: what a token allows is fixed when it is made, and at use
  it is narrowed by its creator's grants then, labels included.
- Changing a cluster's labels, or creating a cluster with labels, needs
  `admin` on the fleet (403 otherwise). A replace that keeps the labels
  needs `operator` as before; absent and empty labels are the same. The
  audit log records, with the call, an entry `changeClusterLabels` naming
  the bindings that gained or lost the cluster.
- `GET /clusters/{clusterId}/access` lists the users and groups that reach
  a cluster now, their role there and every grant it comes from (the
  bootstrap admin included), read by the rule that decides requests.
  Viewers of the cluster may read it.
- The console's Access screen shows two views, by cluster and by people and
  groups, gives access in one side panel (who, role, where: all clusters,
  by labels with the clusters they match now, or chosen clusters), and
  every cluster has an Access tab.

## Consequences

- An operator can no longer label or unlabel a cluster; that is stated in
  the upgrade notes.
- Each request of a principal holding a binding by labels reads the
  clusters' labels once (one query); a principal without one reads nothing
  more.
- A cluster's viewers learn who else may act on it. The fleet-wide views of
  access stay with the admins.
- An open event stream follows a change of labels at its next check of the
  credential, as for a removed binding.
- The bootstrap admin is listed in a cluster's access only once their user
  exists, at their first sign-in.

Later (2026-11-30): a binding the hub cannot read, labels on another scope
among them, fails the list of role bindings, its read and its replace with
500, naming its id and the unreadable field, and is removed by `DELETE`; it
grants nothing. The store refuses labels on a binding of scope `fleet` or
`clusters`, so that an older hub process on the same database cannot leave
them behind on a replace; other scopes are left to a newer hub.
