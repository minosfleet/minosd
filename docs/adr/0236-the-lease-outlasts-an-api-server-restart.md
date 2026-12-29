# 0236. The agent's Lease outlasts a restart of the only API server

Date: 2026-12-23

Status: accepted. Amends [0040](0040-agent-process.md) and
[0120](0120-two-agent-pods.md).

## Context

The pod that holds the agent's Lease gave up after 20 s without a renewal.
On a cluster with one control plane the API server is away for 35 to 47 s
when its static pod is changed, which a Kubernetes upgrade or an apply of
the agent itself does. The run was stopped each time. When the other pod
took the Lease first, it met a change it had not made, waited ten minutes
until Talos took it back, and made it again: a second restart.

OpenShift met the same and set 137, 107 and 26 s, to outlast a minute
without the API server. It later took back longer times for a single node:
a controller was away for minutes after a forced reboot.

## Decision

- Lease 90 s, given up after 75 s, tried every 4 s (it was 30, 20 and 4).
  The holder outlasts an API server that is away for 67 s.
- One set of times for every cluster.
- A pod that handed its run over, or gave the Lease up for want of an
  identity, leaves it alone for 30 s, as before:
  this pause no longer follows the Lease's duration.

## Consequences

- A pod that died is followed about 90 s after its death. It was 30 s for
  the Lease and up to 90 for the hub, which holds the dead one's session for
  90 s from its last word
  ([0112](0112-the-session-goes-with-the-lease.md)): the reports are away
  for up to a minute longer than before, and the cluster may show as stale
  meanwhile.
- A pod that stops in order still hands over in seconds.
- A restart that takes longer still moves the run as before.

Later: 2026-12-25. On Talos 1.13 the scheduler's change took the API server
away for 95 s. While its holder works on a request, not paused, the Lease is
of 4 minutes; a pod that dies then is followed that much later.

Later: 2026-12-29, on Talos 1.15 there is no Lease; the term of
[0259](0259-one-writer-by-a-term-the-hub-grants.md) has its own times.
