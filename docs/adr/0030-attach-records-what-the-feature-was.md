# 0030. Attach records what the Talos feature was, and detach puts back exactly that

Date: 2026-11-22

## Context

The first `minosctl` decided from what Talos reports of the feature, and
reviews reproduced three ways that left the owner's configuration changed:
an explicit `enabled: false` on 1.13 (reported like an absent field, then
removed), a feature that was on before attach (switched off by detach), and
an upgrade from 1.13 to 1.14 between attach and detach (1.14 keeps the old
field and refuses both forms together). Detach also stopped at a Talos line
it did not know. The feature's form is only in the machine configuration,
which holds the cluster's keys.

## Decision

- `minosctl attach --apply` reads the feature's form on every control plane
  through the owner's tools, takes only the feature out, and prints,
  writes or quotes nothing else of the configuration.
- It records what it found in the ConfigMap `minosd-attach-record` (in the
  inventory) and a local copy, before it changes a machine; nothing reaches
  the hub.
- A switched-off field is replaced in one call; a feature that is on is
  never edited.
- Detach puts a machine back only where it still holds exactly what attach
  wrote, and writes back only a feature that was off. A record attach
  could not have written is not used. Without a record detach changes no
  Talos configuration.
- Detach works on any Talos version and reads its result back; the record
  and namespace go last, so a second run finishes.

## Consequences

- The configuration passes through `minosctl`'s memory on the owner's
  machine; `minosctl` links a YAML parser.
- Whoever may change ConfigMaps in `minosd-system` can steer detach; the dry
  run prints the record.

Later: detach acts on the record only where the owner's own copy agrees
([0036](0036-detach-needs-the-owners-record.md)).

Later: 2026-12-29, on Talos 1.15 attach does not switch Talos's feature on,
so nothing is recorded or put back
([0262](0262-attach-and-detach-write-the-agents-documents.md)).
