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
  machine says it is one. Never a Node's label, never a member's own
  word.
- A Node is written by its kubelet and may name any address. Each
  machine listed from a Node is asked its `MachineType` through Talos at
  every address the Node gives. An address that does not answer, answers
  that differ, or a worker's answer where the API servers or etcd see a
  control plane make the list unconfirmed: shown, and refused by apply
  and upgrade. These name such a machine only by a node IP it gives
  itself that is one of its Node's addresses.
- Every other Node is a worker, at its InternalIP. A control plane that no
  Node holds is listed by its address.
- Attach adds one ClusterRole and its binding, `minosd-agent-nodes`:
  `list` of Nodes, nothing else. The agent keeps a Node's name and
  internal addresses. They are in the inventory, and detach deletes them
  by name.
- Without that right (an agent attached earlier) the agent keeps what
  discovery names. Where discovery misses a control plane, the control
  plane is added and the member list is reported `permission-denied`.
  Where it names every control plane, the list is shown as before but
  unchecked. Apply and upgrade refuse every list that is partial,
  unconfirmed or unchecked; the manage mode's rights include listing
  Nodes. A Node list that fails when discovery misses a control plane
  gives no list: the hub keeps its last view.

## Consequences

- A cluster without discovery is seen whole once attached again with this
  release. Until then its control planes are seen.
- An observe agent now holds a cluster-wide right, read-only and of one
  kind.
- A Node that names another machine's address cannot pass a control
  plane off as a worker, nor a worker off as a control plane, to apply or
  upgrade; a view may show that machine twice. So may a control plane
  whose API server listens on an address its Node does not give; apply
  and upgrade refuse such a list rather than change the machine twice.
- An API server that lists no Node is a failed Node list: no list, or
  discovery's members shown unchecked.
- An observe agent attached before this release, on Talos 1.13 with
  discovery's registries off and a single control plane, still shows that
  control plane alone, unflagged, until attached again.
- Nodes do not expire as discovery's members do: a Node left after its
  machine went, or one without an internal address, stays a machine, and
  apply and upgrade refuse until it is deleted.
- A cluster without Kubernetes, which Talos 1.15 can create, is not
  covered: it has no Nodes and no API servers.
