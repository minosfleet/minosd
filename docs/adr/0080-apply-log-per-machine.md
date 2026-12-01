# 0080. The apply log per machine: the agent's own steps, never Talos's text

Date: 2026-11-29

Status: accepted. Refines [ADR-0066](0066-agent-apply-engine.md) and
[ADR-0067](0067-apply-requests.md).

## Context

An apply request shows each machine's last state and one reason. When a
machine is rolled back or refused, the owner sees why in one word, but not
what the agent did before it: which checks passed, how long the try's
window was, which of the intent's paths the change touched, which gate
failed and on which machine (a control plane's etcd member can fail the
gates of another machine). Talos's own answers would say more, but they
can quote values of the configuration, keys included, and nothing of a
configuration or of Talos's answers may leave the agent.

## Decision

- For each machine of a run the engine keeps a log of its own steps, in
  order: `planned`, `checksBefore`, `readConfig`, `built`, `readAgain`,
  `sentTry`, `settled`, `checksAfter`, `kept`, `rolledBack`. Each has an
  outcome (`done`, `failed`, `skipped`), its time, and where set a reason
  of the engine's list, the gate that failed with the address of the
  machine it read, the seconds of the try's window or of the wait, and on
  `built` the intent's own paths that the change touches.
- Every word is the engine's, from a closed list; the paths are the
  intent's, which the hub already holds. No value, no configuration, no
  text or error of Talos or Kubernetes is in a step.
- Bounds: 16 steps a machine (the newest replaces the last; the rest are
  counted), 16 paths a step (the rest counted), 128 KiB of paths a run.
- The link carries the log with each machine (additive fields); the hub
  refuses a report with a word off its lists, a gate on a step that did not
  fail, paths on another step than `built`, a path that is not the
  request's intent's, or a log past its bounds. When the cluster's intent
  is no longer the request's version, the paths are not kept, only
  counted.
- The hub keeps the log with the request's machines, in the same row, and
  serves it on the request's read; the contract's new words are open enums.
- The console shows the log behind a button in the machine's row, with a
  command for the agent's log in the cluster that names the cluster's kube
  context.

## Consequences

- An owner sees what the agent did on each machine, and where a gate
  failed, without anything of the configuration leaving the cluster.
- Talos's own messages stay on the machine; the agent does not log them
  either, so the console says to read them with `talosctl` there.
- An agent of an earlier version sends no log; its machines show their
  state and reason as before. A new step or gate word reaches older
  clients as an unknown value of an open enum.
- A request's row grows by its log: at most about 1.7 MB at every bound,
  usually a few kilobytes, kept for the newest 100 requests of a cluster.

Later: 2026-11-29, [ADR-0085](0085-rollout-speed.md): a change of node labels and annotations only waits for the Node instead of the settling time; workers may go in batches after the first, control planes always alone.
