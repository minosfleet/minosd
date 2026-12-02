# 0093. The apply requests of the whole fleet

Date: 2026-12-02

Status: accepted. Builds on [ADR-0022](0022-permissions.md),
[ADR-0067](0067-apply-requests.md) and [ADR-0083](0083-bindings-by-labels.md).

## Context

The console's top bar should say when an apply runs anywhere in the
fleet ("1 running · v8 on prod-us-gw"). Apply requests were listed per
cluster only, so a client had to read every cluster's list. A fleet-wide
read must not show a request of a cluster its caller may not read, and
the access rule of the hub is already decided per cluster (a role on the
fleet, on the cluster, or on clusters by their labels).

## Decision

- `GET /apply-requests` (operation `listFleetApplyRequests`) lists the
  requests of every cluster the caller may read: the same `ApplyRequest`
  resource as a cluster's own list, with its paging, its sort and its
  repeated `state` filter. It is read-only: a request is made, read and
  canceled under its cluster.
- It needs a role on at least one cluster, like the list of clusters, and
  keeps each request whose cluster the caller holds a role on, by the same
  check that list uses. There is no second rule.
- The state filtered on is the state shown at the read: a request stored
  open whose bound ran out is `failed` in the answer and in the filter.
  A filter of open states only is read from the open requests; any other
  from every request of the clusters the caller may read.
- The console reads it for the states `sent` and `running`, again on each
  `applyRequest` or `cluster` event of its one stream, and shows them in
  the top bar: one request names its version and cluster and opens it,
  several open a list. A request the agent has not taken (`pending`) is
  not shown as running.

## Consequences

- A client needs one read for the fleet's requests instead of one per
  cluster.
- The list reads at most the hundred kept requests of each cluster the
  caller may read; the top bar's read touches only open requests.
- Tests hold the list to the clusters a caller sees by id, by labels (also
  after a relabel), through a group and through a token, under both
  queries, and a caller granted nothing gets 403.
