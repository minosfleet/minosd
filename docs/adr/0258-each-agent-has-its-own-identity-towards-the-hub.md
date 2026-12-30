# 0258. Each agent has its own identity towards the hub

Date: 2026-12-29

Status: accepted, not built.

## Context

Today a cluster has one binding; an enrolment revokes the others
([0038](0038-enrolment-and-sessions.md)), and would cut off agents on other
control planes.

## Decision

- Each container makes its own P-256 key and request in its directory.
- Attach: `minosctl` reads every control plane's request with the owner's
  talosconfig and sends them in one call, with the attach link's token in
  memory or the owner's sign-in. One binding per agent, no sibling revoked;
  the agent collects its certificate by proving it holds the key.
- No join token enters a machine; a cluster of this form refuses an
  enrolment by token.
- The certificate keeps its seven days and is renewed daily with a new key,
  synced before it is sent, and sent until answered. Under the previous key,
  a renewal asking for the key already signed gets that certificate again;
  asking for any other revokes the binding, reported. A certificate of the
  hub's own CA for the binding, newer than the store's record, is accepted.
  Another call under any other key is refused, reported once per key; a
  renewal under one revokes. Refused, the agent renews once, then stops.
- A new control plane in the manage mode: the holder of the term sends the
  new agents' requests, read through Talos. The hub takes its word that the
  machine is new
  ([0260](0260-known-machines-are-remembered-in-the-cluster.md)) and a
  control plane, binds up to 16 agents, and tells the owner by an event. In
  the observe mode `minosctl attach --node` binds them.
- Away past seven days: a live sibling resends the request, for a binding
  not revoked, its last key, a member; else the owner's command.
- One agent is revoked alone; the hub revokes one whose machine left, or
  whose documents are gone, after an hour.
- `ClusterAgent` in the API: list, get, create from a request, delete to
  revoke.

## Consequences

- A copy that renews ends both within a day, also after a restore of the
  hub; one that does not, at the original's second renewal. A valid old copy
  can end the binding, not use it.
- Whoever reads an agent's directory, a pod with uid 0 and the host's `/var`
  included, is that agent to the hub until then; Talos stays closed.
- The hub stores keys and certificates, no hardware identifier.
- Untried: a fresh agent writing its request and collecting its certificate.

Later: 2026-12-30, every call held to these keys; a renewal under another
revokes.

Later: 2026-12-30, the proof of a Pickup is a signature over the
connection's TLS channel binding (RFC 9266) and the request; the hub
signs at EnrolMachines and Pickup answers that certificate until the
first renewal, within its seven days; no binding's first, current or
previous key is bound again.
