# 0258. Each agent has its own identity towards the hub

Date: 2026-12-29

Status: accepted, not built.

## Context

Today attach makes one binding per cluster, and an enrolment revokes the
others ([0038](0038-enrolment-and-sessions.md)). With an agent on every
control plane, a shared key would move between machines, and each enrolment
would cut the others off.

## Decision

- Each container makes its own P-256 key in its directory at its first
  start, and writes its certificate request beside it.
- Attach: `minosctl` reads every control plane's request with the owner's
  talosconfig and sends them in one call, with the attach link's token, held
  in memory, or the owner's sign-in. One binding per agent; no sibling is
  revoked. The agent collects its certificate with a call that proves it
  holds the key.
- No join token enters a machine configuration, a Secret or a file on a
  machine; a cluster of this form refuses an enrolment by token.
- The certificate keeps its seven days and is renewed daily with a new key.
  The hub accepts only the key it signed last for a binding, so a copy and
  its original cannot both renew.
- A new control plane in the manage mode: the active agent reads the new
  agents' requests through Talos and sends them in its term. The hub binds
  them only in the manage mode, for a new machine
  ([0260](0260-known-machines-are-remembered-in-the-cluster.md)) that is a
  control plane, up to 16 agents. In the observe mode `minosctl attach
  --node` binds them.
- Away past seven days: a live sibling sends the request again, and the hub
  reissues for a binding not revoked, the key it signed last, a machine
  still a member. With no sibling, the owner's command.
- One agent is revoked alone. The hub revokes one whose machine left, or
  whose documents are gone, after an hour.
- The API gains `ClusterAgent`: list, get, create from a request, delete to
  revoke.

## Consequences

- An unseen copy of a directory lives a day at most.
- Whoever reads an agent's directory is that agent to the hub until the next
  renewal; it opens nothing in Talos.
- The hub stores public keys and certificates, no hardware identifier.
- Untried: a fresh agent writing its request and collecting its certificate.
