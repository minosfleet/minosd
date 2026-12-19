# 0200. Values the owner wrote where Talos redacts stay on the machine

Date: 2026-12-20

## Context

Settings are the difference from Talos's generated base (ADR 0197) and
carry no value Talos redacts (ADR 0198). Owners write such values
themselves: a registry password, a WireGuard key, a disk passphrase, the
SideroLink token. A machine holding one had no settings at all.

## Decision

- A value Talos redacts that the base does not hold at the same place,
  and that equals no value the base redacts, is written `!kept` in the
  settings. It stays on the machine; an apply takes it from there.
- The cluster's own secrets come from the bundle and are in the base. A
  machine whose secret differs from them still has no settings, under any
  contract: a contract that lays them out elsewhere is never chosen.
- The settings check takes `!kept` only at a field Talos redacts, never at
  the identity and never as a list element. Talos's marker is never
  written as a value of its own.
- A registry's credentials document is judged field by field: its
  secrets are kept or refused, its other fields are the owner's.

## Consequences

- No secret value leaves the cluster on this path; the hub sees only that
  a value is kept.
- A cluster whose etcd encryption still uses an aescbc secret now has
  settings: the secret is kept.
- An apply must refuse a `!kept` where the machine holds nothing; that
  comes with the apply from the base.
