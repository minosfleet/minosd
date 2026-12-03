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
- The manage mode did not apply it at first; see the Later line.
- Talos 1.13 has no such document; its legacy `machine.files` entry stays
  refused.
- An agent built before this change refuses the whole intent (it fails
  closed) until it is updated.
- An admitted text can still differ in whitespace, quoting and key escapes
  within its 4 KiB; no secret fits in a boolean and a list of keys.
- The TOML library has mostly one maintainer, short of the rule of two: it
  is taken because containerd itself parses its configuration with it, the
  input is bounded and its advisory is fixed in the pinned version.

Later: 2026-12-03. The manage mode applies a fragment on Talos 1.14, and
adds the document to a machine that has none: a fragment applied with
talosctl on a 1.14 stand restarted containerd in a fifth of a second
without a reboot and kept the running containers (the engine's own try and
gates were not run on a stand). A key that joins the reviewed list needs
its own such trial. minosd never removes a fragment (a revert leaves the
document); `talosctl` does.

Later: 2026-12-03. The hub no longer judges a fragment by its keys: it
stores any fragment as the owner's text, refused only for a private key.
The key list moved to the agent, where it gates what the manage mode
applies: a fragment whose every key is on the reviewed list is applied,
any other is refused as not live. A removal of the content is still never
made ([ADR-0101](0101-owner-text.md)).
