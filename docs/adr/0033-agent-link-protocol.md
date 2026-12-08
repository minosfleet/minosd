# 0033. The agent link protocol: sessions fenced by epochs, streams with sequence numbers, snapshots that cannot go back

Date: 2026-11-22

## Context

[0017](0017-agent-link.md) fixed the transport, not what happens when a
connection breaks, a reply is lost, a pod restarts, the hub loses its
database or two processes hold one certificate. The protocol was written as
a TLA+ model first ([README-link-protocol.md](../design/README-link-protocol.md)),
following Kafka's idempotent producer, Kubernetes list-and-watch and fencing
tokens. A review found the first model blind to duplicated chunks and to a
lying certificate holder.

## Decision

- A session is an `epoch` issued at `Hello`, monotonic per cluster;
  observations belong to a `stream` named by the agent process, with a
  `seq`. A new stream starts with a snapshot.
- A session belongs to the stream of its `Hello`; another stream gets
  `Busy` until it times out.
- Requests may arrive twice, late or out of order; each is applied at most
  once (`Duplicate`, `Resend`).
- Snapshots cannot go back: a per-stream mark that retention never touches
  refuses a lower position.
- A second payload for a committed `seq` is a `Violation`; the agent starts
  a new stream. The agent checks every position the hub tells it.
- Every break in the history is marked; detach is final and durable.
- Sixteen safety and four liveness properties, each failed by a broken
  variant of the model.

## Consequences

- A restarted pod waits for the session timeout.
- Stated limits: two holders of one certificate; a view can return to an
  older key generation's digests; a restored backup revives a detached
  binding; several hub processes on one database are not modelled.
- Every commit must be durable ([0020](0020-storage.md)).

Later: what is built ([0038](0038-enrolment-and-sessions.md),
[0039](0039-snapshot-commits.md), [0040](0040-agent-process.md),
[0047](0047-agent-goodbye.md)); numbered snapshots
([0056](0056-numbered-snapshots.md)); `HandOver`
([0112](0112-the-session-goes-with-the-lease.md)).
