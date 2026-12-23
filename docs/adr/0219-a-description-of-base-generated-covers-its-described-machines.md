# 0219. A description of base generated covers its described machines

Date: 2026-12-21

## Context

A description of `base: generated` states the cluster as Talos's base
for its contract plus layers. The hub saved it in the patches form, over
each machine's live configuration, so the base was never part of it. The
settings form (0202, 0207) is that base plus settings, and its layers may
name machines by keys (0217). It covered the machines an import read; a
description has no read, only machines named by keys.

## Decision

- `base: generated` is saved in the settings form over its contract,
  with no text: the rendered layers, and the described machines as
  members (name, keys, role). `base: imported` stays the patches form.
- Such an intent covers the machines the agent matched its members to,
  read when asked. A member matching none, several, the other role, or
  not read yet covers none.
- The agent says in its Hello that it matches members. Only such an
  agent gets an intent with members.
- An apply reaches only machines a matched member holds: the hub offers
  a request only then, and the agent matches again at the start and
  before each machine, refusing one no member holds. An unread key holds
  nothing.
- A push of `base: generated` is refused (409, `settings-not-built`)
  while the last agent session did not say it builds the settings form
  and matches members. A cluster with no session yet takes it.
- Deleting the description keeps the intent over the machines matched
  then.
- An apply of the settings form refuses a machine whose Talos line is
  older than the contract, or not read.
- A thousand members take 196 kB of the 260 kB the agent reads at once.

## Consequences

- The same files mean something else after this release: the first
  apply returns what the description does not state to Talos's
  defaults. The apply names them (`returnsToDefault`) and waits for a
  person's acknowledgement.
- An undescribed machine added by hand is left alone.
- Coverage changes without a new version, as matches change.

Later: 2026-12-22: the push refuses a layer settings cannot hold. Fields
the agent may not name refuse applies. Reads name `unmatched` machines.

Later: 2026-12-23: layers take settings' tags ([0237](0237-a-generated-base-takes-the-settings-tags.md)).
