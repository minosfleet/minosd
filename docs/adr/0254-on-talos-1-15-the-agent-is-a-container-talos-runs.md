# 0254. On Talos 1.15 the agent is a container that Talos runs on every control plane

Date: 2026-12-29

Status: accepted, not built.

## Context

Today the agent's Talos credential is a Kubernetes Secret
([0012](0012-agent-holds-os-admin.md)), which opens the Talos API. Talos
1.15 runs containers of its own outside Kubernetes and can give one
machined's socket. On 1.15.0 a restricted container reached the socket,
minted short keys for the other machines, and came back after a reboot, an
upgrade and a power cut. The feature is new, no product found on it yet: a
named exception to the rule on proven blocks.

## Decision

- On 1.15 the agent is a container Talos runs on every control plane, never
  on a worker. Talos 1.13 and 1.14 keep today's form. minosd does not
  upgrade a cluster of today's form to 1.15: the owner detaches, upgrades,
  attaches.
- An observing container on every control plane, and in the manage mode a
  second beside it. Each a pair of documents, `ContainerConfig` and
  `UserVolumeConfig`, named `minosd-agent` and `minosd-agent-manage`.
- The container: its image by digest, which the agent checks itself; uid and
  gid 50; the restricted profile with machined's access; a read-only root;
  the host's network; 256 MiB and no swap; a restart delay; a directory of
  mode `0700`, every write to it synced.
- Its arguments hold public values only: the hub's address and CA pin, the
  cluster's id, the mode's grant, where updates come from. The machine's
  proxy settings do not reach the container: a proxy goes into its
  `environment`, never its arguments, which `os:reader` reads.
- Two images, as today: the observing build without a write call, and the
  managing one. One seam chooses the form and checks it against what it
  finds. Today's form goes when 1.14 leaves the supported lines.
- What assumed a pod moves: the identity to the directory, no Lease, the
  cluster's CA from the machine configuration. Each `minosctl` verb reads
  the form first.

## Consequences

- Nothing in the Kubernetes API holds a credential for Talos. A privileged
  pod with the host's processes on a control plane is not kept out: with
  SELinux permissive, Talos's default, it can speak to machined as the agent
  and get `os:admin`; with `enforcing=1` both ways tried are refused, though
  it is still node root.
- The agent is seen with `talosctl`, not `kubectl`.
- The image sets its binary's mode: one uid 50 cannot run fails only at
  creation, in a restart loop.
- Two containers with machined's access run side by side on one machine.
  Untried: the restart delay; real hardware.

Later: 2026-12-30, a cluster whose agent's form the hub cannot tell is held to be
of today's form. The hub and the agent each refuse its move to 1.15
(`agentFormMove`); a cluster of that form already on 1.15 is shown so.
