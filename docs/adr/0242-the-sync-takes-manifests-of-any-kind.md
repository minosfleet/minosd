# 0242. The sync takes the owner's manifests of any kind and namespace

Date: 2026-12-24

## Context

A Kubernetes upgrade ends with the sync of the bootstrap manifests
([0115](0115-kubernetes-manifests-sync.md)), which took nine kinds, of
`kube-system` or of no namespace: what Talos renders itself. An owner's inline
and extra manifests are rendered beside them. Talos's own guide installs Cilium
that way, with a Namespace, Roles and a namespace of its own, and every such
cluster was refused, though `talosctl upgrade-k8s` upgrades it.

## Decision

- The sync applies and prunes what Talos renders, of any kind and namespace.
- The manage mode's ClusterRole allows get, list, create, patch and delete of
  every object, and `escalate` and `bind` of Roles. It could take those rights
  before, with `escalate` and `bind` of ClusterRoles; now it says so. A longer
  list of kinds would break at the next CNI. An agent that binds itself to
  cluster-admin for the sync would leave an object no inventory lists when it
  dies in the middle.
- An agent updated in place keeps the rights its cluster was given. So the
  wide ones are asked only where such a manifest is rendered or held by Talos's
  inventory. Where they are missing the request ends `rightsMissing` before any
  machine; `minosctl manage on` grants them.
- The sync deletes no CustomResourceDefinition and no Namespace: what they hold
  goes with them.

## Consequences

- `manage on` no longer asks the cluster whether the agent may create Secrets
  and Leases: the mode grants it.
- A value changed by hand over such a manifest is put back, as with `talosctl`.
- The owner's objects of these manifests get Talos's field manager and
  inventory annotation, which stay after detach: an exception to "nothing of
  ours on the owner's objects", since `talosctl upgrade-k8s` leaves the same and
  needs them. The attach page says so.
