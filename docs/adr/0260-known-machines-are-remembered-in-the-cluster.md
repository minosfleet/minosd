# 0260. Known machines are remembered in the cluster, by every agent

Date: 2026-12-29

Status: accepted, not built.

## Context

In the manage mode the agent puts itself on a new control plane; an owner
who took it off one must not get it back. The hub stores no hardware
identifier: a machine's UUID is key material for one of Talos's disk
encryption keys. A lost or restored hub must not make every machine new.

## Decision

- Every agent, active or standing by, keeps in its directory the control
  planes it has seen, as keyed digests of their SMBIOS UUIDs, never the
  UUIDs. The key is derived from the cluster's secret under a label of its
  own, so all agents compute the same digests and the key is stored nowhere.
- Each agent fills its list at start and every 15 minutes, with its minted
  key; a manage agent starts from the list of its machine's observing one.
  Entries are never pruned; at 256 nothing more is added by itself.
- A control plane is new only when all hold:
  - it appeared as a member while the active agent watched without a break
    since a full pass;
  - its digest is not in that agent's list;
  - its UUID is there, is no placeholder, and no other member has it;
  - Talos reports it a control plane;
  - the mode holds on every control plane
    ([0256](0256-the-manage-mode-writes-only-where-every-control-plane-carries-it.md)).
- After any break (a restart, a new active agent, a changed key) the agent
  first makes a full pass: every control plane present then is known.
- Where an agent cannot tell, the machine does not get the agent by itself.
  The hub says so, with `minosctl attach --node`.
- Nothing of it reaches the hub.

## Consequences

- Taking the agent off one machine is removing its documents there; the
  machine stays known.
- A machine reset and joined again keeps its UUID, so it gets no agent by
  itself: read in Talos's source, not tried.
- Machines with no UUID or a placeholder, clones that share one, and Talos's
  container nodes get the agent only by the owner's command.
- A new mainboard is a new machine.
- The memory goes only when every agent's directory goes at once.
