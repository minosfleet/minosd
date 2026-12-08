# 0094. A machine's host name leaves the cluster in clear when it has the form of a DNS name

Date: 2026-12-02

## Context

The agent sent member and etcd member host names as keyed digests, so the
console named machines by addresses people do not remember. Talos keeps no
secret in a host name, and Kubernetes shows it as `kubernetes.io/hostname`
to anyone who can list nodes.

## Decision

- The agent sends a member's and an etcd member's `hostname` in clear only
  in the strict form of a DNS name: lower-case labels of letters, digits and
  inner `-`, 1-63 characters each, at most 253 in all, no trailing dot. Any
  other text stays a digest; so does the member id.
- The form is one named form of the allow-list code, checked by the agent
  and again by the hub, at those two paths only; in the machine
  configuration a host name stays a digest.
- `Machine.hostname` holds the clear name, or the machine's address when a
  digest came. Machine ids and requests still resolve through the address,
  never the name.
- The console names a machine by its host name, addresses beside it.

## Consequences

- Owner text leaves here: whatever fits the form. A name whose last label
  is all digits stays a digest, so it is never taken for an address; the
  form leaves no room for a PEM block, a URL with credentials or a sentence.
- The agent sends clear names only to a hub whose session takes them.
- The marker test states this path as its one exception.
- Two machines may show the same name; addresses and ids tell them apart.
