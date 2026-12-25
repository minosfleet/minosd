# 0084. A cluster's settings: the fields the manage mode may change, a value only where it is safe by type

Date: 2026-11-29

## Context

Owners of a managed cluster asked to see, in one place, the settings minosd
can change without a reboot, where machines differ. The observation's allow-list ([0015](0015-allow-list-and-digests.md))
let most such fields out only as digests. A value's type says when it cannot
carry a secret: a boolean, number, Talos word, duration, address or prefix.

## Decision

- The agent reports settings in the snapshot as `settings/<kind>` objects,
  one per machine and document, only to a hub that takes them, in both
  modes. The fields are the engine's list for the machine's Talos line
  (package `internal/agent/livelist`), less denied and lock-out arguments.
- Each field says its type: `bool`, `number`, `enum`, `duration`, `address`,
  `prefix`, `label`, `taint` stand in clear; `text` and `list` leave as keyed
  digests; `secret` is withheld. A map key stands in clear only in the form
  of a name.
- The hub checks each value in clear at its place (label and taint values
  only under the node's labels or taints, nothing that looks like key
  material), keeps the newest view as a cache and serves
  `GET /clusters/{clusterId}/settings`. Digests are never served.
- `POST .../intent/edits` and `.../layers/{layerId}/edits` merge field edits
  into the one document of their kind in that part, saved as a replace is.
- The console's Settings tab gathers edits into a draft saved as structured
  edits; applying stays the Intent tab's Apply.

## Consequences

- What leaves a cluster grows for these fields only; a leak test plants a
  marker in every string field and finds none outside clear map keys and
  node label or taint values.

Later: 2026-12-03, [0101](0101-owner-text.md): the owner's free-form fields
(registries, pods, logging, the kubelet's extra and credential
configuration) are no longer settings.

Later: 2026-12-23: a value names its machines, the most common one too, and
their role when they are all of it. An edit goes to the part that reaches just
the machines that have the value now; the review names those another part would
newly give it to. Each part is a save of its own.

Later: 2026-12-25: where one part alone states a setting, its edit goes there.
