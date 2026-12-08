# 0078. The agent compares and applies each machine on the text and the layers that reach it

Date: 2026-11-27

## Context

An intent holds a text and targeted layers
([0076](0076-targeted-intent-layers.md)); the agent compared and applied the
text alone. An older agent drops fields it does not know, so it would apply
the text without the layers while the console says the intent was applied.
A label layer could also select a machine by a label the same rollout set.

## Decision

- The agent says `intent_layers` in every `Hello`; the hub records it with
  that session's epoch and gives an intent with layers only to such a
  session. To any other it answers that there is no intent, and an apply
  request on it is refused (409 `agentCannotLayer`).
- The agent is given the text and the layers in effect order, targets resolved
  to a role, node labels, or the machine's address. A machine layer the hub
  cannot resolve refuses an apply request (409 `machineLayerUnresolved`).
- Per machine the agent merges the parts that reach it as Talos's patcher
  would: the last value wins, appended lists keep every part's elements, a
  field Talos replaces whole takes the last part's value. A path of one
  part under a path of another is refused, not merged. Every refusal of the engine applies to the merged
  leaves, on the same safe path.
- The agent reads node labels from Talos's node status before comparing and
  once for every machine at a rollout's start; unreadable labels refuse
  (`labelsUnknown`).
- Each report path names the layer that holds it; the hub accepts only paths
  it can attribute.

## Consequences

- With mixed versions a cluster with layers stays "not compared" until its
  agent is updated.
- A label set by someone else after the reading is not chased.
