# 0180. Machines listed without Talos discovery: control planes from the API servers and etcd, workers from the Nodes

Date: 2026-12-17

## Context

The agent listed machines only from Talos discovery. With discovery off
Talos 1.14 publishes no `Member`, and 1.13 may publish the answering
machine alone: the agent listed nothing and the hub showed the cluster
offline. No Talos resource lists workers; `talosctl health` falls back to
the Kubernetes Nodes.

## Decision

- Discovery's members stand when they name every control plane at the
  API servers' addresses (`kube-apiserver` endpoints) and every Node.
  Otherwise:
  - a control plane is an API server's address, a Node named as an etcd
    member, or a Node whose machine says it is one; never a label;
  - every other Node is a worker;
  - each machine so listed is asked its `MachineType` at every address
    it was listed with. A silent address, differing answers, or a worker
    where the API servers or etcd see a control plane leave the list
    shown and unconfirmed.
- Apply and upgrade refuse a list that is partial, unconfirmed, or not
  checked against the Nodes. They name a machine listed without
  discovery only by a node IP that the machine gives itself and that is
  among its addresses.
- Attach adds the ClusterRole `minosd-agent-nodes` and its binding:
  `list` of Nodes only. Both are in the inventory; detach deletes them.

## Consequences

- An agent attached earlier lacks the right: it keeps discovery's
  members, adds the control planes they miss, and says the list is
  partial, until attached again. On 1.13 with one control plane it shows
  that one alone.
- An observe agent holds a cluster-wide right, read-only, of one kind.
- A machine listed twice, by a Node naming another's address or an API
  server on an address its Node lacks, is refused by the engines.
- A Node left after its machine went stays a machine; the engines refuse
  until it is deleted.
- A cluster without Kubernetes is not covered.

Later: 2026-12-20. One machine, one entry, told by its node IP; two
Nodes of one machine conflict. Loopback addresses are not asked.

Later: control planes are also found without the API servers' addresses
([0199](0199-control-planes-without-the-api-servers-addresses.md)).

Later: 2026-12-22: machines discovery still names keep its host names
when shown.
