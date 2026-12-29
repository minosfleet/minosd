# 0255. The manage mode is a second container, taken back by removing its documents

Date: 2026-12-29

Status: accepted, not built.

## Context

On Talos 1.15 the agent is a container Talos runs
([0254](0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)). A
changed image takes effect only once it is pulled: while the registry is
away, or the signature is refused, the old container goes on. A removed
document stops its container at once: SIGTERM, then SIGKILL after ten
seconds. The owner's way back must work with the hub gone or hostile, and
keep the cluster in sight.

## Decision

- The mode is the presence of the manage pair. `minosctl manage on`, with
  the owner's talosconfig and kubeconfig, adds it on every control plane and
  binds the manage group in Kubernetes. The hub cannot add it: in the
  observe mode no container of ours writes, and the engine refuses the
  agent's names in all it is sent.
- Taken back by one published patch on every control plane, both documents
  together, never in the try mode, which rolls itself back:

  ```yaml
  apiVersion: v1alpha1
  kind: ContainerConfig
  name: minosd-agent-manage
  $patch: delete
  ---
  apiVersion: v1alpha1
  kind: UserVolumeConfig
  name: minosd-agent-manage
  $patch: delete
  ```

  `talosctl -n <every control plane> patch mc --patch @manage-off.yaml
  --mode no-reboot`. `minosctl manage off` runs the same, removes the
  manage binding, and checks that no manage container is left.
- The observing container goes on, so the cluster stays in sight.
- Each agent reports the reserved documents it reads on every control plane.
  The hub shows manage only where every control plane carries the pair.

## Consequences

- Neither a pull nor the hub is needed to take the mode back.
- Taken back with `talosctl` alone, the manage binding in Kubernetes stays:
  only a manage process signs its group, so it opens nothing. Detach removes
  it.
- About twice the memory on each control plane in the manage mode.
- The mode stays a `minosctl` command with the owner's credentials; no API
  resource switches it on.
- A take-back by hand is checked by hand: `talosctl get containerstatus`. An
  apply that meets a take-back:
  [0256](0256-the-manage-mode-writes-only-where-every-control-plane-carries-it.md).
