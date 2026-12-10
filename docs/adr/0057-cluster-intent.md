# 0057. The owner's intent for a cluster, compared in the agent on a redacted copy

Date: 2026-11-25

## Context

The hub cannot say whether a cluster is what its owner wants, because it
does not know what the owner wants; Talos owners state it as
strategic-merge patches. Comparing on the hub would need whole
configurations to leave the cluster, against
[0015](0015-allow-list-and-digests.md): Talos's redaction does not reach
users' own data, and in a trial on 1.13 and 1.14 Talos's own diff text put a
secret into 13 of 41 comparisons. The trial also showed list elements
doubled by a merge and JSON 6902 patches refused.

## Decision

- The intent is a resource of the contract, one per cluster, at
  `/clusters/{clusterId}/intent`: create, read, replace with If-Match,
  delete; the server sets id, version, digest, author, time and etag.
- The hub refuses key material anywhere in the text, fields Talos redacts,
  untyped and environment fields, credentials in names, keys and URLs,
  JSON 6902 patches, `$patch` directives, anchors, duplicate keys and text
  that is not YAML or not a Talos document. A 422 names each refused part by
  line and path, never a value.
- The agent compares with no write call: it redacts each machine's
  configuration at once, applies the intent with Talos's own patcher,
  validates, and decides per named path `matches`, `differs` (lists by
  containment), `absent` or `invalid` (from the machine's own Talos minor).
- Only paths and states leave the cluster, never a value or a diff.
- Reads: per-machine reports and per-path counts, as caches; open enums.

## Consequences

- An owner sees which machines differ and where, with no value leaving the
  cluster; a difference inside a redacted value cannot be seen.
- The intent is the hub's own; losing the hub loses it, the reports return.

Later: over the link ([0059](0059-intent-over-the-link.md)); measured false
refusals narrowed the name rule (2026-11-26); versions
([0075](0075-intent-versions.md)); targeted layers
([0076](0076-targeted-intent-layers.md)); CRI fragment keys
([0099](0099-cri-fragment-keys.md)); refusals narrowed to the cluster's own
secrets, the text read only by those who may change the cluster
([0101](0101-owner-text.md)); `$patch: delete` taken for one key of a
node's labels or taints ([0128](0128-remove-a-node-label-or-taint.md)).
