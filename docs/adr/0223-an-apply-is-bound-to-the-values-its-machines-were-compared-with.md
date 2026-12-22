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

- A change by hand after the comparison is kept: the machine is refused,
  no further one is begun, and the next comparison shows what is there. A
  change made before the rollout began refuses it whole.
- The link's fields are optional: with an earlier hub the plan's reading
  still binds.
- Before the first comparison of a version, a change made between the
  request and the plan (seconds) is not seen.
- A pod that takes a rollout over runs a machine again after its try went
  back only when the request's digest, or what the machine keeps under the
  try, says what it held before. Otherwise it ends rolled back.
- A lost digest key makes a new one: requests made before are refused
  once, until the next comparison.
- What an intent of patches does not name may change meanwhile, and is
  kept. The other forms take such values away: there a change refuses.
