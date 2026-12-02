# 0094. A machine's host name leaves the cluster in clear when it has the form of a DNS name

Date: 2026-12-02

Status: accepted. Changes [ADR-0015](0015-allow-list-and-digests.md) and
[ADR-0025](0025-agent-observation.md) for two paths.

## Context

The agent sent the host name of every member and every etcd member as a
keyed digest: a host name is text the owner writes. The console therefore
named machines by their addresses, which people running a fleet do not
remember, and the API's `Machine.hostname` held an address. The owner asked
to see machine names.

Talos keeps no secret in a host name: no field the machinery redacts is a
host name, and Kubernetes shows the same name as a node's label
`kubernetes.io/hostname` to everyone who can list nodes.

## Decision

- The agent sends the `hostname` of a member and of an etcd member in
  clear when it has the strict form of a DNS name: labels of lower-case
  letters, digits and inner `-`, each of 1 to 63 characters, joined by
  dots, at most 253 characters in all, no trailing dot. Any other text
  (upper case, an underscore, a space, any other character, a longer
  value) leaves as the keyed digest it was. The member's id, the node
  name, stays a digest.
- The form is one named form of the allow-list code, used by the agent and
  again by the hub. The hub accepts a clear `hostname` at those two paths
  only in that form and refuses a report that holds any other clear text
  there. The form is not a form of the reviewed list: in the machine
  configuration a host name stays a digest.
- The API's `Machine.hostname` holds the clear host name, or, when the
  agent sent a digest (an older agent, or a name out of form), the address
  the machine is read at. That address stays first in `addresses`, and
  the machine's id and every request that names machines resolve through
  it, never through the host name. An etcd member is named by its host name
  when it came in clear, by its member id otherwise.
- The console names a machine by its host name, with its addresses beside
  it.

## Consequences

- The owner's text leaves the cluster here: whatever fits the form, a
  token of lower-case letters and digits of up to 253 characters included.
  A name whose last label is all digits (the form of an address) is a
  digest, so a name is never taken for another machine's address. The
  form leaves no room for a PEM block, a URL with credentials, a key=value
  pair or a sentence.
- The agent sends a host name in clear only to a hub whose session says it
  takes it; an older hub, which would refuse the chunk, is sent its digest.
  The agent learns this at its next session: a hub rolled back under a live
  session refuses its reports until the agent's pod is restarted.
- The marker test states this path as its one exception: a marker in the
  form of a host name, planted in the configuration's host name and
  answered by Talos as the member's, comes out there and nowhere else; a
  marker out of form comes out nowhere.
- A machine shown by an agent of an earlier release keeps its address as
  its name until that agent is replaced.
- Two machines may show the same name; they are still told apart by their
  addresses and ids.
