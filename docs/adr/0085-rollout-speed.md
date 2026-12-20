# 0085. Rollout speed: node metadata waits for the Node, workers go in batches after the first

Date: 2026-11-29

## Context

The engine applies a change one machine at a time in Talos's try mode, then
waits past the node-monitor grace period (80 s) before its gates: about 90 s
a machine, five hours for a label on 200 machines. A node label or
annotation restarts no kubelet: Talos writes it to the Node itself.
Comparable systems default to one at a time but let the owner take several
after a first that passed, control planes always alone.

## Decision

- When every leaf a change sets or removes is a node label or annotation,
  the engine waits after the try until the Node shows them, at most 30 s,
  then reads the usual gates. The Node is read through Talos's `NodeStatus`:
  no new right. A Node that does not show it fails `nodeNotShown` and the try
  goes back. Other leaves keep the settling time.
- An apply request may carry `workersAtOnce`, `"1"`-`"50"` or `"1%"`-`"50%"`,
  at most 50 a batch. Control planes and the first worker go alone; then
  workers go in batches, each machine on its own try, gates and log, every
  control plane gated before each batch. A machine that does not end
  confirmed stops every later batch.
- The agent says `apply_batches`; the hub refuses `workersAtOnce` for an
  agent that does not (409 `agentCannotBatch`).

## Consequences

- A label change costs about 15 s a machine; with batches of ten, 200
  machines take minutes.
- The gates do not see what a label does to workloads; the default stays one
  worker at a time.
- A label Talos cannot write now fails `nodeNotShown` and is rolled back,
  where before it was confirmed and silently not applied.
- The hub is upgraded before the agents.

Later (2026-12-20): the gate of every control plane, before a batch or a
control plane: one failing is read every poll for up to 80 s, passing
after three reads in a row, then, the run's term asked again, once
more. A flap with good stretches of three reads passes, as after a try.
