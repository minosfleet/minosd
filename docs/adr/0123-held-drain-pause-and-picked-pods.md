# 0123. A drain a disruption budget holds pauses the request on that machine; a person may pick pods to delete

Date: 2026-12-09

Status: accepted. Amends [ADR-0106](0106-upgrade-drain.md).

## Context

A drain that a budget held to its bound ended the machine `drainBlocked`
and the request with it. One Deployment of one replica under a budget of
`minAvailable: 1` (common for service meshes and operators) blocks every
upgrade with a drain, and the owner learned which pod only from the
cluster. `kubectl drain` offers `--disable-eviction`, which deletes every
pod past every budget.

## Decision

- Before a machine's cordon the agent reads the budgets over the pods a
  drain would evict, as the Eviction API decides; if one holds, it waits
  up to the drain timeout with the node untouched. A drain held at its
  bound gives the node back.
- Either way the request pauses on that machine (`pausedFor: drainHeld`)
  with the held pods, their budgets and counts. In a batch the pause comes
  once every machine of the batch has ended or is held.
- A resume of that pause may pick held pods of that machine. The agent
  deletes exactly those, on that node, by UID, with their own grace
  period; every other pod is evicted as before. Picks count for that
  retry only: the next pause starts with none, and a session that takes
  the request over is given none and pauses again. The hub keeps each pick
  with who and when, and audits it.
- The manage ClusterRole gains `delete` on pods and `list` on
  `poddisruptionbudgets`. An agent whose account lacks them, or whose
  session did not say it, ends a held machine `drainBlocked` as before.

## Consequences

- The manage mode may delete any pod of the cluster; that it deletes only
  a picked pod on the drained node is held by its code and tests.
- A picked pod's service may stop until its controller makes it again.
- A pause on a held drain has no bound: it waits for a person.

Later: [ADR-0124](0124-holds-before-a-request.md) reports holds before a
request; one resume picks pods of every held machine.

Later: 2026-12-22: after a held pause the gates are read again; one
found on the target ends `alreadyAt`.

Later: [ADR-0226](0226-held-pods-are-deleted-during-the-wait.md) takes picks
during the wait.
