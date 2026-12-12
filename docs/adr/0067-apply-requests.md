# 0067. Apply requests: the owner asks through the API, the agent in the manage mode takes them over its link

Date: 2026-11-26

## Context

[0066](0066-agent-apply-engine.md) built the engine and left open how a
rollout is asked for. Long work is a resource with a state, and the
cluster decides what minosd may do. The agent dials out with one credential; the hub reaches
no cluster.

## Decision

- Two switches: the cluster's API setting `apply` (`report`, the default, or
  `onRequest`; absent means `report`), and the agent's mode, set by the
  owner in the cluster and said in every `Hello`; the hub records the mode
  and cannot set it.
- An apply request is a resource under the cluster, created with the intent
  version to apply and an `Idempotency-Key`, read, listed and canceled;
  states `pending`, `sent`, `running`, `done`, `failed`, `canceled` with
  closed reasons; machines carry the engine's closed states. No read
  carries a configuration.
- Two link calls: `ApplyPoll` offers the request only to a manage agent with
  the current intent; `ApplyProgress` reports machines and the end, held to
  the closed lists, and answers `stop` when the request ended at the hub.
- The agent polls every 30 seconds while idle, re-reads the intent and runs
  only the offered version, under its Lease's term, reporting each change.
- A request not taken in ten minutes fails `notTaken`; one unheard for ten
  minutes fails `agentLost`.

## Consequences

- The link carries, for the first time, replies that ask the agent to act,
  only to an agent the owner put in the manage mode.

Later (2026-11-26, after two reviews): a run stops when the hub cannot follow
it; no new machine begins without a taken report; nothing final changes. Chosen machines
([0074](0074-apply-to-chosen-machines.md)); step logs
([0080](0080-apply-log-per-machine.md)); faster rollouts
([0085](0085-rollout-speed.md)).

Later (2026-12-12): a running request is taken over by the next session
([0143](0143-apply-requests-are-taken-over.md)).
