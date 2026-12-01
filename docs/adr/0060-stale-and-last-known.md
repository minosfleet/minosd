# 0060. A quiet agent's cluster is stale after two minutes and disconnected after three; what it reported is shown as last known

Date: 2026-11-25

Status: accepted. Refines [ADR-0041](0041-disconnected-from-the-last-report.md);
its default of five minutes is replaced.

## Context

[ADR-0041](0041-disconnected-from-the-last-report.md) shows a cluster as
disconnected when its agent has not reported for `--agent-silence`, five
minutes by default, five reports of an agent at its default period of one
minute. A cluster whose agent was removed by hand (its namespace deleted)
was shown connected for those five minutes, and after that its health
stayed green and every machine "ready" in green, with nothing on the
screen saying that these were values of a report many minutes old.

The values themselves are right to keep: they are what the agent last
reported, and the API returns them with the time of that report. A reader
that is told a different value (`health: unknown`) when the agent is
quiet would see a value change with no change in the cluster, and would
lose what was last known. What was missing was a state between connected
and disconnected, a shorter wait, and a way of showing that a value is
not current.

## Decision

- A new attachment state, `stale`: the agent has joined, and its last
  report is older than `--agent-stale` (two minutes by default, two
  reports missed) and younger than `--agent-silence`. `--agent-silence`
  is now three minutes by default. Both are computed whenever a cluster
  is read, as in ADR-0041, and nothing is stored when time alone changes
  the state. A report time ahead of the hub's clock is judged by the same
  distance.
- The hub refuses to start with `--agent-stale` below 20 seconds (two of
  the shortest periods of an agent) or not below `--agent-silence`.
  `--agent-silence` keeps its bounds of 30 seconds and 24 hours.
- Each process that serves the API looks for states changed by time
  every tenth of `--agent-stale`, at most every ten seconds, and
  publishes an `updated` event for each cluster that went from connected
  to stale, from stale to disconnected, or back.
- Health, machine readiness, stages and versions keep their last values
  in the API, with `lastSeenAt`. Response enums are open
  ([ADR-0048](0048-open-response-enums.md)): `stale` is an added value,
  and a client that does not know it reads it as a state it cannot name.
- The web interface shows those values in their colours only while the
  cluster is `connected`. In any other state they are grey, never green,
  and marked "last known" with how long ago they were reported: in full
  in a cluster's heading, as a title and for screen readers in the
  narrow cells of a list. The Clusters list has a quick filter for
  clusters whose agent is stale or disconnected, and the overview counts
  only current health as healthy, degraded or unhealthy.
- The goodbye of [ADR-0047](0047-agent-goodbye.md) still shows a cluster
  as `detached` at once.

## Consequences

- A cluster whose agent is gone is shown stale within two minutes and
  disconnected within three; what its agent last said is visibly old.
- While an agent is rolled out, its new pod reports one to two minutes
  after it takes its Lease, so the cluster may show `stale` for a short
  while. Agents that back off after a hub outage (up to five minutes)
  show their clusters disconnected until they report again. Both are true
  statements about how fresh the view is.
- An owner who lengthens the agents' `--snapshot-period` lengthens both
  settings; the hub cannot check them against a period it is not told.
- A client that knows only the earlier four states sees a value it does
  not name; the console and the generated clients take it.
