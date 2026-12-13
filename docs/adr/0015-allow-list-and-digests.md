# 0015. What the agent sends is an allow-list; every other value leaves as a keyed digest

Date: 2026-11-21

## Context

[0012](0012-agent-holds-os-admin.md) relies on the agent removing every
secret before anything leaves. On Talos 1.14.5 the machinery's
`RedactSecrets` removed every secret Talos defines, but a marker planted in
an inline manifest, an environment variable, a file and a kubelet argument
came out untouched, and `clusterID` is not treated as secret.

## Decision

- The agent applies the machinery's redaction first.
- It sends in clear only values whose field path is on a reviewed
  allow-list of structural fields: versions, image references, addresses,
  switches, names of documents and extensions.
- Every other value, `clusterID` included, leaves as an HMAC-SHA256 digest
  under a key the agent generates in the cluster and never sends; the key's
  Secret is removed on detach.
- Differences are computed by the agent; minosd sees paths, "changed" or
  "same", and allow-listed values.
- A test plants a distinct marker in every string field each supported
  line allows and passes only when none leaves; a pattern scan alone was
  blind to these fields.

## Consequences

- minosd shows that free-form fields differ, not how. Equal values group by
  digest within a cluster, never across clusters.
- A new field is a digest until reviewed onto the list.

Later: the list is generated from the machinery's types
([0018](0018-allow-list-from-machinery-types.md)); intent states per path
([0057](0057-cluster-intent.md)); DNS-form host names in clear
([0094](0094-member-host-names-in-clear.md)); kernel parameter names and
registry hosts in clear ([0150](0150-kernel-parameter-names-and-registry-hosts-in-clear.md)).
