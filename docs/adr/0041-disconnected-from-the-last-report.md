# 0041. A cluster is disconnected when its agent has not reported for five minutes

Date: 2026-11-23

## Context

The contract has the states `pending`, `connected` and `disconnected`, but
the hub only ever wrote `connected`: a cluster whose agent was deleted was
shown connected. The agent reports every minute by default, a period the
hub is not told. Kubernetes marks a node `Unknown` after five missed
kubelet reports; Open Cluster Management after five lease periods.

## Decision

- The store keeps whether an agent has joined; whether it still reports is
  computed at every read: a joined cluster whose last report is older than
  `--agent-silence`, absent, or ahead of the hub's clock by that much, is
  `disconnected`. Nothing is written when the state changes by time alone,
  so no write races a report and a restarted hub shows the truth at once.
- `--agent-silence` is five minutes by default, from 30 seconds to 24 hours.
- Each API process looks every tenth of the silence (at most ten seconds)
  for clusters whose state changed by time and publishes an `updated` event.

## Consequences

- A gone agent shows within five minutes, its last report still visible.
- An agent period above the silence makes the cluster flicker; the hub
  cannot check it, the documentation says so.

Later: `detached` on the agent's goodbye ([0047](0047-agent-goodbye.md));
`stale` after two minutes and `disconnected` after three, with last-known
values ([0060](0060-stale-and-last-known.md)).
