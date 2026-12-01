# 0016. One binary with roles and scaling seams; Kubernetes practice in the chart

Date: 2026-11-21

Status: accepted.

## Context

minosd should scale and follow Kubernetes practice from the start, and the
question was whether that means separate services for separate tasks.
What comparable projects show (their documentation, November 2026):
- Rancher's smallest published tier is 150 clusters and 1,500 nodes on
  4 vCPU and 16 GB. minosd's first users run 10 to 200 nodes.
- Istio merged its control-plane services into one `istiod` in 2020: one
  team, components released together, little gain from scaling them
  separately.
- Loki and Mimir ship one binary with `-target` roles.
- Teleport routes agent tunnels across proxies through a shared registry;
  its documented proxy peering is for its Enterprise edition.
- argocd-agent's hub has no high availability yet.

## Decision

- **Three products:** `minosd` (the hub), `minosd-agent` (in each cluster, a
  separate image by nature) and `minosctl` (the client).
- **The hub is one binary** with internal modules behind interfaces: API,
  agent gateway, sign-in and rights, background jobs, store. A role flag
  `--role=api|gateway|worker|all` selects them; the default is `all`. On a
  virtual machine or in Docker it is one process. In Kubernetes, one
  Deployment per role is a packaging change of the same binary, made when
  measured load asks for it.
- **Scaling seams, built in the first release:**
  - a store interface for SQLite and PostgreSQL;
  - an agent registry interface (which replica holds which agent), with an
    in-process implementation first;
  - stateless API handlers;
  - leader election for singleton jobs: a Lease in Kubernetes, a database
    lock elsewhere.
- **Kubernetes practice in the Helm chart, from the first release:**
  - Pod Security Standards "restricted": non-root, all capabilities dropped,
    seccomp `RuntimeDefault`, a read-only root filesystem;
  - probes, requests and limits, a preStop hook and a grace period for
    graceful termination;
  - a PodDisruptionBudget when there is more than one replica, and a
    NetworkPolicy;
  - Prometheus metrics, structured logs, optional traces;
  - configuration from files and environment, secrets as files only;
  - a chart test on a real cluster.

## Consequences

- No separate services in the first release; the form stays that of
  [ADR-0006](0006-one-binary-hub.md).
- Forwarding between hub replicas comes with the high-availability release.
- Not built yet.
