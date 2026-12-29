# 0256. The manage mode writes only where every control plane carries it, and a take-back met by an apply holds

Date: 2026-12-29

Status: accepted, not built.

## Context

An owner may take the mode back on some control planes only. Talos takes no
precondition on an apply, which replaces the whole configuration. A
take-back landing between the agent's read and send would be undone. An
owner's apply during the agent's try ends Talos's timer for it.

## Decision

- A machine without the manage pair runs no manage code.
- The active agent writes to no machine, workers included, unless every
  control plane carries the pair, can be read, and holds no take-back mark.
  A control plane is an etcd member or a machine configured as one. This is
  checked before every send. A new control plane does not count until the
  write that puts the agent on it, the only one allowed meanwhile.
- The agent reads its own documents in the same call as the send, and sends
  nothing after SIGTERM.
- Every change of the engine is a try. If the version after the agent's send
  is not the one it read plus one, another apply met it: the try is not
  kept, so Talos takes it back, and the agent marks itself taken back.
- The mark: `manage on` writes a new random grant into the manage
  container's arguments. On SIGTERM a manage agent reads its own document;
  if it is gone, it writes "taken back at this grant" into its directory. An
  agent holding the mark for its grant writes nothing, and says so.
  Documents put back by a race carry the old grant; only a new `manage on`
  clears the mark.
- `manage off` checks after 30 s that no manage container is left, and
  repeats once.

## Consequences

- A dead member, or one the agent was taken off, stops all applies.
- Stated limit: a machine that stops in that second, before the mark is
  written, keeps documents the take-back removed. The owner checks after a
  take-back; `manage off` does.
- An apply without a try leaves raced documents in place, marked and silent,
  until that check.
- Untried: the version moving by one per apply; the race. The argument:
  [agent-writers.md](../design/agent-writers.md).
