# 0112. The session goes with the Lease: a pod that gives up the agent's Lease hands its hub session over

Date: 2026-12-06

Status: accepted. Amends [ADR-0047](0047-agent-goodbye.md) and
[ADR-0038](0038-enrolment-and-sessions.md).

## Context

The agent's pods share one Lease; the one that holds it reports, in one
session at the hub. A pod that stops gives the Lease up at once, and the
next pod takes it within seconds, but its Hello was answered Busy until
the hub had heard nothing of the old session for its timeout of 90
seconds. A pod said `Leave` only when its Deployment was going (the
goodbye of ADR-0047), so every restart, rollout or drain cost the owner
90 to 113 seconds without reports, measured on a QEMU stand over 16
graceful hand-overs. The Lease itself moved in about 2 seconds.

Comparable designs release what they hold when they stop on purpose and
leave failures to a timeout: Kubernetes leader election can release its
Lease on cancel (this agent's holder already does), and a Consul agent
that leaves is shown as left, not failed (ADR-0047).

## Decision

- A pod that ends its term of the Lease without a goodbye the hub took
  (it is stopping while its Deployment stays, it lost the Lease to
  another, or it could not renew it) sends one `HandOver` in its session,
  bounded by two seconds, never retried, after its loop has stopped and
  before the Lease is given up.
- The hub takes it only from the active session: its binding, epoch and
  stream, under the lock of the cluster's session. Any other is `Fenced`
  and changes nothing, so a late hand-over of an older session never ends
  a newer one. Taken, the session timer forgets that epoch and the
  assembly of a snapshot is dropped, as a goodbye drops it. Nothing is
  written: the attachment, the epoch, the binding and the view stay, and
  nothing is announced.
- A call of its own, not a field of `Leave`: a hub of an earlier release
  takes any `Leave` of the active session as a goodbye and would show the
  cluster detached by its owner. Such a hub answers `HandOver` as
  unimplemented, and the session ends by its timeout as before. An earlier
  agent never sends it.
- The protocol's model is unchanged: a hand-over that is taken is the
  session timer firing early, which the model's timer may do at any
  moment, and a refused one is a refusal (S16).

## Consequences

- A graceful hand-over is as fast as the Lease's: the next pod is granted
  a session at once and reports after its first pass.
- A pod that stops dead (a machine that loses power or hangs) hands
  nothing over: the next pod waits for the Lease's 30 seconds and then for
  the hub's session timeout of 90, as before.
- A chunk of the old session already on its way when the hand-over is
  taken is still taken (it matches the store's session), and keeps the
  session live again: the next pod then waits for the timeout. The agent
  hands over only after its loop has stopped, so only a call that was in
  flight before that can do it.
- With several hub processes on one database, a hand-over ends the
  session timer only in the process that answers it, as a goodbye does.

Later: 2026-12-07. A call of the session that was in flight when its
hand-over was taken, or sent late, no longer undoes it: the hub process
that took the hand-over remembers its epoch until it grants a `Hello` of
the cluster, and answers every later call of that epoch but the same
hand-over `Fenced`, writing nothing and keeping no timer alive. A hub that
starts again in between has forgotten it, and the old window stays there.

Later: 2026-12-07. The wait after a Busy answer grows to at most 10 seconds instead of 30, and the next pod reaches Talos without the cluster's DNS once it has learned the control planes' addresses. See [ADR-0119](0119-talos-without-cluster-dns.md).
