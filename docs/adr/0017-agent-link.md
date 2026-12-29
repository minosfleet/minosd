# 0017. The agent link: typed calls out to the hub, a join token and a CSR

Date: 2026-11-21

## Context

The agent sits behind NAT and outbound-only egress, often 443 only. Its
Talos credential stays in the cluster ([0012](0012-agent-holds-os-admin.md))
and it filters whole messages ([0015](0015-allow-list-and-digests.md)).
Advisories of comparable projects: CVE-2024-22030 (Rancher agents hijacked
through a taken-over server address) and CVE-2026-4740 (a forged renewal
approved by the hub). L4 tunnels (remotedialer, apiserver-network-proxy)
would give the hub a raw pipe or need the cluster's credentials.

## Decision

- The agent makes typed calls out to the hub over HTTPS with connect-go
  (Apache-2.0); unary and server-streaming calls only, no tunnel.
- The agent of the first release has no method that receives commands.
- First contact: the attach manifest carries a single-use, short-lived join
  token and a pin of the hub's CA (the system store is not trusted for the
  hub). The agent makes its key in the cluster and sends a CSR; the hub
  issues a short-lived certificate bound to the cluster's id and renews it
  over mTLS for the same id only.
- The agent uses the Talos machinery and reaches Talos at `talos.default`
  with the credentials mounted in its pod.

## Consequences

- When management comes, commands travel down as data and the agent checks
  each against its mode.
- The hub's CA is new PKI: a threat model before the code.

Later: the protocol ([0033](0033-agent-link-protocol.md)); enrolment and
Connect only ([0038](0038-enrolment-and-sessions.md)); the CA
([0035](0035-link-ca.md)); Talos reached without cluster DNS
([0119](0119-talos-without-cluster-dns.md)).

Later: 2026-12-29, on Talos 1.15 no join token enters the cluster, and each
agent has its own binding ([0258](0258-each-agent-has-its-own-identity-towards-the-hub.md)).
