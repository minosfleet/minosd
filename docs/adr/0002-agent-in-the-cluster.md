# 0002. Attach and detach freely; authority comes from an agent inside the cluster

Date: 2026-11-20

## Context

A cluster must attach to minosd, detach whenever its owner wants, and lose
nothing either way, while minosd needs some authority to observe and later
manage it. Talos's stock feature "Talos API access from Kubernetes" issues
short-lived Talos client certificates (six hours) to a pod of the cluster.
Reading the machine configuration needs `os:admin`, and the feature is safe
only from Talos 1.12.12, 1.13.10 or any 1.14 (GHSA-rjwj-368c-f82r).

## Decision

- An agent inside the cluster connects outward to minosd. Its Talos
  credentials come from the stock feature; nothing secret leaves the
  cluster.
- Two tiers: observe by default; manage only when the owner switches it on
  in the cluster.
- Attach is additive and reversible: minosd never rotates or takes over a
  cluster's CAs, secrets or tokens, never rewrites its API endpoint, and the
  owner's talosconfig and kubeconfig keep working.
- One published inventory lists everything attach creates; nothing else is
  created (no finalizers, labels or annotations on the owner's objects, no
  admission webhooks, no CRDs the cluster depends on).
- Detach deletes the agent and the one configuration document that let it
  in, with a dry run, from either side, also when minosd is gone.
- A cluster created through minosd is the same thing as an attached one.

## Consequences

- minosd never holds a cluster's talosconfig.
- Attach is refused below the minimum Talos patch level.
- An end-to-end check attaches a plain `talosctl` cluster, detaches it and
  compares configuration and objects with the snapshot before attach.

Later: [0012](0012-agent-holds-os-admin.md) (os:admin, the tiers as the
agent's mode), [0013](0013-what-detach-leaves.md) (what Talos leaves),
[0015](0015-allow-list-and-digests.md), [0017](0017-agent-link.md).
