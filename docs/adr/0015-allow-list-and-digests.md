# 0015. What the agent sends is an allow-list; every other value leaves as a keyed digest

Date: 2026-11-21

Status: accepted.

## Context

[ADR-0012](0012-agent-holds-os-admin.md) relies on the agent removing every
secret before anything leaves the cluster. A probe on a Talos 1.14.5
cluster showed that `RedactSecrets` of the Talos machinery removes every
secret that Talos itself defines (9 fields on a control-plane machine, with
no original value left in the output). Text the owner writes is not
touched: a marker planted in four places came out of all four:
- an inline manifest;
- an environment variable;
- a file's content;
- an extra argument of the kubelet.

The discovery `clusterID` is not treated as a secret either. Redaction alone
therefore does not keep secrets in the cluster.

## Decision

- The agent first applies the machinery's redaction.
- It then sends in clear only the values whose field path is on a reviewed
  allow-list of structural, non-secret fields: versions, image references,
  addresses and subnets, feature switches, names of documents and
  extensions.
- **Every other value, `clusterID` included, leaves as an HMAC-SHA256
  digest** under a key that the agent generates in the cluster and never
  sends. The key lives in a Secret in the agent's namespace and is removed
  on detach.
- **Differences against the delivered configuration are computed by the
  agent inside the cluster.** minosd sees field paths, "changed" or "same",
  and allow-listed values only.
- The allow-list lives in the agent's code and grows only by review.
- The test of [ADR-0012](0012-agent-holds-os-admin.md) plants a distinct
  marker in every string field that the configuration schema of each
  supported Talos line allows, and passes only when no marker appears in
  the agent's outbound traffic. A pattern scan alone was shown blind to
  these fields.

## Consequences

- minosd can show that two nodes differ in a free-form field, but not how;
  the owner looks at the value in the cluster with `talosctl`.
- Equal values give equal digests within one cluster, so nodes with the
  same value can be grouped without the value being seen. Digests from
  different clusters cannot be compared, because each cluster has its own
  key.
- Not built yet: all of the above is meant for the agent of the first
  release.
- A new field defaults to a digest until it is reviewed onto the list.

Later: generating the allow-list from the machinery's Go types is decided in [ADR-0018](0018-allow-list-from-machinery-types.md).

Later (2026-11-25): besides the allow-listed values, the agent sends, for each
field path of the owner's intent, the document, the path and a state, never a
value; see [ADR-0057](0057-cluster-intent.md).

Later (2026-12-02): the host name of a member and of an etcd member, as
Talos reports it, leaves in clear when it has the strict form of a DNS
name; in the configuration it stays a digest; see
[ADR-0094](0094-member-host-names-in-clear.md).
