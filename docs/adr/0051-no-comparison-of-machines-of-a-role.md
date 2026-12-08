# 0051. The comparison of machines of a role is removed

Date: 2026-11-24

## Context

The hub compared the machines of one role with each other: any path whose
value differed among control planes or among workers was a difference, and
every such machine was flagged drifted ([0039](0039-snapshot-commits.md)).
The API, the console and the store carried it. Fields that differ by nature
(host names, addresses, disks, interfaces) made every role of two machines
or more drifted, so the flag said nothing, and a list of such paths would
need upkeep per Talos line. What matters is the cluster against the owner's
intent, a separate design. No release had shipped the contract.

## Decision

- The comparison is removed, not switched off: the operation, schemas,
  fields, filter, event kind, grouping, bounds, the table (dropped by a
  migration), the permission, the console's screens and their tests and
  docs.
- The changes of one machine over time stay.
- The last commit with it is `c1e2ae2897bf2e22e9b52c85d36cc4d0c3ba8946`.

## Consequences

- The unreleased API shrinks; no client breaks.
- The agent still holds `os:admin`, for versions and changes
  ([0012](0012-agent-holds-os-admin.md)).
- The first release shows no configuration differences unless the
  comparison with the intent is built first.

Later: the comparison with the owner's intent is built
([0057](0057-cluster-intent.md), [0059](0059-intent-over-the-link.md),
[0058](0058-intent-in-the-console.md)); machines of a role are still not
compared.
