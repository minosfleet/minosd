# 0243. An upgrade is checked before it is asked for, and a finding is accepted by name

Date: 2026-12-24

## Context

The wizard's checks said "checked on a minor step" of removed APIs, removed
flags and image signatures: they depend on the version chosen, so only the run
looked, after the button. A refusal named no flag and no object, and nothing
could move past one, though the owner may know that the use does not matter.

## Decision

- A check of an upgrade is a resource of its own
  (`/clusters/{clusterId}/upgrade-checks`), not a request that ends early: a
  request is a thing that changes machines, and its history stays that.
- The agent answers with the start of a run on a run that goes no further, so a
  check cannot say another word than a request made now would. It writes
  nothing: the dry run reads Talos's inventory, which a sync creates where there
  is none.
- What the version removes and the cluster uses is a **finding**, named
  `kind/component/value` from the fixed lists of the pre-checks' library. A
  request accepts findings by name (`acceptedFindings`). The agent looks again
  and refuses what was not accepted. The audit log has an entry for each.
- Nothing else can be accepted: signatures, the version path, Talos's support,
  etcd's health, control planes that differ.
- `bootstrapManifests: leave` skips the sync of the bootstrap manifests. The
  check lists what the sync would write, by name, a Secret without one.
- An answer is a cache: kept for an hour, 20 checks of a cluster.

## Consequences

- An agent of an earlier release says nothing of checks: it is asked for none,
  and a request that accepts something is refused `agentCannotCheck` (409). The
  wizard shows its rows as before.
- A check that got no answer stops nobody: the run checks again.
- A person can move an upgrade past a removed flag, and a component that does
  not start with it is taken back by the gates of its own step.
