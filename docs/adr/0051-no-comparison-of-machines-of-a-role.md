# 0051. The comparison of machines of a role is removed

Date: 2026-11-24

Status: accepted.

## Context

The hub compared the machines of one role with each other: every path of
the configuration whose value was not the same on all control-plane
machines, or on all workers, was a difference, and each machine of such a
role was flagged as drifted
([ADR-0039](0039-snapshot-commits.md)). The API had the operation
`GET /clusters/{clusterId}/differences`, the schemas `Difference` and
`DifferenceGroup`, the field `differences` of a cluster's observed
summary, the field `drift` of a machine and its filter, and the event kind
`clusterDifferences`. The console had a Differences screen with a matrix,
a cluster tab, a machine panel and filter, and an overview tile. The store
had the table `cluster_differences`.

The comparison answers "is this machine unlike the others", not "is the
cluster what its owner wanted". Fields that differ by their nature (host
names, addresses, disks, interfaces) made every role of two machines or
more show as drifted, so the flag said nothing. A list of such paths would
need upkeep on every Talos line. The difference that matters is the
cluster against the owner's intent, which is a separate design and not
built.

No release has shipped the contract. Kept behind a switch, the fields and
the operation would be held by the breaking-change gate after the first
release whether they were used or not, and both states of the switch would
need tests.

## Decision

- The comparison is removed, not switched off: the operation, the schemas,
  the summary field, the machine's field and filter, the event kind, the
  grouping in the hub's view, the bounds that held it, the table (dropped
  by a migration of both dialects), the permission, the console's screens,
  tab, panel, filter and tile, their tests and their documentation.
- The changes of one machine over time (a machine against its own previous
  view) stay as they were.
- The last commit with the comparison is
  `c1e2ae2897bf2e22e9b52c85d36cc4d0c3ba8946`. It can be restored from
  there, if users ask for it, with a list of paths that differ by nature,
  or as a filter over a comparison with the owner's intent.

## Consequences

- The API shrinks; `v1alpha1` had no release, so no client breaks. Until
  the first release the breaking-change gate compares with a baseline
  file, which is replaced with the contract in the same change.
- The agent still holds `os:admin`: it reads the whole configuration for
  the versions and the changes ([ADR-0012](0012-agent-holds-os-admin.md)).
- The first release shows no configuration differences unless the
  comparison with the owner's intent is built before it
  ([ADR-0009](0009-first-release-observes.md)); the README says so.

Later (2026-11-26): the comparison of a cluster with the owner's intent
is built, after the first release: the agent compares each machine with
the intent on a redacted copy ([ADR-0057](0057-cluster-intent.md)), the
report travels over the link ([ADR-0059](0059-intent-over-the-link.md)),
and the console shows it on a cluster's Intent tab
([ADR-0058](0058-intent-in-the-console.md)). Machines of a role are
still not compared with each other.
