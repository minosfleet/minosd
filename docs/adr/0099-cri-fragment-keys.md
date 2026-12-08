# 0099. A CRI configuration fragment is admitted by its keys, not as text

Date: 2026-12-03

## Context

The intent refused free-text fields. Owners need one: the content of Talos
1.14's `CRICustomizationConfig`, a containerd fragment (Spegel needs
`discard_unpacked_layers = false`). The fragment can carry registry
passwords and redefine containerd itself; a key scan cannot make it safe,
and Talos's redaction does not touch it.

## Decision

- The hub parses the fragment as TOML (`github.com/pelletier/go-toml/v2`)
  and admits it only when every key it sets is on a reviewed list with the
  listed type. The list holds one key:
  `plugins."io.containerd.cri.v1.images".discard_unpacked_layers`, boolean.
- A comment, an array, an inline table, more than 4 KiB or text that does
  not parse is refused (`secretField`). A removal of the content is never
  made: it would delete whatever fragment the machine holds.

## Consequences

- Talos 1.13 has no such document.
- An older agent refuses the whole intent until updated.
- The TOML library has mostly one maintainer: taken because containerd
  parses its own configuration with it, the input is bounded and its
  advisory is fixed in the pinned version.

Later: 2026-12-03. The manage mode applies a fragment on Talos 1.14; on a
stand containerd restarted in a fifth of a second without a reboot, keeping
running containers. A key joining the list needs its own trial.

Later: 2026-12-03, [0101](0101-owner-text.md): the hub stores any fragment
as owner text; the key list moved to the agent, where it gates what the
manage mode applies.
