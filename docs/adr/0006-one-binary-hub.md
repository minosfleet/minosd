# 0006. A hub: one static binary with its own HTTP API and a small store

Date: 2026-11-20

## Context

minosd is a hub, as in Rancher: one place that people and tools talk to,
with the clusters behind it, and room to grow new capabilities later. It
must not need a cluster of its own to run, and it must not become a second
store of cluster configuration.

## Decision

- **One static binary**, `minosd`, with its own HTTP API and a small store of
  its own: SQLite by default, PostgreSQL for high availability.
- **No Kubernetes cluster is needed to run it**, and its API is not a set of
  CRDs. It is to run on a virtual machine, in Docker, or in Kubernetes.
- **A Helm chart is packaging of the same binary**, not a different product.
- The hub grows by adding API resources
  ([ADR-0005](0005-api-first.md)).

## Consequences

- Installing minosd is to be a matter of running one binary; a small fleet
  needs no database server.
- High availability needs PostgreSQL.
- Set aside: a Kubernetes-native control plane. It needs a host cluster,
  whose etcd becomes a store of cluster configuration.
- Decided, not built yet: there is no `minosd` binary and no chart yet.

Later: roles in the one binary, scaling seams and the chart's practice are
decided in [ADR-0016](0016-roles-and-scaling-seams.md), and the store in
[ADR-0020](0020-storage.md).
