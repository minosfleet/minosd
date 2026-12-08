# 0087. A text is formatted and rewritten for Talos 1.14 by the hub on its YAML node tree, checked against itself, and only proposed

Date: 2026-11-30

## Context

Owners write or paste the intent's texts in many styles. Talos 1.14 moved
six fields (`machine.nodeLabels`, `nodeAnnotations`, `nodeTaints`, and the
kubelet's `nodeIP`, `registerWithFQDN`, `skipNodeRegistration`) to a new
document, `KubeNodeConfig`. Talos's encoder drops comments; the YAML
library keeps them, with a known bug (yaml/go-yaml#416). Talos 1.14 refuses `KubeNodeConfig` on
a machine that still holds an old field, as control planes first configured
on 1.13 do; and on a control plane with neither form it uses the document as
written, dropping the role label and taint Talos would add.

## Decision

- `POST /clusters/{clusterId}/intent/format` takes a text, an action
  (`layout`, `schemaOrder`, `rewrite`) and, for a rewrite, a target. It
  answers the new text and the changes in words, or refusals with reasons.
  Nothing is stored; readers are the intent's.
- Each document is parsed alone on the node tree. `layout` fixes indentation
  and quoting; `schemaOrder` also orders fields as Talos declares them.
- Before answering, the hub compares the data of result and text, and every
  comment by its lines; a result that fails is refused (`lostComment`,
  `dataChanged`).
- `rewrite` moves the six fields forward into the text's `KubeNodeConfig`.
  It refuses a change of meaning (`allowSchedulingOnControlPlanes`) and
  conflicting values; it runs only when every machine
  is on one line at 1.14.0 or later, and the new text is validated as in
  [0077](0077-intent-validation.md).
- It is answered only when the agent is connected and its last report shows
  every machine without the old fields and every control plane holding the
  role label in a `KubeNodeConfig`; otherwise `agentNotConnected`,
  `upgradedMachines` or `nodeRoleImplicit`. The hub never adds the label.
- Proposed, never saved: the console shows it against the editor;
  `minosctl intent format|rewrite` print it.

## Consequences

- A rewrite removes nothing from the machines.
- The report is cluster-wide: a workers layer is refused when a control
  plane blocks it.
