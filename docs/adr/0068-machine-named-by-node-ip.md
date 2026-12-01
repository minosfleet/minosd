# 0068. A machine is named by its node IP; host names stay digests

Date: 2026-11-26

Status: accepted. Refines [ADR-0025](0025-agent-observation.md).

## Context

The agent named each member of a cluster by the first of its addresses
without a zone, and read it there. Talos lists a member's addresses sorted
by value, so on a machine with two networks that first address is the
lowest one, not the address the kubelet registers. On a stand with two
networks the console showed `10.7.0.x` where `kubectl get nodes -o wide`
shows `10.8.0.x` as the node's `INTERNAL-IP`.

The console also headed that name "Hostname". Host names leave a cluster
only as digests ([ADR-0025](0025-agent-observation.md)), so the hub has
always put the machine's address in the API's `hostname` field.

A host name in clear was weighed and refused. The Kubernetes node name is
visible to anyone with `kubectl get nodes`, but it is the owner's free text
(the configuration's `machine.network.hostname`, `HostnameConfig`), and
the allow-list grows only by review of structural fields; a host name is
none of those. Sending it would be a new kind of value leaving every
attached cluster.

## Decision

- The agent reads the Talos resource `NodeIPs.kubernetes.talos.dev`
  (id `kubelet`) on each member, at its first address, within a quarter of
  the machine's deadline. The first of those addresses that is also one of
  the addresses the member's object sends in clear (the first 32, without
  a zone) names the machine; the machine is read there. Talos gives the
  kubelet this address as `--node-ip`, so it is the node's `InternalIP`.
- A read that answers decides, and the agent keeps its result in memory by
  member id. An answer that is empty or names none of those addresses
  names the machine by its first address. A read that fails decides
  nothing: the machine keeps the node IP kept from an earlier pass while
  it is still one of those addresses, and its problems stand under that
  name. No address leaves that the member list does not already send in
  clear.
- Two members at one address are one machine, read once. The hub refuses
  a snapshot in which one machine has two member objects, so the second
  member sends none: it leaves the problem `too-many` of the kind member at
  that machine, which says that another member stands at its address.
- The read uses the agent's existing Talos credential (`os:admin`); it
  needs no Kubernetes permission.
- The hub lists the address a machine is named by first among its
  addresses.
- Host names stay digests. The console heads the column "Address" and
  shows the other addresses beside it; the API's `hostname` field keeps
  its name and holds that address.

## Consequences

- A machine on several networks is shown and read at the address
  Kubernetes knows it by. The hub's id of a machine follows its address:
  on such a machine the id changes at the first report of an agent with
  this change, and again whenever a read that answers names another
  address. The machine is then removed from the list and listed anew
  under the new id, and nothing the hub kept under the old id is carried
  over to it.
- What is kept is in the agent's memory only. An agent that starts again
  and cannot read a machine's node IP in its first passes shows that
  machine at its first address, under another id, until a read answers.
  This comes together with a failure: when the node that ran the agent
  dies, the new agent pod starts with nothing kept, and the dead machine
  is exactly the one it cannot read. That machine moves to a new id, with
  no versions, until it answers again.
- A kubelet given its own `node-ip` argument in the configuration is not
  followed: Talos then still fills the resource with the address it would
  have picked, and the machine is named by that.
- The apply engine of the manage mode still reaches and names machines by
  their first address; it reports nothing to the hub by address yet. The
  two namings must agree before it reports per machine.

Later: 2026-11-27, [ADR-0074](0074-apply-to-chosen-machines.md): the apply engine
names and reads machines by their node IP too, so a request can be limited
to machines by the names the console shows.
