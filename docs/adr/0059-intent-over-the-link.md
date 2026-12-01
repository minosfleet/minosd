# 0059. The intent reaches the agent over its link, and the comparison comes back the same way

Date: 2026-11-25

Status: accepted. Refines [ADR-0033](0033-agent-link-protocol.md),
[ADR-0040](0040-agent-process.md) and
[ADR-0057](0057-cluster-intent.md).

## Context

[ADR-0057](0057-cluster-intent.md) put the comparison of a cluster with its
owner's intent in the agent and left open how the intent reaches the agent
and how the result reaches the hub. The agent holds one credential towards
the hub, the certificate of its link, and no token of the API; a second
credential in the cluster would be a second thing to protect and to remove
on detach. The intent changes between sessions, so a field of the answer to
`Hello` would be stale for as long as a session lasts, and it would grow
every `Hello`.

## Decision

- **Two calls of the link, both new and both unary, made by the agent.**
  `Intent` reads the intent of the agent's own cluster (its text, version
  and digest), or "none". `IntentReport` sends, for one machine, the version
  and digest compared against, the machine's Talos version and, for each
  field path of the intent, its document, path and state, with a fixed
  message for `invalid`; never a value.
- **Held as a chunk is held.** Only the active session of the active binding
  is answered; another epoch or stream is `Fenced`, a revoked or unknown
  binding refused, and nothing changes. A taken call is heard by the
  session timer. The binding names the cluster: no request names another.
- **The hub checks a report whole** before it keeps any of it: the version
  it holds now (an older one is answered "the intent changed", and nothing
  is kept; one it never gave, or a digest that is not that version's, is
  refused), a machine of the cluster's current view, one entry for each path
  of the intent and no other, a state of the four, and a message only for
  `invalid` and only in one of the fixed forms (the field path of the entry
  or a part of it, the document kind and the machine's Talos line). The
  refusal names a rule, never what the agent sent.
- **The hub reads the text of an intent outside its write transaction**,
  once per digest, and writes in the transaction only what changed: a
  report equal to the kept one writes nothing and announces nothing, and
  its time stays that of the first.
- **What the hub keeps** is the newest report of each machine, in a table
  classed as cache: a lost hub has the next comparison. The report goes
  with its machine and with the intent: deleting the intent deletes the
  reports. A report against an earlier version is shown `outdated`.
- **When the agent compares**: after each snapshot the hub published, once
  a period, so that every machine it reports is in the hub's view. It reads
  each machine's version and configuration through the Talos API with the
  credential it already holds, redacts the configuration at once with the
  machinery's own redaction, and holds it against the intent by the rules
  of [ADR-0057](0057-cluster-intent.md). Validation errors count only when
  the intent adds them to the machine's own (the machine's own are those
  of its configuration taken through the patcher by a patch that changes
  nothing: validating the redacted copy as read does not report the 1.14
  conflicts between a v1alpha1 field and its document, validating what
  the patcher returns does). Talos reports only the first such conflict,
  so on a machine that already has one, a path the intent adds behind it
  can read `absent` where a clean machine would read `invalid`. A path
  whose patch, applied alone to the redacted copy with Talos's patcher,
  changes nothing is `matches`, whatever its value (a zero number or an
  empty value Talos's merge skips included); otherwise it is judged by the
  rules of ADR-0057. A map entry the machine lacks is added by the patcher
  even with an empty value, so it is `absent`.
- **A machine that cannot be compared is said to be so.** Its Talos
  version is not in the form of one, its line is older or newer than the
  lines the agent's table of document kinds was written from (1.13 and
  1.14 for this version), its configuration cannot be read or loaded, or
  the hub refused its report: the agent sends a report that says "not
  compared", and the hub removes what it kept of the machine, so that an
  earlier report does not stand as current.
- **Compatibility.** A hub without the calls answers "unimplemented"; the
  agent then asks no more until its next session, and its machines stay
  "not compared". An agent without the calls never asks, and the hub shows
  its machines "not compared". The agent reads the intent before it sends
  any report, so a report never reaches a hub that does not take it.

## Consequences

- Nothing new is created in a cluster: the intent is kept in the agent's
  memory only, the agent's Role and the attach inventory are unchanged, and
  detach is unchanged.
- In the observe mode the agent still has no write call: the comparison
  reaches a machine only through the reader of the Talos API, and a test
  holds its code to a list of what it may import and call.
- A test of the agent's reports holds the leak probe of the stand trial:
  every value the redaction changes and a marker planted in every string the
  owner set by hand, searched in the encoded reports, on both supported
  Talos lines and both machine types.
- A report is at most about 1.8 MB (1,000 paths at their longest); the link
  takes one report of a cluster at a time, as it takes one chunk.
- The table of document kinds per Talos line is written down from the
  machinery of each line; a test fails when the pinned machinery registers
  a kind the table does not name.
- The comparison costs one more read of each machine's version and
  configuration per period.
- A list is judged by whether the intent's elements are in it. Talos
  replaces some lists on a merge instead of adding to them (the pod and
  service subnets, among others): such a list shows `matches` while
  applying the intent would remove the machine's other elements. This
  matters when the intent is applied, a later step, which must use the
  merge's own result and not this state.
- The states answer, for any field the intent names that is neither secret
  nor redacted, whether the machine's value is the one the intent gives. A
  viewer of the cluster who may save an intent (an operator) can so learn
  such a value by trying values, as an operator can read it through the
  hub's view of the machine where the allow-list sends it in clear, and
  otherwise not. The paths Talos redacts and the places of free text are
  refused at the save, so this cannot be used on them.

Later: 2026-11-26. A value that Talos's merge takes whole is judged by
equality: it `matches` only when the machine has the same value, a list
with the same elements in the same order, and otherwise `differs`. Taken
whole are a field with the struct tag `merge:"replace"` in the machinery
(the pod and service subnets, the ports and ingress of a network rule, the
search domains of the resolver, the lists of a BGP instance, among others)
and the value of a key of a map that merges itself (the machinery's `Args`:
every `extraArgs` that is a map, whose merge copies each key's value over the old one, so
a list such as `feature-gates` is replaced). A path under a field taken
whole is judged at that field, against all the intent sets under it. The
agent reads the tags and the types from the machinery it is built with,
field by field along the path, so the rule follows that machinery and no
list of fields is kept; a test walks every field of every document kind
and fails when the two disagree. A path into an untyped place that the hub
accepts (the requests and limits of a pod's resources) has no tags below,
and is judged as any other. The Talos 1.13 machinery merges the resolver's
search domains into each other, the 1.14 one replaces them; the agent
judges both lines by its own (1.14) machinery, the stricter reading. The
limit stated above for lists Talos replaces no longer holds. Still judged
by their elements, an element held when it has at least the fields the
intent gives it, are the lists that a type of the machinery merges by its
own rule, by a key (the network interfaces, the VLANs, the admission
plugins, the files of an extension service, the image verification rules).
Most of them merge an element into the one of the same key; the image
verification rules replace the rule of the same image pattern whole, so
there a rule can read `matches` while applying the intent would drop
fields of it the intent does not name.
