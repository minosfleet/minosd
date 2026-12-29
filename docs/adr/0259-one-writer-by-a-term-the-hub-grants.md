# 0259. One writer at a time, by a term the hub grants

Date: 2026-12-29

Status: accepted, not built. On Talos 1.15 it replaces the Lease of
[0040](0040-agent-process.md).

## Context

On Talos 1.15 the agents run outside Kubernetes, one per control plane. No
Talos write takes a precondition: one writer holds by time.

## Decision

- No two agents of a cluster have calls that change a machine or a
  Kubernetes object in flight at once. Only manage agents write.
- The hub grants a term to one manage agent, renewed every 10 s. The agent
  writes until 210 s after it sent the renewal answered, each call's
  deadline; the hub grants another 240 s after its last answer.
- A term lives in memory only, in hub and agent. After any start the hub
  grants and renews nobody for four minutes.
- One link process per store, by a lock held for its life: on SQLite a lock
  of the operating system on a file beside the database; on PostgreSQL a
  session advisory lock, with a round trip on its connection before each
  grant or renewal.
- A counter in each renewal, answered only in order; one answered before,
  with another nonce, ends the term and is reported.
- The agent takes the largest time elapsed on its monotonic, boot-time and
  wall clocks, and asks the hub after a gap.
- On SIGTERM the agent hands over only once its calls returned, or not at
  all. A step on its own machine the holder sends itself, hands over,
  forgets every earlier request, begins nothing, and ends within 60 s.
- In full: [agent-writers.md](../design/agent-writers.md).

## Consequences

- A start of the link process stops writes in every manage cluster for up to
  four minutes. A try that cannot be confirmed then, or while the hub is
  away 3.5 minutes, is rolled back. A dead holder is followed after four.
- The hub decides who writes: start a restored or moved hub only after the
  old process stopped.
- Limits: a pause between check and send; a machine paused whose clocks all
  miss it; a clone in memory, up to 3.5 minutes; two hubs on two stores with
  one link CA; a Talos call that acts after its window.
