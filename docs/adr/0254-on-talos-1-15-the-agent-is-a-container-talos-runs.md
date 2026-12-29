# 0254. On Talos 1.15 the agent is a container that Talos runs on every control plane

Date: 2026-12-29

Status: accepted, not built.

## Context

Today the agent's Talos credential is a Kubernetes Secret
([0012](0012-agent-holds-os-admin.md)), which opens the Talos API. Talos
1.15 runs containers of its own outside Kubernetes and can give one
machined's socket. On a stand of 1.15.0 a restricted container with the
socket's uid reached it with SELinux permissive and enforcing, minted short
keys for the other machines, and came back after a reboot, an upgrade and a
power cut. The feature is new; it is the only way found.

## Decision

- On Talos 1.15 the agent is a container Talos runs on every control plane,
  never on a worker. Talos 1.13 and 1.14 keep today's form. minosd does not
  upgrade a cluster of today's form to 1.15: the owner detaches, upgrades
  and attaches again.
- An observing container on every control plane, and in the manage mode a
  second one beside it. Each is a pair of documents, `ContainerConfig` and
  `UserVolumeConfig`, named `minosd-agent` and `minosd-agent-manage`.
- The container: its image by digest; uid and gid 50; the restricted profile
  with machined's access; a read-only root; the host's network; 256 MiB and
  no swap; a restart delay growing to five minutes; a directory of mode
  `0700`.
- Its arguments hold public values only: the hub's address and CA pin, the
  cluster's id, the mode's grant, where updates come from.
- Two images, as today: the observing build without a write call, and the
  managing one. One seam inside chooses the form and checks it against what
  it finds. Today's form is deleted when Talos 1.14 leaves the supported
  lines.
- What assumed a pod moves: the identity to the directory, no Lease, the
  cluster's CA from the machine configuration, read failures of the socket,
  the key and Kubernetes. Every `minosctl` verb reads the form first.

## Consequences

- Nothing in the Kubernetes API opens Talos; no Secret of ours exists.
- The agent is seen with `talosctl`, not with `kubectl`.
- The image sets its binary's mode itself: a file uid 50 cannot run fails
  only when the container is created, in a restart loop.
- Untried: two containers with machined's access on one machine.
