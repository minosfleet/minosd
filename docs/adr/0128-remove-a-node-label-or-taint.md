# 0128. A text removes a node label or taint with `$patch: delete`

Date: 2026-12-10

Status: accepted.

## Context

The intent refused every strategic-merge directive (0057), so nothing could
take a label or a taint off a machine. On Talos 1.14 a single control plane
takes workloads only when its KubeNodeConfig loses the control-plane taint:
`cluster.allowSchedulingOnControlPlanes` is refused beside a KubeNodeConfig,
and a null value is an invalid taint. The owner had to use `talosctl`.

## Decision

- The one directive taken is `$patch: delete` alone as the value of one key
  of a node's labels or taints: KubeNodeConfig `labels` and `taints`, and
  `machine.nodeLabels` and `machine.nodeTaints`. Anywhere else, and every
  other directive, is refused as before.
- It stays in the text as written. The key becomes a removal, as a revert
  writes one (0082): the agent deletes it with Talos's patcher, the
  comparison judges it met when the machine's configuration does not have
  it. The Node follows as Talos and Kubernetes allow (a worker may not
  change its own taints under NodeRestriction).
- Validation checks each document without its removals.
- Annotations are not taken, nor the control plane's role label, which
  the agent's gates read.

## Consequences

- One write: the control-plane taint of a single control plane, or a stale
  label, can be removed from the console or the API.
- An agent older than this release refuses such a text, and nothing
  changes; update the agent first.
- Reverting the version that removed a key cannot bring its value back:
  the revert asks, as for any removal.
