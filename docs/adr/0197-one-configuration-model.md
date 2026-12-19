# 0197. One configuration model, rendered from Talos's base

Date: 2026-12-19

## Context

A cluster's configuration could be written in two forms. Patches were
applied onto each machine's live configuration, so deleting a line
removed nothing from a machine. The whole form could remove things, but
it was a second model, with `!kept` values and its own import. Users
found the two forms confusing.

Talos's documentation recommends keeping only patches and generating the
machine configuration from them each time. Trials on Talos 1.13 and 1.14
showed that Talos's generated base plus the difference from it gives back
a running machine's configuration exactly. This held on both roles,
after an upgrade from 1.13, and with any version contract.

## Decision

- One model. Settings are Talos patches over Talos's generated base for
  the cluster. A machine's configuration is that base with the settings
  patched in, never the live configuration with patches added. A line
  deleted from the settings returns to Talos's default at the next apply.
- The base is generated with the cluster's own secrets bundle, read from
  a control plane's configuration; a worker's holds no CA keys. The
  agent generates it, and the secrets never leave the cluster.
- Import is the difference between the base and what a machine runs.
  The difference is checked by rendering it and comparing the result with
  the machine, document by document, before it is given.
- The cluster's version contract decides Talos's defaults. It is
  inferred as the supported contract whose base needs the fewest
  settings, and never one whose settings would carry a secret. Once
  chosen it is kept, and the owner may name another.
- The code lives in `internal/talosbase`. This change adds the package
  only; import, apply and the console follow in later changes.

## Consequences

- A wrong contract changes no machine. It only writes more of Talos's
  defaults down as settings, and with a contract of another document
  layout the settings would carry the cluster's secrets. Settings that
  carry a secret are marked so and never leave the agent.
- Talos's patcher cannot delete a field inside some of its types, such
  as a certificate. A difference that needs such a deletion is refused,
  not approximated.
- The whole form and its `!kept` values go once import and apply move to
  the base.
