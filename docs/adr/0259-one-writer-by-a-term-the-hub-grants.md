# 0259. One writer at a time, by a term the hub grants

Date: 2026-12-29

Status: accepted, not built. On Talos 1.15 it replaces the Lease of
[0040](0040-agent-process.md).

## Context

On Talos 1.15 the agents run outside Kubernetes, one on every control plane.
No Talos write takes a precondition, so one writer must hold by time.

## Decision

- At any moment at most one agent of a cluster may begin a call that changes
  a machine or a Kubernetes object. Only manage agents write.
- The hub grants a term to one manage agent, renewed every 10 s. The agent
  writes until 75 s after it sent the renewal last answered; the hub gives
  the term to another 90 s after it committed it. While a step may cut the
  agent's road to the hub: 3.5 and 4 minutes.
- The hub waits for the latest end of every bound it committed, also after a
  revocation. The agent shortens its window when it asks for less, answered
  or not, and takes only the answer to its latest request.
- After a start the hub grants nothing for four minutes, except to an agent
  whose window is still open by its own count; two such claims get none. The
  store's record of a holder decides nothing.
- The agent takes the largest time elapsed on its monotonic, boot-time and
  wall clocks, and after a gap asks the hub before it writes. Its term lives
  in its memory only, so a new process holds none.
- One link process answers, only while its owner row in the store is under
  20 s old.
- Cut off, an agent stops at its window's end; its try is not kept, so Talos
  takes it back. The next holder reads the state first.
- The rules in full: [agent-writers.md](../design/agent-writers.md).

## Consequences

- A start of the hub holds writes for up to four minutes. An agent that dies
  is followed after 90 s; one that stops in order hands over at once.
- Stated limits: a pause between check and send; a machine paused or cloned
  whose clocks all miss it; two hubs on two stores with one link CA; a Talos
  call accepted before the end that acts after it.
