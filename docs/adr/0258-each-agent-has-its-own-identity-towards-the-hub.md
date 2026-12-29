# 0258. Each agent has its own identity towards the hub

Date: 2026-12-29

Status: accepted, not built.

## Context

Today a cluster has one binding, and an enrolment revokes the others
([0038](0038-enrolment-and-sessions.md)). With an agent on every control
plane, each enrolment would cut the others off.

## Decision

- Each container makes its own P-256 key and certificate request in its
  directory at its first start.
- Attach: `minosctl` reads every control plane's request with the owner's
  talosconfig and sends them in one call, with the attach link's token in
  memory or the owner's sign-in. One binding per agent, no sibling revoked;
  the agent collects its certificate by proving it holds the key.
- No join token enters a machine; a cluster of this form refuses an
  enrolment by token.
- The certificate keeps its seven days and is renewed daily with a new key.
  A renewal with a superseded key revokes the binding and is reported. A
  certificate of the hub's own CA for the binding, newer than the store's
  record, is accepted.
- A new control plane in the manage mode: the holder of the term sends the
  new agents' requests, read through Talos. The hub takes its word that the
  machine is new
  ([0260](0260-known-machines-are-remembered-in-the-cluster.md)) and a
  control plane, binds up to 16 agents, and tells the owner by an event. In
  the observe mode `minosctl attach --node` binds them.
- Away past seven days: a live sibling resends the request, and the hub
  reissues for a binding not revoked, its last key, a machine still a
  member. With no sibling, the owner's command.
- One agent is revoked alone; the hub revokes one whose machine left, or
  whose documents are gone, after an hour.
- `ClusterAgent` in the API: list, get, create from a request, delete to
  revoke.

## Consequences

- A copied directory and its original both lose the binding at the second's
  renewal, within a day, also after a restore of the hub.
- Whoever reads an agent's directory, a pod with uid 0 and the host's `/var`
  included, is that agent to the hub until the next renewal, opening nothing
  in Talos.
- The hub stores keys and certificates, no hardware identifier.
- Untried: a fresh agent writing its request and collecting its certificate.
