# 0017. The agent link: typed calls out to the hub, a join token and a CSR

Date: 2026-11-21

Status: accepted.

## Context

The agent sits behind NAT and outbound-only egress, often port 443 only,
sometimes behind a corporate proxy. Its Talos credential stays in the
cluster ([ADR-0012](0012-agent-holds-os-admin.md)), and it removes secrets
from what it reads ([ADR-0015](0015-allow-list-and-digests.md)), which needs
work on whole messages, not on a byte stream. The hub never speaks the
Talos API itself.

Lessons from advisories of comparable projects:
- **CVE-2024-22030** (Rancher): agents could be hijacked by whoever took over
  the server's address, an expired domain or a DNS record.
- **CVE-2026-4740** (Open Cluster Management): an admin of a managed cluster
  forged a certificate-renewal request that the hub approved, gaining other
  clusters and the hub.

Reverse tunnels considered (November 2026):
- `rancher/remotedialer` (Apache-2.0) is an L4 dialer: the hub would need
  the cluster's Talos credentials or would get a raw pipe to whatever the
  agent lets it dial. Its back-pressure is advisory, with no hard memory
  cap. Of its 35 commits from late August to early November 2026, three
  came from two people and the rest from a bot.
- `apiserver-network-proxy` is L4 as well, and built for one cluster's
  control plane reaching its own nodes.

## Decision

- **The agent makes typed calls out to the hub over HTTPS** with connect-go
  v1.21.1 (Apache-2.0): gRPC on the wire, the Connect protocol over HTTP/1.1
  as a fallback.
- **Unary and server-streaming calls only:** `Hello`, `Report` (a snapshot
  or a delta) and `Heartbeat`. No bidirectional stream.
- **No L4 tunnel.** The agent of the first release has no method that
  receives commands, so even a compromised hub cannot ask it to do
  anything.
- **First contact:** the attach manifest carries a single-use, short-lived
  join token and a pin of the hub's CA; the agent does not trust the
  system's CA store for the hub. The agent creates its key in the cluster
  and sends a CSR with the token. The hub issues a short-lived client
  certificate bound to the cluster's ID and renews it over mTLS, only for
  the same ID.
- **The agent** is built on the Talos machinery v1.14.5 and reaches the
  Talos API at `talos.default` with the credentials mounted in its pod.

## Consequences

- When management comes, commands travel down as data: the agent
  subscribes to a server stream and returns each result with a call of its
  own, and it checks each command against its mode.
- grpc-go was the close alternative and is already linked through the
  Talos machinery, but it needs HTTP/2 end to end and a listener of its
  own.
- The hub's CA and the join flow are a new piece of PKI: a written threat
  model comes before the code, and replay and rate limits apply per agent.
- Not built yet.

Later: what the calls carry and what the hub and the agent do when a
connection breaks, a reply is lost, a request arrives twice or a second
process holds the certificate is in
[ADR-0033](0033-agent-link-protocol.md) (2026-11-22).

Later (2026-11-23): the enrolment, the renewal and `Hello` are built. How an agent without a certificate reaches the hub, and why the link speaks the Connect protocol alone and not gRPC, is decided in [ADR-0038](0038-enrolment-and-sessions.md).

Later: what the hub's CA signs, how long a certificate lives, the binding that ties a certificate to one attach, and where the CA key is kept are decided in [ADR-0035](0035-link-ca.md).

Later: 2026-12-07. The agent reaches the Talos API at `talos.default` and at the API servers' addresses it learned from Talos, port 50000, so that it reaches Talos without the cluster's DNS. See [ADR-0119](0119-talos-without-cluster-dns.md).
