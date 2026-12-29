# 0256. The manage mode writes only where every control plane carries it

Date: 2026-12-29

Status: accepted, not built.

## Context

An owner may take the mode back on some control planes only. An apply
replaces the whole configuration, with no precondition: a take-back landing
between the agent's read and send is undone.

## Decision

- No agent writes anywhere, workers included, unless every control plane
  carries the manage pair with one grant, can be read, and holds no record
  of that grant. A control plane is an etcd member or a machine configured
  as one. A new one does not count until the write that puts the agent on
  it, the only one allowed meanwhile.
- `manage on` writes a new random grant into the manage container's
  arguments. Before every send, tries included, the agent writes and syncs a
  record, "sending, grant G, read version v", into the observing agent's
  directory on its machine. It clears it when the version is v+1 after the
  send, or when Talos refused it. A record left means taken back.
- Every agent reads the records through Talos, never the hub; an unreadable
  directory counts as holding one.
- The agent reads its own documents in the call that sends, and leaves 10 s
  between sends to a machine.
- `manage off` names every control plane, new ones included, checks once
  after 30 s, and fails naming any machine still running a manage container.

## Consequences

- Any other apply between the agent's read and its check, a `talosctl patch`
  included, or the agent's death between send and check, turns the mode
  off; `manage on` brings it back.
- Talos refuses a take-back while an apply runs: run it again.
- A dead, unreadable or reset control plane stops every apply. The way out:
  remove its etcd member with `talosctl`, or `minosctl attach --node` and
  `manage on`.
- A take-back during the agent's try keeps the try's change. Never take the
  mode back in the staged mode.
- Stated limit: a reset of the data partition loses a record; run `manage
  on` after one. A send without a try leaves documents a take-back removed,
  silent, until the owner's check.
- Untried: the race; a record read through Talos. The argument:
  [agent-writers.md](../design/agent-writers.md).
