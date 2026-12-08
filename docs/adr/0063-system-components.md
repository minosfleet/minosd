# 0063. A cluster's system components: the control plane, etcd and the kubelet from Talos, kube-system's workloads as Tables without objects

Date: 2026-11-26

## Context

A cluster's page showed nothing of the components that run it: the API
server, controller manager, scheduler, etcd and kubelet on each machine, and
CoreDNS, kube-proxy and the CNI in `kube-system`. Talos reports most of it,
but some of its resources hold secrets or the owner's arguments
(`StaticPods`, `Manifests`, `KubeletSpec`), and `Kubeconfig` mints a
cluster-admin credential. A Role cannot limit a read to fields.

## Decision

- From Talos: `StaticPodStatuses` of the three control-plane components
  (ready and images only), etcd's version, and on 1.14 `KubeletStatuses`.
  The agent never reads `StaticPods`, `Manifests` or `KubeletSpec` and
  never calls `Kubeconfig`; a test pins its Talos types and calls.
- From Kubernetes, one new Role `minosd-agent-components` in `kube-system`:
  `list` of Deployments and DaemonSets only, asked in the Table form with
  `includeObject=None`; an answer carrying an object is refused.
- Only names, images, versions and ready/desired counts leave; anything not
  in its form leaves as a digest.
- The link carries five new kinds, sent only to a hub whose `Session` says
  `components`.
- The hub keeps them as a cache, served at
  `GET /clusters/{clusterId}/components` with whether `kube-system` could be
  read; the console shows a Components block.
- The Role and binding are in the inventory; detach deletes them by name and
  mark, also when the namespace is gone.

## Consequences

- The agent has one right outside its namespace. Its request form keeps
  pod templates from it; its token could list them whole.
- Older agents show `notReported`; agents without the Role show `denied`.

Later (2026-12-03): per-member etcd health from each control plane's own
view. Later (2026-12-07): the manage build reads `Manifests`, `StaticPods`
and `KubeletSpec` for the manifests sync, with nothing leaving
([0115](0115-kubernetes-manifests-sync.md)); the observe build never does.
