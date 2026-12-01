# 0041. A cluster is disconnected when its agent has not reported for five minutes

Date: 2026-11-23

Status: accepted, refined by [ADR-0060](0060-stale-and-last-known.md).
Refines [ADR-0038](0038-enrolment-and-sessions.md) and
[ADR-0040](0040-agent-process.md).

## Context

The contract has three attachment states: `pending`, `connected` and
`disconnected` ("has joined before but has not reported recently"). The hub
wrote `connected` at enrolment and at every snapshot and never anything
else, so a cluster whose agent was deleted went on being shown as
connected, with the time of its last report beside it.

The agent sends a full snapshot every `--snapshot-period`, one minute by
default, from 10 seconds to an hour. The hub is not told the period.

How comparable systems decide that a reporter is gone (read 2026-11-23):

- Kubernetes marks a node's `Ready` condition `Unknown` after
  `--node-monitor-grace-period`, 50 seconds since v1.32 (40 before), with
  the kubelet reporting every 10 seconds: five reports. The threshold is a
  flag of the controller, which does not know the kubelet's interval.
- Open Cluster Management marks a managed cluster's `Available` condition
  `Unknown` after five lease periods of its agent, 60 seconds by default:
  five minutes.
- Nomad gives each client a heartbeat TTL and adds a grace of 10 seconds;
  the server chooses the TTL and tells the client.

## Decision

- The store keeps whether an agent has joined. Whether it still reports is
  computed whenever a cluster is read: a joined cluster whose last report is
  older than `--agent-silence`, or has no time at all, is `disconnected`.
  So is one whose last report is ahead of the hub's clock by the silence or
  more (the clock went back): the time cannot tell, and a live agent's next
  report puts it right.
  Nothing is written when the state changes by time alone, so no write can
  race a report, and a restarted hub shows the truth at once.
- `--agent-silence` is five minutes by default, five missed reports at the
  default period, as in Kubernetes and Open Cluster Management; from
  30 seconds to 24 hours. An owner who lengthens the agent's period
  lengthens this too.
- Each process that serves the API looks every tenth of the silence, at
  most every ten seconds, for clusters whose state changed by time, and
  publishes an `updated` event for each, so a page that is open learns of
  it.
- A refresh still asks the agent of any cluster that has joined: the agent
  answers or not, and the operation says which.

## Consequences

- A cluster whose agent is gone is shown as disconnected within five
  minutes; its last report stays visible beside the state.
- An agent whose period is above the silence makes its cluster flicker
  between the states. The setting's help and the hub's documentation say to
  keep the silence above the period; the hub cannot check it.
- An event can come up to ten seconds after the state the API already
  shows.
- A cluster that is disconnected and reports again is connected at once.

Later (2026-11-24): a fourth state, `detached`, is recorded when the agent says goodbye and is not computed from time; it stays until an enrolment or a published snapshot. See [ADR-0047](0047-agent-goodbye.md).

Later (2026-11-25): a fifth state, `stale`, comes before `disconnected`: after `--agent-stale`, two minutes by default; `--agent-silence` is three minutes by default instead of five, and what the agent reported is shown as last known whenever the cluster is not connected. See [ADR-0060](0060-stale-and-last-known.md).
