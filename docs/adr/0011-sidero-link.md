# 0011. SideroLink for fresh machines and created clusters

Date: 2026-11-20

## Context

To create clusters, minosd must reach machines that have no cluster yet,
also behind NAT. SideroLink is the link built into Talos: the machine
connects outward over WireGuard. Read in the source of Talos v1.14.6 and
`siderolabs/siderolink` v0.3.18 (November 2026):
- on a fresh machine with the link configured, the maintenance API listens
  only on the link, and the link peer is `os:admin` with no credential;
- on an installed node the link is only a network path: the Talos API still
  demands a certificate of the cluster;
- a machine has room for one link;
- given as a kernel argument, the link setting is copied into every install
  and upgrade and cannot be removed afterwards.

`siderolabs/siderolink` (MPL-2.0) is the reference of the protocol. By the
project's own test for dependencies it is not a proven block: 11 stars, one
vendor, and no outside users of its server side, whose reference server
calls itself a test server. Its device layer needs `NET_ADMIN` and a TUN
device.

## Decision

- **SideroLink is the path for fresh machines** and for creating clusters
  from them. A machine connects outward, appears in a list of waiting
  machines, and is configured through the link
  ([ADR-0004](0004-secrets-of-created-clusters.md)).
- **The link setting reaches a machine as a configuration document**, never
  as a kernel argument.
- **The server:** the protocol definitions and the tunnel code come from
  `siderolabs/siderolink`, pinned: a named exception to the dependency
  test, because it is the reference of a protocol present in every Talos
  node. The WireGuard device layer is our own, on
  wireguard-go (MIT) in user space: minosd needs no privileges, and fresh
  machines are reachable only from inside its process.
- **Requirements of the endpoint**, because a fresh machine obeys whoever
  answers on the link and the protocol has no attestation: encrypted
  enrolment only; join tokens that expire, can be revoked and are limited in
  use; a per-machine token bound on first contact; a new machine waits until
  the owner approves it or it was declared beforehand through the API; each
  machine can reach only minosd's own address on the link; limits per
  machine on enrolment, traffic and events; machine replies treated as
  untrusted; the link keys guarded as fleet-level secrets.
- **On a cluster created through minosd the link stays by default**, as a
  direct path to every node, also when Kubernetes is down. It gives minosd
  no authority. The owner removes it with one change of configuration.
- **On an attached cluster the agent stays the link**
  ([ADR-0002](0002-agent-in-the-cluster.md)). SideroLink is an option the
  owner may switch on per cluster; minosd refuses to add it where a link
  already exists.

## Consequences

- Stated limit: a machine that carries the link setting and has no
  configuration (fresh, or reset) can be configured only through minosd.
  Without minosd it is re-imaged.
- Stated costs of keeping the link: network reach to the nodes past their
  own firewall, and a reset node returns to the hub's full control.
- Not built. It comes after the first release
  ([ADR-0009](0009-first-release-observes.md)), and a trial on real machines
  comes before its design is fixed: enrolment to an unprivileged endpoint, a
  configuration applied through it, whether the link survives installation,
  the mode that carries the link over port 443, and what removing it leaves
  on a node until its next reboot.
- Not decided yet: whether new machines are admitted by default only with
  the owner's approval or only when declared beforehand, and whether minosd
  receives events pushed over the link.
