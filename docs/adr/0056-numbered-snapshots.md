# 0056. The agent numbers its snapshots for a hub that takes them; a snapshot read before a session is not sent in it

Date: 2026-11-25

Status: accepted. Refines [ADR-0033](0033-agent-link-protocol.md),
[ADR-0039](0039-snapshot-commits.md) and
[ADR-0040](0040-agent-process.md).

## Context

The agent sends whole snapshots and no deltas
([ADR-0040](0040-agent-process.md)). It numbered no observation, so every
snapshot of a stream stood at position 0. The hub's rule that a snapshot
does not take its stream back (H2.4) reads a durable mark per stream, and
with every snapshot at one position the mark refused none of them. The hub
stood in for an order with the snapshot published last and an in-memory
list of the last eight snapshots each session published
([ADR-0039](0039-snapshot-commits.md), later of 2026-11-23). A late copy
of a snapshot still took the view of a cluster back in three cases: a
snapshot never published in its session (the agent gave it up and read the
cluster again), a copy that reaches a hub process started again since (or
another process on the same database), and a copy older than eight
publications of its session.

A fourth case followed from the agent's loop: a pod that lost its Lease
while a snapshot was unsent kept it, and sent it in its next session,
after another pod may have published a newer snapshot on its own stream.

The protocol's model always numbered snapshots: a snapshot reflects the
position of the stream when it was collected. Kubernetes orders writes by
an opaque version and refuses a stale one; a leader election that does not
fence leaves the fencing to the reader. The ordering token here can be the
agent's own: one process owns a stream, so a counter in its memory orders
its reads.

## Decision

- The hub says in every `Session` that it takes numbered snapshots
  (`numbered_snapshots`). Only then does the agent number: each whole read
  of the cluster takes the next sequence number of its stream as its
  `asOf`, declared with a new reason, `DECLARED_REASON_RE_READ`. A `Hello`
  tells the buffer as empty above the highest position sent. A hub that
  does not say so refuses that reason, so an agent of this version numbers
  nothing for it: every snapshot stands at position 0, as before.
- The hub takes a whole re-read that moves the view forward on its stream
  and writes no gap marker for it. Everything else of the rules is
  unchanged: a late copy of a numbered snapshot that is older than the
  view (below the mark of its stream) is answered `Stale`, whether it was
  never published, the process started again, or eight publications
  passed. A late copy that arrives before any later read was published is
  published, and the next read then overtakes it: the view moves forward,
  never back. The marks are in the store, so this holds across restarts
  and for several processes on one database.
- No gap marker for a whole re-read is a stated deviation from the model,
  which writes a marker for every jump within a stream: with whole
  snapshots nothing lies between two numbered reads that could be missing,
  and a marker per publication would add a row a minute per cluster to a
  table that is not trimmed.
- The agent drops a snapshot read before a session when a session is
  granted, whatever the hub: it reads the cluster anew. This closes the
  fourth case for an agent that follows the protocol. Nothing on the hub
  can enforce it against another holder of the agent's key.
- A numbered snapshot answered `Stale` (only a hub that does not keep the
  rules answers so: the agent sends only its newest read) is followed by a
  new read on the same stream: the read is numbered above everything sent.
- A hub that goes back to an older version keeps the sessions in its store
  and refuses the reason: the agent then starts a new stream and asks for
  a session, whose answer says whether to number. So does an agent whose
  numbered stream is answered by a session that does not take numbered
  snapshots.
- The hub keeps its memory of the last eight publications of a session
  for agents that number nothing.

## Consequences

- The view of a cluster no longer goes back by a late copy of a snapshot
  of an agent of this version, against a hub of this version; the known
  limit of late copies stays only for agents that number nothing.
- Nothing new is kept by the hub or created in a cluster. The counter is in
  the agent's memory: a new process starts a new stream at 0, as before.
- After a Fenced or a new term of the Lease the agent reads the cluster
  once more than before.
- An agent that holds a session from before the hub was upgraded keeps
  numbering nothing until it next says `Hello`: a pod restart, a Fenced,
  a new Lease term. An agent upgraded with its pod says `Hello` at once.
- A hub that goes back to an older version under numbering agents costs
  each of them a new stream, and one wait for the session timeout when the
  older hub answered its `Hello` first.
- The rules and the deviation are in
  [the link protocol](../design/README-link-protocol.md).
