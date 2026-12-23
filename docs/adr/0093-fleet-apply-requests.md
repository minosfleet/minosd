# 0093. The apply requests of the whole fleet

Date: 2026-12-02

## Context

The console's top bar should say when an apply runs anywhere in the fleet.
Apply requests were listed per cluster only. A fleet-wide read must not show
a request of a cluster its caller may not read, and access is decided per
cluster (fleet, cluster, or labels).

## Decision

- `GET /apply-requests` lists the requests of every cluster the caller may
  read: the same `ApplyRequest` resource as a cluster's list, with its
  paging, sort and repeated `state` filter. It is read-only.
- It needs a role on at least one cluster and keeps each request by the
  same check the clusters list uses: no second rule.
- The state filtered on is the state shown at the read (a request past its
  bound is `failed`); a filter of open states reads only open requests.
- The console reads it for `sent` and `running`, again on each
  `applyRequest` or `cluster` event, and shows them in the top bar.

## Consequences

- One read for the fleet instead of one per cluster; the top bar touches
  only open requests.
- Tests hold the list to the clusters a caller sees by id, by labels (also
  after a relabel), through a group and a token; a caller granted nothing
  gets 403.

Later: 2026-12-23: `GET /upgrade-requests` does the same for upgrade requests,
by the same rule of access. A list of them, a cluster's or the fleet's, reads
whole only the requests of its page, and the rest by the few columns their
state follows from; the fleet's list of open ones alone reads those whole. The console's top
bar reads both: an upgrade that is paused is shown with those that run, as it
goes on only when a person says so.
