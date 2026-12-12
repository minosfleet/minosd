# 0138. A pod without an identity for the hub gives the Lease up

Date: 2026-12-12

## Context

On a stand an attach was repaired with new values. The old pod, still
running the values of before, held the agent's Lease for about six
minutes: it could not use the kept identity, reported nothing, and the
new pods of the rollout waited behind it until the rollout removed it.

## Decision

- A pod that has found no identity for the hub for two minutes since it
  took the Lease gives the Lease up, as at a hand-over: the holder waits
  one Lease duration before it tries again, so the other pod takes it.
- Counted only while the agent is not stopped (a spent or refused join
  token stops every pod alike), and only in a term that never had an
  identity: a term with a session, an apply run or an upgrade run is
  never cut by it.

## Consequences

- A rollout that fixes the agent's values is served by the new pod
  within about two minutes.
- When every pod fails alike they take turns; none reports either way.
- A Busy answer or an unreachable hub does not count: both come after
  an identity.
