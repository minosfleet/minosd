# 0139. A machine joining or leaving a cluster is kept, and said for control planes

Date: 2026-12-12

## Context

A machine removed from a cluster and joined again left no trace in the
hub: Activity held only the upgrade, Changes and the bell nothing. A
machine that came back on an older Talos was said only by the fleet's
"Mixed Talos versions". The hub sees both: a machine appears in, or goes
from, its agent's report.

## Decision

- A machine that appears in a report, or goes from it, is recorded as a
  change of the cluster's machines: kind `added` or `removed`, no path,
  and `membership` with the machine's host name, role and Talos version
  then, and `olderTalos` when it joined on a Talos older than every other
  machine's. Activity lists it as an entry of its own; no request
  explains it.
- A cluster's first report, after an attach or into a store rebuilt from
  the clusters, records none.
- The bell rings for a control plane that joins or leaves (etcd's
  members may change) and for a machine that joins on an older Talos.
  Workers that join or leave on the cluster's Talos ring nothing: a
  cluster that scales its workers would ring for each.
- The contract grows only by optional fields and enum values, so no
  client breaks.

## Consequences

- A downgrade by re-image, and a control plane gone, are said on the
  cluster and in the bell.
- These records share the newest 10,000 changes kept per cluster.
- A bell notification names no machine: it keeps no value of a cluster.
  Activity does.

Later: 2026-12-22: a report whose list was made without the right to list
Nodes, or is cut at the most machines sent, records no machine as gone. One
it leaves out stays, as a machine that did not answer; the next whole list
says who left, and where none ever comes nobody is recorded. A list the
agent could not check in another way still counts as whole.
