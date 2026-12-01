# 0070. The console shows a cluster's management as one slider that opens the owner's command

Date: 2026-11-27

Status: accepted. Refines [ADR-0058](0058-intent-in-the-console.md) and
[ADR-0067](0067-apply-requests.md).

## Context

Applying the intent needs two switches: the agent's mode, which only the
owner sets in the cluster, and the cluster's setting `apply` at the hub
([ADR-0067](0067-apply-requests.md)). The console showed them as two rows
of the Intent tab, and a person who switched only one of them could not
tell why Apply stayed greyed out. The hub cannot switch the agent: a hub
that could would be able to change a cluster that only lets it observe.
Three layouts were mocked: a slider for the agent's mode in the cluster's
header, a segment Observe | Manage there, and one slider for both
switches.

## Decision

- Every tab of a cluster shows one slider, "Management", in its header,
  with its state in words: "off · observe", "on · applies on request",
  "on · applying paused" (the agent manages and `apply` is `report`), and
  "switching…" half way while a switch is awaited. An agent that observes
  is off whatever `apply` says. A cluster with no agent has no slider.
- Only an operator or an admin of the cluster gets it as a switch; anyone
  else reads the same words as text.
- Moving it never writes the agent's mode. It opens a right-side panel
  (address `?manage=on` or `?manage=off` on the tab) that says in one
  sentence what management grants, gives one command,
  `minosctl manage on|off --cluster-id ID --kubeconfig FILE --kube-context
  NAME` with the agent's image of the new mode (`--agent-manage-image` or
  `--agent-image`), the kubeconfig file and context typed in the panel
  (kept in this browser per cluster, the context `admin@<cluster name>` by
  default), and ticks its steps on the live stream as the cluster's `attachment.mode`
  changes.
- On the way on, once the agent reports the manage mode, the console sets
  `apply` to `onRequest` with the cluster's replace and If-Match. On the way
  off it sets `apply` to `report` first, so that no request reaches the
  agent from then on, and only then gives the command.
- While the agent is awaited the panel closes only by its ✕: Esc and a
  click outside only show a line that says so
  ([ADR-0069](0069-panels-grow-and-close-outside.md)). Otherwise both close
  it.
- The Attachment tab of a manage cluster has a line "Pause applying" (and
  "Resume applying"): `apply` at `report` while the agent stays in the
  manage mode.

## Consequences

- One control for one intention; a pause is still possible, in one place.
- The slider follows what the agent reports, so it can stand half way for
  as long as the owner takes to run the command; the panel says why.
- A write refused for a change made meanwhile (412) is said in the panel
  and tried again only by its button.
- The panel's command is a minosctl subcommand: the console shows its text,
  it does not run it, and nothing in the API changes.
- The command names the agent's image of the new mode: the hub takes
  `agent-manage-image` next to `agent-image` (both pinned by digest, not
  the same) and returns both with `GET /api/v1alpha1/agent-images`, a read
  for anyone signed in that holds no secret. A hub given none leaves the
  placeholder `IMAGE@sha256:DIGEST`, which minosctl refuses, and the panel
  says that the hub was started without it.
