# 0099. A CRI configuration fragment is admitted by its keys, not as text

Date: 2026-12-03

Status: accepted. Narrows the refusal of free-form fields in the intent for
one field.

## Context

The intent refuses fields whose value is free text, because a secret
usually lives there. Owners need one such field: the content of Talos's
`CRICustomizationConfig` (Talos 1.14), a containerd configuration fragment;
Spegel, for one, needs `discard_unpacked_layers = false` there. The
fragment is containerd's own configuration: it can carry registry
passwords and Authorization headers by design and can redefine containerd
itself (stream processors, runtimes, imports). A scan of the text for keys
cannot make that safe, and Talos's redaction does not touch it.

## Decision

- The hub parses the fragment as TOML (`github.com/pelletier/go-toml/v2`)
  and admits it only when every key it sets is on a reviewed list, with a
  value of the listed type. The list holds one key:
  `plugins."io.containerd.cri.v1.images".discard_unpacked_layers`, a
  boolean. A key joins the list on review.
- A fragment with a comment, an array or an inline table, more than 4 KiB,
  a YAML tag of its own, or text that does not parse is refused, as before,
  with the reason `secretField` at the path `content`. A removal of the
  content is never made: it would delete whatever fragment the machine
  holds.

## Consequences

- An admitted fragment is saved and compared like any other field.
- The manage mode does not apply it yet: the agent changes only the fields
  of its live list, and a document joins that list after a stand trial
  (the CRI restarts without a reboot on Talos 1.14, the containers stay,
  the gates pass).
- Talos 1.13 has no such document; its legacy `machine.files` entry stays
  refused.
- Once a fragment is in the intent, a machine whose fragment differs is
  refused whole by the manage mode's build, its live fields included: set
  the fragment with talosctl on every machine first. An agent built before
  this change refuses the whole intent (it fails closed) until it is
  updated.
- An admitted text can still differ in whitespace, quoting and key escapes
  within its 4 KiB; no secret fits in a boolean and a list of keys.
- The TOML library has mostly one maintainer, short of the rule of two: it
  is taken because containerd itself parses its configuration with it, the
  input is bounded and its advisory is fixed in the pinned version.

Later: 2026-12-03. The key list is gone: the fragment's content is the
owner's free text, refused only for a private key; a removal of it is still
never made ([ADR-0101](0101-owner-text.md)).
