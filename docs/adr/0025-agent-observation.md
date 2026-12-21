# 0025. The agent's observation: three forms of a value, forms for clear values, one Secret the agent writes

Date: 2026-11-22

## Context

Building the allow-list of [0015](0015-allow-list-and-digests.md) and
[0018](0018-allow-list-from-machinery-types.md) left questions: a redacted
field would leave as a digest of the redaction text; a path says where a
value may be clear, not what it is (a marker test found markers at five
"short word" paths); one module cannot link two machinery versions; and the
digest key must be written by code that makes no write call
([0012](0012-agent-holds-os-admin.md)).

## Decision

- A value is clear, digest or withheld. A field the redaction changes is
  withheld: nothing derived from it leaves.
- A clear value must have the form its entry names (number, enumeration,
  parsed address, image reference, name, version, one word of a closed
  Talos list); anything else at that path is a digest.
- The agent walks typed documents with the same walk that generates the
  lists. Free-form subtrees are one digest; map keys are digests. A digest
  covers kind and path as well as value.
- A configuration the machinery cannot decode sends nothing.
- One program generates both lines' lists, the older through `-modfile`.
- The agent writes one object: its digest key Secret, once, by `update`
  on that name.
- Host names are digests; the list has a fixed part it cannot grow past,
  and its sha256 is pinned in a test.

## Consequences

- The hub sees that a secret field is set, never that it changed.
- Owner's names, image references and addresses leave as they are.
- Built: `internal/agent/allowlist`, `internal/agent/observe`,
  `tools/allowlist-gen`.

Later: the Secret is in the attach inventory; members named by node IP
([0068](0068-machine-named-by-node-ip.md)); DNS-form host names in clear
([0094](0094-member-host-names-in-clear.md)); the keys of the sysctl,
sysfs and mirrors maps and a mirror's name in clear
([0150](0150-kernel-parameter-names-and-registry-hosts-in-clear.md)).

Later: 2026-12-22: the machines are read side by side, sixteen at once,
each within its own 30 seconds, and joined in the members' order. A pass
takes at most 30 seconds for the member list and 30 for every sixteen
machines, beside the lists from Kubernetes: one after another, ten machines
without power held it for over three minutes, and the hub showed the
whole cluster disconnected.
