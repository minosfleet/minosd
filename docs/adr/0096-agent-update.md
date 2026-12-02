# 0096. The agent of a manage cluster changes its own image to the hub's manage image, on a right the owner's switch grants

Date: 2026-12-03

Status: accepted. Builds on [ADR-0067](0067-apply-requests.md) and on the
manage switch of `minosctl manage`.

## Context

An agent is updated by running `minosctl attach` (observe) or `minosctl
manage on` (manage) again with a new image: the owner's command, with the
owner's kubeconfig. For a cluster in the manage mode the owner has already
granted minosd the right to change the cluster's configuration through the
agent, and asked for one more thing: to update that agent from the console.

The hub has no Kubernetes credentials of any cluster and must not get any.
A separate updater object in the cluster would be a new object for the
attach inventory and for detach, for one field. A rolling update with a
hand-over between two agent pods would be a new protocol: the Deployment is
Recreate on purpose, so that one pod holds the agent's Lease.

## Decision

- The agent changes its own Deployment, and only in the manage mode. The
  manage mode's Role `minosd-agent-manage`, which only `minosctl manage on`
  writes and which `manage off` and detach delete, gains one rule: `apps`
  `deployments`, `resourceNames: [minosd-agent]`, verbs `get` and `patch`.
  The observe agent never holds it. A cluster switched to the manage mode
  by an older minosctl lacks it: the agent's patch is refused, the update
  ends `refused` with `noRight`, and the console says to switch the mode on
  again with minosctl.
- What changes: the image of the one container `agent`, by a JSON patch
  whose first operations test attach's mark, the container's name and the
  current image, so that a Deployment changed after it was read is not
  overwritten (`deploymentChanged`). Nothing else of the Deployment and no
  other object. Before the patch the agent writes an Event naming both
  images; without it, nothing is changed.
- The agent refuses: the observe mode, an image not pinned by digest, an
  image of another repository (registry and name) than the one it runs, the
  same digest, a Deployment that is not attach's.
- Which image: only the hub's configured `agent-manage-image`. The API
  request carries no image. The hub refuses a request when the agent
  observes, has not said its image, already runs the hub's image, or runs
  one of another repository, while another update or an apply request of
  the cluster is open (409 with the rule).
- The agent says its image in every Hello in the manage mode (read from its
  Deployment with the `get` right); an agent that observes reads nothing
  for it. The hub keeps it as a cache and shows it on the cluster.
- The resource `POST/GET /clusters/{id}/agent-updates`: states `requested`,
  `sent`, `done` (a later Hello says the new image), `refused` (the agent's
  word), `failed` (not taken, or not back with the new image, within ten
  minutes; the hub's image changed; the agent observes now). One open per
  cluster. The same role as an apply request (operator). The call is in the
  audit log, and so is each end, written by the hub.
- The offer travels in the reply of the agent's poll for apply requests,
  as a reply of its own, only to a session whose Hello said the manage mode
  and that it takes updates, and only when no apply request is given. The
  agent says what it did with `AgentUpdateReport`.
- The code of the update is in the agent's apply package, which only the
  manage build links; the observe binary holds none of it.

## Consequences

- If the new image does not start, the cluster has no agent and is shown
  disconnected; Talos and Kubernetes are untouched. minosd cannot roll back
  without an agent: the console shows the update `failed` with the owner's
  command that puts the previous image back (`minosctl manage on` with the
  image the agent ran, with an explicit `--kube-context`). `kubectl rollout
  undo` with the cluster's context does the same.
- Whoever controls minosd can, for a cluster in the manage mode, change the
  agent's image to the hub's manage image of the same repository, as it can
  change the cluster's configuration. In the observe mode it can change
  nothing.
- An agent of an earlier version says no image and is offered nothing: it
  is updated once by the owner's `minosctl manage on`, which also writes the
  new rule.
