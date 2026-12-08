# 0056. The agent numbers its snapshots for a hub that takes them; a snapshot read before a session is not sent in it

Date: 2026-11-25

## Context

The agent sends whole snapshots ([0040](0040-agent-process.md)) and
numbered none, so every snapshot stood at position 0 and the per-stream mark
refused no late copy. The hub's memory of the last eight publications
([0039](0039-snapshot-commits.md)) left four cases in which a late copy took
a cluster's view back: a snapshot never published, a restarted hub process,
a copy older than eight publications, and a pod that lost its Lease with a
snapshot unsent. The protocol's model always numbered snapshots; one
process owns a stream, so a counter in its memory orders its reads.

## Decision

- The hub says in every `Session` that it takes numbered snapshots. Only
  then does the agent number: each whole read takes the next sequence
  number of its stream as its `asOf`, declared as a whole re-read
  (`DECLARED_REASON_RE_READ`). An older hub refuses that reason and gets
  position 0 as before.
- The hub takes a re-read that moves the view forward and writes no gap
  marker for it, a stated deviation from the model: nothing lies between
  two whole reads. A late copy older than the view is answered `Stale`;
  marks are in the store, so this holds across restarts and processes.
- The agent drops a snapshot read before a session when a session is
  granted.
- A hub going back to an older version costs each numbering agent a new
  stream.
- The memory of eight publications stays for agents that number nothing.

## Consequences

- The view no longer goes back by a late copy between this version's agent
  and hub.
- Nothing new is kept by the hub or the cluster; the counter is in memory.
- After Fenced or a new Lease term the agent reads the cluster once more.
- The rules are in [the link protocol](../design/README-link-protocol.md).
