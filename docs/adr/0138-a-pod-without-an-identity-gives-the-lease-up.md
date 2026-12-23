# 0138. A pod without an identity for the hub gives the Lease up

Date: 2026-12-12

## Context

On a stand an attach was repaired with new values. The old pod, still
running the values of before, held the agent's Lease for about six
minutes: it could not use the kept identity, reported nothing, and the
new pods of the rollout waited behind it until the rollout removed it.

## Decision

- A pod that has found no identity for the hub for 90 seconds since it
  took the Lease gives the Lease up, as at a hand-over: the holder waits
  one Lease duration before it tries again, so another pod takes it. Its
  enrolment backoff never puts this off.
- Counted only in a term that never had an identity, so a term with a
  session, an apply run or an upgrade run is never cut by it; and not
  while the agent is stopped and waits for a new join token (every pod
  reads the same one). A stopped pod failing with a new token counts,
  from its term's start: one stopped for long gives way at its first
  failed try.

## Consequences

- A rollout that fixes the agent's values is served by a new pod once
  each old pod had its 90 seconds, or sooner as the rollout removes them;
  with two old pods the new one may wait two turns.
- When every pod fails alike they take turns; none reports either way.
- A Busy answer, or a hub unreachable for a pod that has an identity,
  does not count. A pod without one whose enrolment cannot reach the hub
  counts, and its turn passes to the other pod.

Later: 2026-12-23, the holder waits 30 s, a time of its own ([0236](0236-the-lease-outlasts-an-api-server-restart.md)).
