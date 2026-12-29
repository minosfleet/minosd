# 0262. Attach and detach write the agent's documents one control plane at a time

Date: 2026-12-29

Status: accepted, not built. On Talos 1.15 it amends
[0036](0036-detach-needs-the-owners-record.md).

## Context

Attach and detach use the owner's tools
([0072](0072-minosctl-talks-to-the-apis-itself.md)); on 1.15 they write
machine configurations
([0254](0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)), and
nothing may stay that stock tools cannot list and remove.

## Decision

- Attach refuses, changing nothing, when a control plane does not answer or
  is not on 1.15, when today's form is there, when a reserved name is not
  exactly ours or names another hub's CA pin, or when a change needs a
  reboot. `--skip-node` names what it lacks.
- The dry run is the default: the patch in memory, Talos's own dry run,
  whose difference may hold secrets and is never printed, one plan, one
  confirmation. No registry mirror is added.
- Then one control plane at a time: read again, apply our documents without
  a reboot, wait for its first report, bind its identity. Run again, it
  skips a machine that carries our documents as planned; one that differs is
  refused or written whole, never patched. A proxy address with a user or
  password is refused: it would stand in clear.
- Detach works with or without the hub, and again after a cut. In the manage
  mode it first takes the mode back everywhere and waits until no manage
  process runs. The hub, if there, revokes the identities. Each container,
  the manage one again, starts once with `wipe`, no restart and no
  machined's access, emptying its directory; success is the state
  `succeeded`, never a missing exit code, and a reboot before the removal
  runs it again (Talos's text, not tried). One patch removes the documents;
  the Kubernetes bindings and roles go, when the API server answers. Last,
  it reads every control plane and fails loudly on a reserved document or a
  changed owner's part (parsed), naming an away one with what stays.
- By hand, published: the patch of four removals, `talosctl debug` with `rm`
  per directory from an image the machine pulls, and `kubectl delete` lines.

## Consequences

- What stays, in the inventory: the directories, empty after a wipe; the
  images, collected within 75 minutes of their last use unless the machine
  reboots; its last log lines, until the next boot, continued if the name
  returns; the hub's record, marked detached.
- Nothing of Talos's own stays.
- `minosctl detach` handles today's form upgraded to 1.15 by hand, where
  Talos keeps it and today's patch removes it.
- Untried: the wipe without machined's access; `minosctl detach` of today's
  form on 1.15; real hardware.
