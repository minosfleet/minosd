# 0197. One configuration model, rendered from Talos's base

Date: 2026-12-19

## Context

A configuration had two forms. Patches went onto each machine's live
configuration, so deleting a line removed nothing. The whole form could
remove things, but was a second model with its own import. Users found
the two confusing.

Talos recommends keeping only patches and generating the configuration
from them. Trials on 1.13 and 1.14 showed Talos's generated base plus the
difference from it gives back a running configuration exactly, on both
roles, after an upgrade, with any contract.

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
  inferred as the contract whose base needs the fewest settings that
  carry no secret, then kept; the owner may name another. A cluster
  where every contract's settings carry a secret is refused for now
  (etcd encrypted with an aescbc secret, which Talos no longer makes).
- This change adds `internal/talosbase` only; import, apply and the
  console follow.

## Consequences

- A wrong contract changes no machine; it writes more defaults down as
  settings. Settings are redacted and scanned before they leave the
  agent, as every read of a configuration is.
- Talos's patcher cannot delete a field inside some of its types, such
  as a certificate. A difference that needs such a deletion is refused,
  not approximated.
- The whole form and its `!kept` values go once import and apply move to
  the base.

Later: `!kept` stays, for values the base lacks ([0200](0200-values-kept-on-the-machine.md)).
