# 0114. Upgrade requests in steps: a pause after each step, held by the hub, never while a node is cordoned or a change is tried

Date: 2026-12-06

## Context

An upgrade request could pause once, after its first worker. Owners want to
look at each machine before the next, or stop a request without canceling
it. A pause must leave the cluster no worse than between two machines: no
node cordoned, no drain under way, no try pending, no machine installed and
not rebooted.

## Decision

- A step is one machine for kind `talos`; for `kubernetes` a machine's
  kubelet with its drain, and, where control planes' static pods move first,
  one step per control plane for them.
- Step mode (`pauseAfterEachStep`, at creation or by `POST .../pause`)
  pauses after every step done; workers then go one at a time. `resume`
  runs exactly one next step; `run-without-pauses` ends step mode.
- The hub's word on where to pause rides on the offer and on every report
  answer.
- A paused report names the next step; a resume is taken only
  for the step the agent waits before.
- A pause holds nothing: no pending try, no node the run cordoned (nor one
  it cannot give back), no machine mid-step except a control plane between
  its static pods and kubelet. Otherwise the request ends (`unexpected`).
- Nothing times out while paused. A new session takes a paused request over
  after two minutes and pauses again before its first step.
- The agent says `upgrade_steps`; without it step mode is refused (409
  `agentCannotStep`).

## Consequences

- A paused request holds its cluster without an end in time.
- A cordon the agent cannot give back ends the request at the pause instead
  of pausing; the owner uncordons and asks again.

Later: a run handed to the standby pod is taken over at once, not after
two minutes ([0121](0121-own-machine-handed-to-the-standby.md)).

Later: 2026-12-22: a canceled pause waits ten minutes for its agent from
the cancel, not from the agent's last word before a long pause.
