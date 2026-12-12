# 0141. Every Kubernetes version of a cluster is listed

Date: 2026-12-12

## Context

A Kubernetes upgrade stopped half way left a cluster whose API servers
and kubelets ran two versions. The cluster list showed one, the first
control plane's API server, while its Talos column already lists every
Talos version.

## Decision

- The cluster's observed summary gains `kubernetesVersions`: the
  distinct versions of every control plane's API server and every
  kubelet, in version order. `kubernetesVersion` stays as it was.
- The console lists them as it lists Talos versions: in the Kubernetes
  column, the cluster's header and summary; the state line says "mixed
  Kubernetes versions" after the other notes.

## Consequences

- An added optional field; a hub that does not send it is read through
  `kubernetesVersion`.
- The upgrade wizard keeps its own reading of a mixed control plane.
