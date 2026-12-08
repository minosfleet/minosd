# 0080. The apply log per machine: the agent's own steps, never Talos's text

Date: 2026-11-29

## Context

An apply request showed each machine's last state and one reason, not what
the agent did before it: which checks passed, how long the try lasted, which
paths the change touched, which gate failed on which machine. Talos's own
answers can quote configuration values, keys included, so they may not
leave the agent.

## Decision

- For each machine the engine keeps a log of its own steps: `planned`,
  `checksBefore`, `readConfig`, `built`, `readAgain`, `sentTry`, `settled`,
  `checksAfter`, `kept`, `rolledBack`. Each has an outcome, a time, and where
  set a reason, the failed gate with the address of the machine it read,
  the seconds waited, and on `built` the intent's paths the change touches.
- Every word is from a closed list; paths are the intent's. No value,
  configuration or text of Talos or Kubernetes is in a step.
- Bounds: 16 steps a machine, 16 paths a step, 128 KiB of paths a run.
- The hub refuses a log with an unknown word, a gate on a step that did not
  fail, paths not of the request's intent, or past its bounds. It keeps the
  log in the request's row and serves it on the request's read.
- The console shows it behind a button in the machine's row, with the
  command for the agent's log.

## Consequences

- The owner sees where an apply failed with nothing of the configuration
  leaving the cluster; Talos's messages are read with `talosctl`.
- An older agent sends no log.
- A request's row grows by up to about 1.7 MB, usually a few kilobytes.

Later: 2026-11-29, [0085](0085-rollout-speed.md): node metadata waits for
the Node; workers may go in batches.
