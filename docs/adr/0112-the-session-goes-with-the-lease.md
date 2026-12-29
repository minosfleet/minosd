# 0112. The session goes with the Lease: a pod that gives up the agent's Lease hands its hub session over

Date: 2026-12-06

## Context

The agent's pods share one Lease; its holder reports in one hub session. A
pod that stops gives the Lease up at once, but the next pod's Hello was
answered Busy until the hub's 90 s session timeout: 90-113 s without
reports per restart, rollout or drain, while
the Lease moved in 2 s.

## Decision

- A pod ending its term without a goodbye (stopping while its Deployment
  stays, or losing the Lease) sends one `HandOver` in its session, bounded
  by two seconds, never retried, after its loop stopped and before the
  Lease is given up.
- The hub takes it only from the active session (binding, epoch, stream)
  under the cluster's session lock; any other is `Fenced`. Taken, the
  session timer forgets that epoch and a snapshot in assembly is dropped.
  Nothing is written or announced.
- A call of its own, not a field of `Leave`: an earlier hub would read a
  `Leave` as a goodbye. It answers `HandOver` unimplemented and times out
  as before.
- The protocol model is unchanged: a taken hand-over is the session timer
  firing early.

## Consequences

- A graceful hand-over is as fast as the Lease's.
- A pod that stops dead hands nothing over: the Lease's 30 s and the hub's
  90 s apply as before.

Later: 2026-12-07. A call of the session in flight at its hand-over no
longer undoes it: the hub remembers the epoch until it grants a Hello and
answers later calls of it `Fenced`. A hub restart forgets it.

Later: 2026-12-07, [0119](0119-talos-without-cluster-dns.md): the wait after
Busy is at most 10 s, and the next pod reaches Talos without cluster DNS.

Later: 2026-12-23, the Lease of a dead pod is 90 s, as the session ([0236](0236-the-lease-outlasts-an-api-server-restart.md)).

Later: 2026-12-29, on Talos 1.15 the session goes with the hub's term, not a
Lease ([0259](0259-one-writer-by-a-term-the-hub-grants.md)).
