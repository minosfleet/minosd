# 0068. A machine is named by its node IP; host names stay digests

Date: 2026-11-26

## Context

The agent named each member by the first of its addresses, which Talos
sorts by value, so on a two-network machine the console showed `10.7.0.x`
where `kubectl get nodes -o wide` shows `10.8.0.x`. The console headed that
"Hostname", though host names leave a cluster only as digests
([0025](0025-agent-observation.md)). A host name in clear was weighed and
refused: it is the owner's free text, not a structural field.

## Decision

- The agent reads Talos's `NodeIPs` (id `kubelet`) on each member; the
  first of those addresses that the member also sends in clear names the
  machine, which is read there. Talos gives the kubelet this address as
  `--node-ip`, so it is the node's `InternalIP`.
- A read that answers decides and is kept in memory by member id; an empty
  answer falls back to the first address; a failed read keeps the earlier
  name. No address leaves that the member list does not already send.
- Two members at one address are one machine; the second reports
  `too-many`.
- The hub lists the naming address first. The console heads the column
  "Address"; the API's `hostname` field keeps its name.

## Consequences

- A machine on several networks is shown at the address Kubernetes knows;
  its hub id follows the address, and history under an old id is not
  carried over.
- An agent that restarts and cannot read a dead node's NodeIPs shows it at
  its first address under another id.
- A kubelet's own `node-ip` argument is not followed.

Later: the apply engine names machines by node IP too
([0074](0074-apply-to-chosen-machines.md)).

Later: 2026-12-22: a node IP that is none of the member's addresses is
another machine's answer (a virtual IP moves when its holder is gone, while
discovery lists that one half an hour more), no reason to name the
member by its first address. The member's next address is asked; the kept
name stands, else the address that did not answer. Where another machine
answers at every address nothing is read. The apply and upgrade engines ask
the same way, and write to no such member, nor to one whose node IP was not
read. An upgrade taken over asks again.
