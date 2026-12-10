# 0126. A Kubernetes upgrade moves every API server before any other component

Date: 2026-12-10

Status: accepted. Amends [0113](0113-kubernetes-upgrade-engine.md).

## Context

The engine took each control plane whole in turn: its API server,
controller manager and scheduler, then the next control plane. A
controller manager or scheduler reaches the API through KubePrism, which
balances over every API server. On a minor step with three control
planes the new scheduler of the first one listed a kind the older API
servers did not serve and never got Ready: the gate failed, Talos took the
scheduler back, and the request failed with the cluster mixed. The version
skew policy allows no component newer than an API server it talks to.
`talosctl upgrade-k8s` moves one component on every control plane before
the next component.

## Decision

- Where the static pods move before the kubelets (several chosen control
  planes, or the agent on a control plane), the engine goes in two passes:
  the API server of every chosen control plane, then each control plane's
  controller manager, scheduler and kube-proxy field. The kubelets follow
  as before.
- Each pass on each control plane is one step (part
  `controlPlaneImages`): in step mode a control plane's images are two
  steps. A control plane between its two steps is in none: a pause may
  hold it and the agent may hand the request over. A session that takes
  the request over reads such a control plane from its report and its
  configuration (`upgradingApiServer`, nothing pending, its API server at
  the version) and moves nothing of it before the pause.
- Before each step of the second pass the agent reads every control
  plane's API server from the cluster; one behind the version stops the
  request (`apiServerBehind`) before anything changes.
- The agent's own control plane goes last in each pass when no standby is
  ready.
- A control plane between the passes stays `upgradingApiServer`; the
  console reads it as waiting for the other API servers.

## Consequences

- A step of a minor upgrade never leaves a component newer than an API
  server it reaches.
- An agent older than this release still takes each control plane whole;
  update the agent before a minor step on several control planes. A
  request of such an agent taken over by this one goes on in the new
  order, and stops at `apiServerBehind` where the older agent left a
  control plane past its API server, rather than move a component past
  an API server.
