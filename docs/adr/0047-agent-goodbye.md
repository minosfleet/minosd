# 0047. The agent says goodbye only when its own Deployment is going

Date: 2026-11-24

## Context

After `minosctl detach` the hub showed the cluster connected for five
minutes, then disconnected with advice to check a pod the owner removed on
purpose ([0041](0041-disconnected-from-the-last-report.md)). Consul clients
leave on terminate and show as "left"; serf's lesson is that a leave must
lose to any later registration. Background deletion removes a Deployment
before its pods, so at SIGTERM it is usually gone; a rollout or drain leaves
it in place.

## Decision

- On SIGTERM the agent reads its own Deployment once, by name. If it is gone
  or being deleted, it sends one `Leave` in its session, within two seconds,
  no retry; any other answer sends nothing.
- The agent's Role gains `get` on its own Deployment by name, in the attach
  inventory.
- The hub takes `Leave` only from the active session (binding, epoch,
  stream); it records `detached` and ends the session as its timeout would.
- The contract gains the attachment state `detached`, recorded, not
  computed, until a granted `Hello`, an enrolment or a snapshot records
  `connected` again.
- `minosctl detach` deletes the Deployment first in the foreground and waits
  for its pods before deleting the Role.

## Consequences

- A detached cluster shows as detached within seconds.
- The goodbye is a courtesy: detach never waits for it, and a lost one
  leaves the silence rule as before.
- A Deployment deleted by hand shows the same; the protocol model is
  unchanged (a timer firing early).

Later: a pod that gives up the Lease hands over instead
([0112](0112-the-session-goes-with-the-lease.md)).
