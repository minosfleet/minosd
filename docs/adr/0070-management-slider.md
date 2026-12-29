# 0070. The console shows a cluster's management as one slider that opens the owner's command

Date: 2026-11-27

## Context

Applying the intent needs two switches: the agent's mode, set only by the
owner in the cluster, and the cluster's `apply` setting at the hub
([0067](0067-apply-requests.md)). The console showed them as two rows, and a
person who switched one could not tell why Apply stayed grey. The hub cannot
switch the agent. Three layouts were mocked: a slider for the mode, a
segment, and one slider for both.

## Decision

- Every cluster tab shows one "Management" slider in its header, with its
  state in words: "off · observe", "on · applies on request", "on · applying
  paused", and "switching…" while awaited. Only operators and admins get it
  as a switch.
- Moving it never writes the agent's mode. It opens a right-side panel
  (`?manage=on|off`) that says what management grants and gives one
  command, `minosctl manage on|off` with the cluster id, kubeconfig,
  context and the new mode's image, ticking its steps on the live stream.
- On the way on, once the agent reports manage, the console sets `apply` to
  `onRequest`; on the way off it sets `report` first, then gives the command.
- While the agent is awaited the panel closes only by its ✕
  ([0069](0069-panels-grow-and-close-outside.md)).
- The Attachment tab has "Pause applying" and "Resume applying".

## Consequences

- One control for one intention; a pause still in one place.
- The slider can stand half way as long as the owner takes; the panel says
  why.
- The hub takes `agent-manage-image` beside `agent-image` and serves both at
  `GET /api/v1alpha1/agent-images`; without them the panel shows a
  placeholder minosctl refuses.

Later: [0151](0151-the-slider-says-what-the-cluster-says.md) (no "switching…";
a paused slider moves towards on and is the one way to resume).

Later: 2026-12-29, on Talos 1.15 the slider opens the `manage on` and
`manage off` of [0255](0255-the-manage-mode-is-a-second-container.md).
