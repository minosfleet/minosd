# 0004. Secrets of clusters created through minosd are not stored

Date: 2026-11-20

## Context

minosd will also create clusters from fresh machines. Talos accepts a
control-plane configuration only with the cluster's CA keys inside, so
creating a cluster or adding a control-plane machine cannot be done without
them. A manager that keeps those keys can hand out the CA of every cluster
it holds when it is compromised; in June 2026 an Omni advisory
(CVE-2026-45726) exposed the CA bundles of imported clusters to read-only
users.

## Decision

- **By default the secrets are never stored in minosd.** They are generated
  on the client side, or by minosd in memory when asked, and handed to the
  owner once.
- **The first configuration of a fresh machine passes through memory
  only.** The full configuration reaches the minosd API; minosd applies it
  to the machine over SideroLink ([ADR-0011](0011-sidero-link.md)), hands
  the secrets to the owner once, and forgets them. On this path the secrets
  are never stored, logged, cached or kept as a delivery copy. It is the
  one exception to "no cluster secrets in transit"
  ([ADR-0003](0003-a-layer-over-the-clusters.md)).
- **Escrow is the owner's option**, per cluster, off unless asked for. The
  escrowed copy is encrypted to a key only the owner holds, so that minosd
  stores it without being able to read it. It can be exported at any time.

## Consequences

- A compromised minosd cannot hand out the CA of any running cluster.
- The price, stated: whoever controls minosd while a cluster is being
  created can see that cluster's keys.
- Decided, not built yet, with a test that after the first-configuration
  operation the payload is in no table, no log line, no trace and no error
  message.
- Creating clusters comes after the first release
  ([ADR-0009](0009-first-release-observes.md)).
- Set aside: a blind end-to-end relay of the configuration from the client
  to the machine.
