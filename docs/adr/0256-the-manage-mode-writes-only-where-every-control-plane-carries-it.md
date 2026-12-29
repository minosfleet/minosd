# 0256. The manage mode writes only where every control plane carries it

Date: 2026-12-29

Status: accepted, not built.

## Context

A take-back may cover some control planes. An apply replaces the whole
configuration without a precondition: a take-back between the agent's read
and send is undone.

## Decision

- No agent writes anywhere, workers included, unless every control plane
  carries the manage pair with one grant, can be read, and holds no record
  of that grant. A control plane is an etcd member or a machine configured
  as one. A new one does not count until the write that puts the agent on
  it, the only one allowed meanwhile.
- `manage on` writes a new random grant into the manage container's
  arguments. Before every send, tries included, the agent syncs a record,
  "sending, grant G, read version v", into its own directory, which a
  take-back leaves. The call ends with the version check: at v+1 the record
  is cleared, and when Talos refused before changing anything (an apply in
  progress, an invalid configuration). Else it stays: taken back.
- Agents read records through Talos, never the hub; an unreadable directory
  counts as holding one.
- The agent reads its own documents in the call that sends, and leaves 10 s
  between sends to a machine.
- `manage off` and `manage on` name every control plane, new ones included,
  and check once after 30 s: `off` that no manage process runs, `on` that
  every machine has the new grant. Each fails naming the machine.

## Consequences

- Any other apply between the agent's read and its check, a `talosctl patch`
  included, or the agent's death between them, turns the mode off; `manage
  on` brings it back.
- Talos refuses a take-back while an apply runs: run it again.
- A dead, unreadable or reset control plane stops every apply. The way out:
  remove its etcd member or `minosctl attach --node`, then `manage on`.
- An apply of equal text moves the version too: re-applying on a timer turns
  the mode off when it meets the agent's send. Any accepted apply that is
  not a try ends a try and keeps its change. Never take it back staged.
- Limits: a record goes with its machine's reset or removal. A send without
  a try leaves documents a take-back removed, silent, until the owner's
  check.
- Untried: the race; a record read through Talos. Argued in
  [agent-writers.md](../design/agent-writers.md).
