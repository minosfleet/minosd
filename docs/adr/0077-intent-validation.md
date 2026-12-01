# 0077. A text is validated per Talos line on request: Talos's own checks on generated configurations, the line's schema for what it no longer describes

Date: 2026-11-27

Status: accepted. Refines [ADR-0057](0057-cluster-intent.md) and
[ADR-0076](0076-targeted-intent-layers.md).

## Context

An owner writes the intent's text, or a layer's, by hand. Until the agent
compares it on the machines, nothing says that a field is misspelled, that
a value is one Talos refuses, or that Talos 1.14 moved a field to another
document. The console wants to say so while the owner types, and before
save and Apply; `minosctl` and a provider want the same answer.

Talos publishes a JSON schema of its configuration per line, in its
machinery module. The 1.14 schema is not a superset of what Talos takes: it
leaves out the deprecated fields of the machine configuration (such as
`machine.nodeLabels` and `machine.kubelet`), which Talos still accepts, and
refuses `machine.nodeLabels` only beside a `KubeNodeConfig` document. Talos's
own decoder refuses unknown fields, and its `Validate` checks values and
the rules between documents without a node.

## Decision

- **An operation.** `POST /clusters/{clusterId}/intent/validation` takes a
  text, optionally the layer target it will be saved with and the Talos
  lines to validate for; otherwise the lines are those of the machines the
  target reaches, or of the whole cluster. It answers per line a list of
  problems: document, field path, the text's line, a severity (`error`,
  `warning`), a kind (`unknownField`, `unknownDocument`, `invalidValue`,
  `conflict`, `deprecated`, `moved`; open, as every response enum), Talos's
  message and a hint where a field moved. It is read like the intent
  (viewers of the cluster). A text a save would refuse gets the same 422
  and is not validated; a cluster without machines and without lines gets
  422.
- **Talos's own check.** Per line the text is applied with Talos's patcher
  to configurations the hub generates for that line, a control plane and a
  worker, loaded with the strict decoder and validated with `Validate` in a
  mode that needs no node. On 1.14 both a machine first configured on 1.14
  and one upgraded from 1.13 are tried: they hold different documents. What
  fails on every configuration tried is an error; what fails on some is a
  warning that names the role or the origin. What the generated
  configuration already draws from Talos is not counted.
- **The line's schema.** Each document is checked against its kind in the
  line's schema, embedded in the hub (1.13 from tag v1.13.12, 1.14 from the
  machinery module v1.14.5, MPL-2.0, unchanged). A field the schema does
  not describe is an error when Talos's decoder refuses it too, and a
  warning (`deprecated`, or `moved` with a hint for the fields that went to
  `KubeNodeConfig`) when it takes it. A document kind a line does not know
  is an error, from the same table the agent's comparison uses. The schema
  is read with `santhosh-tekuri/jsonschema` v6.
- **Advice, not a gate.** A save refuses what it refused before and nothing
  more; a text with problems can be saved. The agent's comparison on the
  machines stays the last word, and keeps Apply from being pressed where a
  machine finds the text invalid.
- **Nothing kept.** The text, the generated configurations' use and the
  answer live for one call. The configurations are generated with secrets
  drawn for them alone, never a cluster's.
- **Bounds.** A text of at most 256 KiB, a validation of at most 10 s (503
  beyond), at most four at once per hub process.

## Consequences

- The hub is built with one Talos machinery, the newest line's. A 1.13
  configuration is generated under the 1.13 version contract and judged by
  that machinery: a field that only 1.14 knows is a warning on 1.13 (its
  schema does not describe it and the machinery takes it), not an error.
  A machine's own Talos decides.
- The configurations are generated, not the cluster's: a problem that comes
  from a machine's own configuration (its disks, its network, a setting the
  owner made with `talosctl`) is not seen here. The agent's comparison sees
  it.
- On 1.14 the deprecated fields of the machine configuration are warnings,
  so a text written for 1.13 shows several on 1.14; they say what to move
  before Talos removes them.
- A labels target is validated on both roles: the hub does not know the
  nodes' labels.
- Talos's messages may quote values of the text, as the text itself does;
  they go only to the caller who sent it.
