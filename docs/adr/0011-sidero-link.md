# 0011. SideroLink for fresh machines and created clusters

Date: 2026-11-20

## Context

To create clusters minosd must reach machines with no cluster yet, also
behind NAT. SideroLink is the WireGuard link built into Talos. Read in
Talos v1.14.6 and `siderolabs/siderolink` v0.3.18: on a fresh machine the
link peer is `os:admin` with no credential; on an installed node the link is
only a network path; a machine has room for one link; a link given as a
kernel argument is copied into every install and cannot be removed.
`siderolabs/siderolink` (MPL-2.0) is the protocol's reference but fails the
dependency test (one vendor, no outside users, a privileged test server).

## Decision

- SideroLink is the path for fresh machines and for creating clusters; the
  link setting reaches a machine as a configuration document, never a
  kernel argument.
- Protocol and tunnel code from `siderolabs/siderolink`, pinned, as a named
  exception; the WireGuard layer is our own on wireguard-go in user space,
  so minosd needs no privileges.
- The endpoint's requirements: encrypted enrolment, expiring and revocable
  join tokens, a per-machine token bound on first contact, approval or
  declaration before a machine is admitted, reach to minosd's own address
  only, per-machine limits, replies treated as untrusted.
- On a created cluster the link stays by default and gives no authority;
  on an attached cluster the agent stays the link
  ([0002](0002-agent-in-the-cluster.md)).

## Consequences

- Stated: a machine with the link setting and no configuration can be
  configured only through minosd, or is re-imaged.
- Not built; a trial on real machines comes before its design is fixed.
