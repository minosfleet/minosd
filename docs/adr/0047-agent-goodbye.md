# 0047. The agent says goodbye only when its own Deployment is going

Date: 2026-11-24

Status: accepted. Refines [ADR-0038](0038-enrolment-and-sessions.md),
[ADR-0041](0041-disconnected-from-the-last-report.md) and
[ADR-0036](0036-detach-needs-the-owners-record.md).

## Context

After `minosctl detach` the hub showed the cluster as connected until the
agent had been silent for five minutes
([ADR-0041](0041-disconnected-from-the-last-report.md)), then as
disconnected, with advice to check a pod that the owner had removed on
purpose.

Few comparable agents announce that they leave (read 2026-11-24). Consul
clients leave on terminate and are then shown as "left" instead of
"failed"; Tailscale's ephemeral nodes log out on exit. Open Cluster
Management, Rancher and Argo CD detach from the hub's side, and a removed
agent shows as unknown. Kubernetes leader election may release its lease
on cancel, with expiry as the fallback. What went wrong for others: a
cached leave that won over a newer join (serf), so a leave must lose to
any later registration. In Kubernetes, background deletion removes the
Deployment at once and its pods afterwards, so at its pod's SIGTERM the
Deployment is usually gone; a rollout or a node drain leaves it in place.

## Decision

- On SIGTERM the agent reads its own Deployment once, by name. Gone, or
  marked as being deleted: it sends one `Leave` in its current session,
  within two seconds for the read and the call together, no retry, and
  exits. Any other answer, Forbidden or an error included, sends nothing.
- The agent's Role gains `get` on its own Deployment, by name. It is in the
  attach inventory and goes with the Role at detach. An agent attached by
  an older `minosctl` is refused the read and says no goodbye.
- The hub takes a `Leave` only from the active session: its binding, epoch
  and stream, held as a chunk is. Any other is `Fenced` and changes
  nothing. Taken, it records the attachment as `detached` and ends the
  session as its timeout would; nothing else changes and nothing is sent
  to the cluster.
- The contract gains the attachment state `detached` ("detached by the
  owner" in the interface). It is recorded, not computed: it stays,
  whatever the time, until a granted `Hello`, an enrolment or a published
  snapshot records `connected` again; from then the silence rule applies.
- `minosctl detach` already deletes the agent's Deployment first, in the
  foreground, and waits for its pods before it deletes the Role: the
  Deployment is still there, marked, while the pod ends, and the Role
  still lets the agent read it.

## Consequences

- A detached cluster is shown as detached by its owner within seconds, not
  as an agent offline after five minutes.
- The goodbye is a courtesy. Detach never waits for the hub, and a lost or
  refused goodbye leaves the cluster to be shown disconnected after the
  silence, as before.
- Deleting the agent's Deployment by hand is shown the same way: the hub
  cannot tell who deleted it.
- The link's protocol model is unchanged: a goodbye is its session timer
  firing early, which the model allows.

Later (2026-12-06): a pod that gives up the Lease without a goodbye now ends its
session with a hand-over, which is not a goodbye
([ADR-0112](0112-the-session-goes-with-the-lease.md)).
