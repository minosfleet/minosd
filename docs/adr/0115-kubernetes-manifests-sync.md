# 0115. A Kubernetes upgrade request ends with the sync of the bootstrap manifests, done by the manage agent as `talosctl upgrade-k8s` does it

Date: 2026-12-07

## Context

A Kubernetes request moved image fields and stopped: kube-proxy, CoreDNS,
flannel and their RBAC stayed old until the owner ran `talosctl upgrade-k8s`
([0111](0111-kubernetes-upgrade-requests.md)). That command syncs Talos's
rendered bootstrap manifests by server-side apply through go-kubernetes
(field manager `talos`, an inventory ConfigMap, adoption, prune, readiness
wait) and runs pre-checks before a minor step. What it reads holds the
kubelet bootstrap token, and Talos's RBAC needs rights close to
cluster-admin; the manage mode already lets minosd change the configuration.

## Decision

- The sync is the request's last step: once every machine is done, the
  agent reads the `controlplane` Manifests of a control plane running the
  target and applies them with go-kubernetes's `ssa` package as `talosctl`
  does, then waits for readiness.
- Reports carry `manifests`; step mode pauses before it. A failed sync ends `failed` (`manifestsSyncFailed`) with the
  machines done; `talosctl upgrade-k8s` finishes it.
- Before any machine: every member runs Talos 1.13+, every control plane
  renders the same objects, only the kinds the sync applies, no CRD to
  prune; on a minor step the library's pre-checks pass.
- Rights exactly what the library calls: a `kube-system` Role, and cluster-wide ClusterRoles, bindings
  (`escalate`, `bind`) and CRDs without delete. Close to cluster-admin, and
  said so everywhere; `manage off` and detach remove them.
- Nothing of an object leaves: the library's loggers are silenced.
- Only the manage build holds the package `internal/agent/msync`.
- go-kubernetes v0.2.41, as Talos 1.14 pins.

## Consequences

- The first sync brings everything Talos changed since the last; fields
  Talos sets are taken back from hand edits.
- The prune never deletes a CRD, and deletes only objects carrying Talos's
  inventory annotation (`manifestsNotOwned` otherwise): stricter than
  `talosctl`.

Later: [0242](0242-the-sync-takes-manifests-of-any-kind.md), the sync takes any kind and
namespace, and its rights are those of every object.
