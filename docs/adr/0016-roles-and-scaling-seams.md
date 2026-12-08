# 0016. One binary with roles and scaling seams; Kubernetes practice in the chart

Date: 2026-11-21

## Context

minosd should scale and follow Kubernetes practice from the start. The
question was whether that means separate services. Rancher's smallest tier
is 150 clusters on 4 vCPU; our first users run 10 to 200 nodes. Istio merged
its services into one `istiod` in 2020; Loki and Mimir ship one binary with
`-target` roles.

## Decision

- Three products: `minosd` (the hub), `minosd-agent` (in each cluster) and
  `minosctl` (the client).
- The hub is one binary with modules behind interfaces: API, agent gateway,
  sign-in and rights, jobs, store. `--role=api|gateway|worker|all` selects
  them, `all` by default. One Deployment per role is a packaging change,
  made when measured load asks for it.
- Seams built in the first release: a store interface for SQLite and
  PostgreSQL, an agent registry interface, stateless handlers, leader
  election for singleton jobs.
- The chart follows Kubernetes practice: Pod Security "restricted",
  probes, requests and limits, graceful termination, a NetworkPolicy,
  metrics, structured logs, optional traces, secrets as files only, a chart
  test on a real cluster.

## Consequences

- No separate services in the first release; the form stays that of
  [0006](0006-one-binary-hub.md).
- Forwarding between hub replicas comes with high availability.
