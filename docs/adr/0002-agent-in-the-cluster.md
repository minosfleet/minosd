# 0002. Attach and detach freely; authority comes from an agent inside the cluster

Date: 2026-11-20

## Context

A cluster must be able to attach to minosd, detach from it whenever its
owner wants, and lose nothing of its own function either way. minosd needs
some authority over an attached cluster to observe it, and later to manage
it. Talos has a stock feature, "Talos API access from Kubernetes": the
cluster issues Talos client certificates to a pod of its own and renews
them. The certificates live six hours.

Facts that shaped the decision (Talos source and documentation, November
2026):
- reading the machine configuration and every change need the `os:admin`
  role;
- advisory GHSA-rjwj-368c-f82r makes the feature safe only from Talos
  1.12.12, 1.13.10, or any 1.14.

## Decision

- **An agent inside the cluster connects outward to minosd.** Its Talos
  credentials come from the stock feature: issued and renewed by the
  cluster, short-lived. Nothing secret leaves the cluster.
- **Two tiers:** observe by default; manage only when the owner switches it
  on in the cluster.
- **Attach is additive and reversible.** minosd never rotates or takes over
  a cluster's CAs, secrets or tokens, never rewrites its API endpoint, and
  the owner's own talosconfig and kubeconfig keep working throughout.
- **One published inventory** is to list everything attach creates in a
  cluster.
  Nothing outside it is created: no finalizers, labels or annotations on the
  owner's objects, no admission webhooks, no CRDs the cluster comes to
  depend on.
- **Detach** deletes the agent and the one configuration document that let
  it in. It has a dry run, and works from the minosd side and from the
  cluster side, including when minosd no longer exists.
- A cluster created through minosd is, from its first minute, the same
  thing as an attached cluster: there is no kind of cluster that cannot
  leave.

## Consequences

- minosd never holds a talosconfig of a cluster. Set aside: storing a
  talosconfig in the hub, and acting only with the signed-in person's own
  credentials.
- The feature needs a minimum Talos patch level; minosd is to refuse
  attach below it.
- Decided, not built yet: the agent, attach and detach, the inventory, and
  an end-to-end check that attaches a cluster made with plain `talosctl`,
  detaches it, and compares machine configuration and cluster objects with
  a snapshot taken before attach; the cluster must
  then pass a health check and an upgrade done with `talosctl` alone. A
  second scenario deletes minosd in the middle of an operation and repeats
  the same checks.

Later: the agent holds `os:admin` and the tiers became the agent's mode
([ADR-0012](0012-agent-holds-os-admin.md)); detach leaves a few objects that
Talos itself creates ([ADR-0013](0013-what-detach-leaves.md)). Decided
later: what the agent sends is an allow-list
([ADR-0015](0015-allow-list-and-digests.md)), and the link to the hub is
in [ADR-0017](0017-agent-link.md).
