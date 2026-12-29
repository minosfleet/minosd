# 0262. Attach and detach write the agent's documents one control plane at a time, and list what stays

Date: 2026-12-29

Status: accepted, not built.

## Context

Attach and detach run with the owner's own tools
([0072](0072-minosctl-talks-to-the-apis-itself.md)). On Talos 1.15 they
write machine configurations
([0254](0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)), and
nothing may stay that stock tools cannot list and remove.

## Decision

- Attach refuses, changing nothing, when a control plane does not answer or
  is not on 1.15, when today's form is there, when a machine holds a
  reserved name that is not exactly ours, or when a change needs a reboot.
  `--skip-node` names what the skipped machine lacks.
- The dry run is the default: the patch in memory, Talos's own dry run,
  whose difference is never printed since it may hold secrets, an optional
  pull ahead, then one plan and one confirmation.
- Then one control plane at a time: read again, apply our documents without
  a reboot, wait for the container and its first report, bind its identity.
  Run again after a cut, a machine already as planned is skipped.
- Attach adds no registry mirror.
- Detach works with the hub, without it, and again after a cut. The hub
  revokes the identities if it is there. Each container starts once with
  `wipe` and no restart, emptying its directory. One patch removes the
  documents; the Kubernetes bindings and roles go; the owner's part before
  and after is compared, parsed. A control plane that is away is named with
  what stays on it.
- By hand, published: the patch of the four removals, `talosctl debug` with
  `rm` for each directory, and the `kubectl delete` lines.

## Consequences

- What stays, in the inventory: the directories, empty after a wipe; the
  images, which Talos collects about an hour after their last use; the
  container's last log lines, until the next boot; the hub's record, marked
  detached.
- Talos's API access from Kubernetes is not switched on, so nothing of
  Talos's own stays.
- A cluster of today's form upgraded to 1.15 by hand is shown so, and
  `minosctl detach` handles it.
- Untried, and attach and detach wait for it: the wipe ending with 0; a
  detach with the API server stopped; the collector's time.
