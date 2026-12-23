# 0126. A Kubernetes upgrade moves every API server before any other component

Date: 2026-12-10

Status: accepted. Amends [0113](0113-kubernetes-upgrade-engine.md).

## Context

The engine took each control plane whole: its API server, controller
manager and scheduler, then the next. Controller managers and schedulers
reach the API through KubePrism, which balances over every API server. On
a minor step with three control planes the first one's new scheduler
listed a kind the older API servers did not serve and never got Ready;
Talos took it back and the request failed with the cluster mixed. The
version skew policy allows no component newer than an API server it talks
to. `talosctl upgrade-k8s` moves one component on every control plane
before the next.

## Decision

- Where the static pods move before the kubelets (several chosen control
  planes, or the agent on a control plane), the engine goes in two passes:
  every chosen control plane's API server, then each one's controller
  manager, scheduler and kube-proxy field. The kubelets follow as before.
- Each pass on a control plane is one step (part `controlPlaneImages`),
  so step mode gives it two. Between them it is in no step: a pause may
  hold it and the request may be handed over. A session taking over reads
  such a control plane (`upgradingApiServer`, nothing pending, its API
  server at the version) and moves nothing of it before the pause.
- Before each second-pass step the agent reads every API server from the
  cluster; one behind the version stops the request (`apiServerBehind`).
- The agent's own control plane goes last in each pass when no standby is
  ready. The console shows a control plane between the passes as waiting
  for the other API servers.

## Consequences

- A minor step never leaves a component newer than an API server it
  reaches.
- An older agent still takes each control plane whole: update the agent
  before a minor step on several control planes. Its request taken over by
  this agent goes on in the new order, and stops at `apiServerBehind`
  where a control plane was left past its API server.

Later: 2026-12-23, the console names the round of three in the heading.
