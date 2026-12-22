# 0232. An upgrade waits for the agent's rollout before a step on the agent's own machine

Date: 2026-12-22

Status: accepted. Amends [ADR-0121](0121-own-machine-handed-to-the-standby.md).

## Context

Right after `manage on` the agent's Deployment rolls: pods that manage run
beside one of the template before, which only observes. On a stand a run
was handed over then, with a new pod ready to take it. The old pod took
the Lease first, and the hub ended the request, with no machine changed.
A reboot of the agent's machine would give the Lease away the same way,
with the machine in its step.

## Decision

- Before a step on its own machine the agent waits until no pod of another
  template is left that has not finished.
- It waits at most three minutes in one run and tells the hub of the run
  meanwhile, so a cancel ends the wait and a pause asked during it comes
  before the next step.
- After three minutes it goes on as without a standby.

## Consequences

- No new right or object in the cluster.
- An upgrade asked right after `manage on` starts up to about a minute
  later on the agent's machine.
- A pod of another template that never goes (a failed agent update, a node
  that is off) costs each run the three minutes.
- Not covered: the active pod lost during the rollout while another machine
  is in a step, and a rollout longer than the wait. The request may then
  end with that machine cordoned.
