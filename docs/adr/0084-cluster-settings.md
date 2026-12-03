# 0084. A cluster's settings: the fields the manage mode may change, a value only where it is safe by type

Date: 2026-11-29

Status: accepted. Refines [ADR-0015](0015-allow-list-and-digests.md) and
[ADR-0066](0066-agent-apply-engine.md); builds on
[ADR-0063](0063-system-components.md) and
[ADR-0078](0078-agent-takes-layers.md).

## Context

Owners of a managed cluster asked to see, in one place, the settings
minosd can change without a reboot, how the machines stand on them and
where they differ, and to change them from there. Until now the manage mode
sent nothing of a machine's configuration beyond what the observation's
allow-list lets out ([ADR-0015](0015-allow-list-and-digests.md)), whose
reviewed paths are structural and few: most fields the engine may change
(extra arguments, labels, sysctls, time servers) leave only as digests,
and the keys of their maps as digests too.

A value can carry a secret when it is free text. Its type alone says when
it cannot: a boolean, a number, a word of a type Talos defines, a duration,
an address or a prefix. Node labels and taints are also readable by anyone
who can read the Node object.

## Decision

- **The agent reports the settings in the snapshot**, as objects of the
  kind `settings/<document kind>`, one per machine and document, sent only
  to a hub whose session says it takes them (`Session.settings`). An older
  hub gets snapshots without them; an older agent sends none, and the hub
  says so. A report of its own was not needed: the settings are made from
  the configuration the observation reads anyway, in the same pass, and
  carried, bounded and checked as the rest of a snapshot.
- **Which fields.** Those the engine's list of the machine's Talos line
  allows (now package `internal/agent/livelist`, which the engine reads
  too, and which holds no Talos call), less the arguments Talos denies and
  those that lock the owner or the agent out. A list is one setting at its
  path. Fields Talos changes only at a reboot are not on the list.
- **Each field says what it is by type** (`ObservedField.setting`): `bool`,
  `number`, `enum`, `duration`, `address`, `prefix`, `label` and `taint`
  stand in clear, rendered from the typed value; an address or a prefix of
  a string field, and a Talos keyword, only where the reviewed allow-list
  names that form. `text` (any other value) and `list` leave as the keyed
  digest of [ADR-0015](0015-allow-list-and-digests.md), under the
  existing key, with the field's sent path in what is digested. `secret`
  (a value the Talos machinery's redaction changes, as a registry
  password) is withheld with no digest. A map key stands in clear in the
  path when it has the form of a name, else as its digest.
- **Bounds.** At most 1024 settings per machine, paths of at most 512
  bytes, values in clear of at most 253 bytes; the rest is left out and
  said (`too-many`).
- **The hub checks** every settings object against the closed kinds, the
  form of each kind's value, the path's grammar and the manage mode's
  lists of the supported lines, and refuses the chunk otherwise. It keeps
  the newest derived view per cluster as a cache (table
  `cluster_settings`) and serves it at `GET /clusters/{clusterId}/settings`
  to a viewer of the cluster: sections, per field its kind, on how many
  machines, how many differ, and its values, most common first, each value
  in clear only where its kind is shown. Digests are used to count and
  never served. Secret values are not compared.
- **The hub checks a value in clear at its place**: a label or taint value
  only directly under the node's labels or taints maps; nothing else in
  clear under extra arguments, sysctls, sysfs, annotations, labels or
  taints; an enum one word of a known form; no value in clear at a field
  whose name says it is a secret, nor one that looks like key material.
  The agent asks the same rule before it sends a value in clear, and sends
  a value or a map key that looks like key material as a digest.
- **Structured edits.** `POST /clusters/{clusterId}/intent/edits` and
  `POST .../intent/layers/{layerId}/edits` (an operator of the cluster,
  If-Match) take field edits (document, path in the settings' form, value,
  and whether it is written as a bool, a number or a string) and merge them
  into the one document of their kind of that part, which is added when
  there is none; the rest of the text and its comments stay as the YAML
  library keeps them. The result is saved as a replace of that part is,
  with every check of the intent. A second document of one kind would be
  refused by the intent, so a text is never appended to.
- **The console** shows the settings on a cluster's Settings tab. On a
  manage cluster, edits gather in a draft; "Review N changes" shows them,
  and Save sends them as structured edits to the cluster's text or to a
  chosen layer (a cluster without an intent first declares one with no
  text). Applying is the Intent tab's Apply: there is no second way to
  change a cluster. A value not shown is replaced by typing a new one;
  lists, secrets and the places the intent refuses whatever they hold
  (registry auth and TLS, the kubelet's extraConfig and
  credentialProviderConfig, pods) are shown and not offered for editing.
- **Both modes.** The settings are a read: the agent sends them in the
  observe mode as well as in the manage mode.

## Consequences

- What leaves a cluster grows, for these fields only: their paths with
  clear map keys, their kinds, and the values safe by type. Free text
  still leaves only as digests: the leak test plants a marker in every
  place of every document that takes a string and finds none in the
  settings outside a map key in clear and the value of a node label or
  taint at its own place (the cut is made by place, never by the kind the
  agent gave).
- A map key in clear is owner text by design: a key that does not have
  the form of a name stays a digest.
- Two machines with the same free-text value show as "same", which a
  digest of the key generation already allowed in the snapshot.
- An edit changes the value in place, in the one document of its kind; the
  YAML library may reflow the text it rewrites (indentation of two spaces).
- The engine's list moved to its own package; the engine builds its copy
  from it and its tests are unchanged.

Later: 2026-12-03. The intent no longer refuses the owner's free-form
fields, but the engine's list refuses them on both lines until each is
tried on a stand (pods, a registry's configuration, log destinations, the
kubelet's credential provider and extra configuration, and the rest the
intent refused before). These are therefore no longer settings: a
registry's configuration (`machine.registries.config`, its auth and TLS),
`machine.pods`, `machine.logging` (its destinations),
`machine.kubelet.extraConfig` and `machine.kubelet.credentialProviderConfig`.
An agent of this release leaves them out; the hub still takes them from an
agent of an earlier release, so that its snapshot is not refused
([ADR-0101](0101-owner-text.md)).
