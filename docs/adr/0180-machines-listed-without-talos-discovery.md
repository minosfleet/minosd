# 0180. Machines listed without Talos discovery: control planes from the API servers and etcd, workers from the Nodes

Date: 2026-12-17

## Context

The agent listed a cluster's machines only from Talos discovery (the
`Member` resources). A cluster may run without discovery: an owner
switches it off, an air-gapped site never had it. Talos 1.14 then
publishes no `Member` at all, and 1.13 may publish the answering machine
alone. The agent listed no machine, sent nothing, and the hub showed the
cluster offline. A manage-mode apply that removes discovery made a
working cluster look gone.

No Talos resource lists every machine without discovery. `talosctl
health` falls back to the Kubernetes Nodes, through a kubeconfig it asks
Talos for, which the agent never does. Talos keeps the API servers' own
addresses (`Endpoints.kubernetes.talos.dev` `kube-apiserver`, filled from
Kubernetes) and etcd knows its members; nothing in Talos lists workers.

## Decision

- Discovery's members stand when they name every control plane that the
  API servers' addresses name and every Node that can be listed (1.13 may
  publish the answering machine alone). Otherwise the agent lists the
  machines without discovery.
- A control plane is an address of `kube-apiserver`, a Node whose name
  is an etcd member's as a control plane lists them, or a Node whose
  machine says it is one (its `MachineType`, read through Talos at the
  Node's address). Never a Node's label, never a member's own word.
- Every other Node is a worker, at its InternalIP. A control plane that no
  Node holds is listed by its address.
- Attach adds one ClusterRole and its binding, `minosd-agent-nodes`:
  `list` of Nodes, nothing else. The agent keeps a Node's name and
  internal addresses. They are in the inventory, and detach deletes them
  by name.
- Without that right (an agent attached earlier) the agent keeps what
  discovery names, adds the control planes it misses, and reports
  `permission-denied` for its member list, so a partial list is never
  taken for the whole. An apply or an upgrade refuses a partial list. A
  Node list that fails otherwise gives no list: the hub keeps its last
  view.

## Consequences

- A cluster without discovery is seen whole once attached again with this
  release. Until then its control planes are seen.
- An observe agent now holds a cluster-wide right, read-only and of one
  kind.
- A Node's addresses come from its kubelet. A Node that names another
  machine's address is asked at that address what it is, so it cannot
  pass a control plane off as a worker; it shows that machine twice,
  which apply and upgrade refuse.
- Nodes do not expire as discovery's members do: a Node left after its
  machine went, or one without an internal address, stays a machine, and
  apply and upgrade refuse until it is deleted.
- A cluster without Kubernetes, which Talos 1.15 can create, is not
  covered: it has no Nodes and no API servers.
