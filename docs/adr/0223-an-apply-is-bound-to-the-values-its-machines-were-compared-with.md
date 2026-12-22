# 0223. An apply is bound to the values its machines were compared with

Date: 2026-12-22

## Context

A rollout takes machines in turn, and the last one may wait for many
minutes. A test of 0.2.0-alpha.20 changed a value by hand on a machine
that waited: the rollout put the intent's value over it, unasked, in
every form. A request of the whole or settings form is bound to the paths
that differ (0159), and the path differed already; one of patches was
bound to nothing. Only a request made with a config import's previews was
held to values (0161).

## Decision

- The agent sends with each comparison a digest of what the machine holds
  at the paths that do not match, made with the digest key of the cluster.
  The key never leaves the cluster: the hub cannot read a value from the
  digest or make one.
- The hub keeps the digest with the report and gives it back with a
  request. Right before a machine is changed the agent computes it again,
  and refuses the machine with `changedSinceCompared` when it is another.
- A machine the request names no digest for (no comparison of this version
  yet, an earlier hub or agent) is held to what the agent read when it
  planned the rollout.

## Consequences

- A change by hand after the comparison is kept, the rollout stops at that
  machine, and the next comparison shows what is there.
- The fields of the link are optional: with an earlier agent or hub the
  second part of the binding still holds where the agent is new, and
  nothing else changes.
- Before the first comparison of a version, a change made between the
  request and the plan (seconds) is not seen.
- After a takeover by another pod, a machine without a digest is held to
  what that pod reads when it plans.
- A lost digest key makes a new one: requests made before are refused
  once, until the next comparison.
- What the intent does not touch may change meanwhile: the rollout keeps
  it as it is.
