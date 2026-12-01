# 0087. A text is formatted and rewritten for Talos 1.14 by the hub on its YAML node tree, checked against itself, and only proposed

Date: 2026-11-30

Status: accepted. Builds on [ADR-0077](0077-intent-validation.md) and
[ADR-0084](0084-cluster-settings.md).

## Context

The owner writes the intent's text and its layers by hand, or pastes them
from elsewhere: indentation, quoting and the order of fields vary. Talos
1.14 moved six fields of the machine configuration to a new document,
`KubeNodeConfig`: `machine.nodeLabels`, `nodeAnnotations` and `nodeTaints`
became its `labels`, `annotations` and `taints`, and
`machine.kubelet.nodeIP`, `registerWithFQDN` and `skipNodeRegistration`
fields of the same names. The validation of a text (ADR-0077) says where a
field moved; the console wants a button that moves it, and `minosctl` the
same on a file.

Talos's own encoder writes a configuration from decoded values: it drops
every comment, sorts maps and adds empty fields, so it cannot format an
owner's text. The YAML library the hub already uses keeps comments, key
order and the style of each value in its node tree, but has open, silent
comment bugs: a comment above a document separator is lost when the next
document opens with two blocks of comments separated by a blank line
(yaml/go-yaml#416).

Talos 1.14 refuses a `KubeNodeConfig` document on a machine whose own
configuration still has any of the old fields, or
`cluster.allowSchedulingOnControlPlanes`. A control plane first configured
on Talos 1.13 has `machine.nodeLabels`, written by the 1.13 generator, and
an upgrade does not rewrite it; so has any machine an older text with the
old fields was applied to. On those machines the moved text is refused,
while the old fields stay valid on 1.14, with a warning.

A control plane first configured on Talos 1.7 or earlier (the generator
writes `machine.nodeLabels` from 1.8), or one whose owner removed
`machine.nodeLabels`, holds neither the old fields nor a `KubeNodeConfig`.
Talos then adds the control plane's role label
(`node-role.kubernetes.io/control-plane`) and its NoSchedule taint itself;
a `KubeNodeConfig` document is used as written, so a rewritten text would
drop both there.

## Decision

- **An operation.** `POST /clusters/{clusterId}/intent/format` takes a text
  (the intent's or a layer's), an action (`layout`, `schemaOrder` or
  `rewrite`) and, for a rewrite, the layer target. It answers the new text,
  the changes in words (with the document, the path and the line of the
  text sent) and, when it does not change the text, the refusals with their
  reasons. Nothing is stored. It is read like the intent (viewers of the
  cluster), like the validation. A text a save would refuse gets the same
  422.
- **On the node tree, per document.** The text is cut at its separator
  lines and each document is parsed alone, which keeps the comment of
  yaml/go-yaml#416. `layout` sets two-space indentation, one quoting style
  (plain where the value reads back as the same string in YAML 1.2 and
  1.1, double quotes otherwise), `---` between documents, no folding and LF
  line ends; key order, comments, block scalars and flow collections stay.
  `schemaOrder` also puts the fields of each document in the order Talos's
  types declare them (read by reflection over the machinery the hub is
  built with, inline fields in their place; the order is the same in 1.13
  and 1.14), keys Talos does not declare after them in their own order, and
  the entries of a map in the owner's order; a comment moves with its
  field.
- **Checked against itself.** Before a result is answered, the hub decodes
  it and the text, and compares the data (for a rewrite, against the move
  made again on plain data by separate code), and reads the comments of
  both from their lines, not from a parser's tree: every comment of the
  text must be in the result, and for `layout` in each document in the same
  order. A result that fails is refused ("lostComment", "dataChanged") and
  the text is left as it is.
- **The rewrite is a catalogue, forward only.** The six fields move to the
  text's own `KubeNodeConfig`, merged key by key, or to a new one after the
  machine configuration; a key set alike in both places is said once; a
  parent the move leaves empty goes, its comments kept above the first
  moved field. Refused, with the reason: `allowSchedulingOnControlPlanes`
  and `allowSchedulingOnMasters` (on 1.14 they are said by leaving out the
  control plane's taint: a change of meaning, not a move); an anchor, an
  alias or a merge key over a moved field (the intent's rules refuse them
  before); a key set one way in the old place and another in the new.
- **Only for one line, 1.14.0 or later.** The cluster's machines must all
  be on one Talos line, at 1.14.0 or later (a pre-release of 1.14.0 is
  before it), and the hub must validate for that line; otherwise the
  rewrite is refused with the reason: no machines, a version it cannot
  read, mixed lines, a line before 1.14.
- **Validated.** The new text is validated as ADR-0077 validates, for the
  line and the machines the target reaches; an error Talos gives the new
  text and not the old one refuses the rewrite.
- **The machines' own fields decide.** The rewrite is answered only when
  the cluster's agent is connected (as the API shows it: not stale,
  disconnected or detached) and its last report shows, as far as it can:
  - in its settings (ADR-0084), every machine of the cluster read and none
    of the old fields set on any;
  - by machine id, every control plane of the cluster holding the control
    plane's role label in a `KubeNodeConfig`. The hub draws these holders
    from the per-machine view when it publishes the report and keeps them
    beside the settings, outside the settings read. The holders must be
    known whole (no machine's settings unread or cut), the member list
    must have been read whole (not unreadable, not cut at the bound on
    machines, no member left out for its address), and at least one
    control plane must be known.

  Otherwise it is refused, saying why: `agentNotConnected`,
  `upgradedMachines` (which says the old fields stay valid on Talos 1.14,
  with a warning), or `nodeRoleImplicit`. The hub's generated configurations cannot answer it: one
  upgraded from 1.13 always carries `machine.nodeLabels`, and a third, a
  control plane first configured on 1.7, has neither the old fields nor a
  `KubeNodeConfig`; the rewrite's check runs the new text on that third
  one too, and quotes Talos's warning about the lost label in the refusal.
  The hub never adds the label or the taint for the owner.
- **Proposed, never saved.** The console shows the hub's text against the
  editor's, with the changes in words, and puts it in the editor only on
  "Replace the text"; it saves nothing and applies nothing. `minosctl
  intent format [--schema-order]` and `minosctl intent rewrite` read a file
  and print the new text, or with `--diff` the lines that change.

## Consequences

- A rewrite removes nothing from the machines. Where machines carry the
  old fields, the owner keeps them, or removes them from those machines
  with `talosctl` before rewriting: the intent does not delete fields.
- The decision is as far as the settings report can tell. The report
  leaves out a field that holds its zero value: a false
  `registerWithFQDN` or `skipNodeRegistration`, an empty `nodeIP: {}` and
  an empty map (`nodeLabels: {}`) are not in it, and neither is
  `cluster.allowSchedulingOnControlPlanes` (the agent does not report it).
  Talos refuses every one of them beside `KubeNodeConfig`, and the agent's
  comparison after a save says which machines refuse the text. A lost role
  label Talos only warns of, and a lost taint it does not check: the
  machine's own Talos does not catch those, which is why the hub refuses
  them before. The answer's note says so.
- The settings read counts the machines it read and names those it could
  not, not the ones it read; the old fields are judged on that count. The
  role label is judged on identities, from the facts kept beside it.
- The report is cluster-wide: a layer for workers is refused when a
  control plane carries the old fields or lacks the role label in a
  `KubeNodeConfig`.
- `schemaOrder` may move a comment with its field; it never drops one. A
  blank line between fields is not kept by any action.
- The text answered can be up to the contract's bound of a text; a result
  past it is refused.
