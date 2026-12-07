# 0063. A cluster's system components: the control plane, etcd and the kubelet from Talos, kube-system's workloads as Tables without objects

Date: 2026-11-26

Status: accepted. Refines [ADR-0025](0025-agent-observation.md),
[ADR-0033](0033-agent-link-protocol.md) and
[ADR-0060](0060-stale-and-last-known.md).

## Context

A cluster's page showed machines, health and versions from the machine
configuration, and nothing of the components that make the cluster run:
whether the API server, the controller manager, the scheduler, etcd and the
kubelet run on every machine they should, and in which version, and how
CoreDNS, kube-proxy and the CNI in `kube-system` stand.

Talos reports most of this itself. Its resources differ in what they hold:
`StaticPodStatuses` holds the status of a static pod (conditions, container
images, restarts, messages); `StaticPods` holds the pod itself, with the
owner's arguments and environment; `Manifests` holds what Talos applies,
secrets included; `KubeletSpec` the kubelet's
arguments. The machine API's `Kubeconfig` call mints a cluster-admin
credential. Workloads of `kube-system` are only in Kubernetes, and a
Kubernetes Role cannot limit a read to some fields: `get` or `list` of a
Deployment returns its pod template with every environment value.

## Decision

- **From Talos, with the credential the agent has**: `StaticPodStatuses`
  (for `kube-apiserver`, `kube-controller-manager` and `kube-scheduler` on
  control plane machines, named exactly `<component>-<the node's name>`:
  whether Ready and the containers' images; nothing else of the status is
  decoded), the version `EtcdStatus`
  reports, and on Talos 1.14 `KubeletStatuses` (the kubelet's image). On
  Talos 1.13 the kubelet's version comes from its image in the machine
  configuration, which the snapshot already carries. The agent never reads
  `StaticPods`, `Manifests` or `KubeletSpec` and never calls `Kubeconfig`;
  a test pins the set of Talos resource types and client calls the agent
  binary uses, and fails on any other.
- **From Kubernetes, through one new Role**: attach creates the Role
  `minosd-agent-components` and its RoleBinding in `kube-system`, allowing
  `list` of `apps` `deployments` and `daemonsets` and nothing else. The
  agent asks only for the Table form
  (`Accept: application/json;as=Table;v=v1;g=meta.k8s.io`) with
  `includeObject=None`: the printed columns, never the object. It refuses
  an answer that carries an object or lacks a column it reads. A test pins
  the request.
- **What leaves**: a component's name, its images in the form of an image,
  versions from image tags and etcd's own version, ready and desired
  counts. A name or image not in its form leaves as a digest. Workloads
  outside `kube-system` are not read.
- **The link**: the snapshot carries five new object kinds. The hub's
  `Session` says `components` when it takes them, and the agent sends them
  only then, because an older hub refuses a chunk with a kind it does not
  know. The protocol's rules are unchanged.
- **The hub** derives the components from each published snapshot and
  keeps them in `cluster_components`, a cache. `GET
  /clusters/{clusterId}/components` returns them with whether `kube-system`
  could be listed: `read`, `denied` (an agent attached before the Role),
  `failed`, or `notReported` (an older agent). What could not be read of
  the components is not a condition of the cluster's health.
- **The console** shows them in a Components block on the cluster's
  Summary, grey as last known when the cluster is not connected.
- **Attach and detach**: the Role and RoleBinding are in the published
  inventory. They are outside the namespace and do not go with it: detach
  deletes them by kind and name, only with attach's mark, also when the
  namespace is already gone. Attach does not take over an object of their
  names without that mark. Detach by hand needs one more `kubectl` command.

## Consequences

- The agent has one right outside its namespace. Its names and images of
  `kube-system`'s workloads leave in clear; their environment never reaches
  the agent. That is the agent's request form, not a bound of the
  cluster: Kubernetes cannot limit a `list` to fields, and whoever holds
  the agent's ServiceAccount token can list those objects whole.
- A cluster attached with an earlier `minosctl` runs the earlier agent
  image, which sends no components: the hub shows `notReported`, only etcd
  and the kubelet from Talos's services, and the console says the agent is
  older than the hub. An agent of this version without the Role shows the
  Talos part and `denied`.
- `minosctl` v0.1.0's detach does not know the Role in `kube-system`: it
  leaves the Role and RoleBinding and says Detached. Deleting only the
  namespace by hand leaves them too; the documented detach by hand deletes
  them.
- A component counts every member as wanted; a machine that did not answer
  is not ready. A machine that answered and whose read of a component
  failed makes that component unknown, named in `talosNotRead`. At most 256
  Deployments and 256 DaemonSets are read (more is `tooMany`), at most 16
  images of one object are sent (more is `moreImages`), at most 8 are shown.
- Only what is shown leaves: name, ready and desired, images, versions.
  Restarts, up-to-date and available counts are not read.

Later (2026-12-03): etcd's status on each control plane now also carries
its own member id (in clear: etcd draws it, as the member's name already
shows), the number of errors it reports (never their text) and whether it
knows a leader; an agent sends them only to a hub whose session says it
takes them. The hub matches each etcd member to the one control plane
whose etcd names it. It shows the member not healthy when that etcd
reports an error or knows no leader, or Talos's etcd service there is not
running and healthy; healthy when none of that; unknown when the service
was not read or its health check has not answered yet, and for a member
no control plane names, or two do, or that an older agent reported. A
learner is shown with its tag and judged the same way.

Later (2026-12-07): the manage build of the agent reads `Manifests`, and
`StaticPods` and `KubeletSpec` through the pre-checks of `talosctl upgrade-k8s`, to sync the bootstrap
manifests at the end of a Kubernetes upgrade request
([ADR-0115](0115-kubernetes-manifests-sync.md)); nothing of them leaves
the cluster. The observe build still never reads them.
