# 0219. A description of base generated covers its described machines

Date: 2026-12-21

## Context

A cluster description of `base: generated` states the cluster as Talos's
base for its contract plus the description's layers. The hub saved it in
the patches form, over each machine's live configuration, so the base was
never part of it. The settings form (0202, 0207) is that base plus settings,
and its layers may name machines by keys (0217). An intent of the
settings form covers a list of machines that an import read; a
description has no read, only machines named by keys.

## Decision

- A description of `base: generated` is saved as an intent of the
  settings form over its contract, with no text of its own: the rendered
  layers, and the described machines as members (each by its name, keys
  and role, no text). `base: imported` stays the patches form.
- The machines such an intent covers are the ones the agent matched its
  members to, read when asked, not a stored list. A member whose keys
  match no machine, several, a machine of the other role, or are not
  read yet, covers none. An import's intent still covers the list it
  read.
- The agent says in its Hello that it matches members, and says what
  each matches with the layers' outcomes. The hub gives an intent with
  members to that agent only.
- An apply reaches only machines a matched member holds: the hub offers
  a request only while every chosen machine is one, and the agent matches
  the members again at the start and right before each machine's change,
  refusing a machine no member holds now. A key it cannot read holds
  nothing.
- A push of `base: generated` is refused (409, `settings-not-built`)
  while the cluster's last agent session did not say it builds the
  settings form and matches members. A cluster that never had a session
  takes it.
- Deleting the description keeps the intent, covering the machines
  matched at that moment; none, when nothing was matched.
- An apply of the settings form is refused for a chosen machine whose
  Talos line is older than the contract, or not read yet.
- A thousand members take 196 kB of the 260 kB the agent reads of an
  intent at once; a description whose layers and machines take more is
  refused with the existing 409.

## Consequences

- The same files mean something else after this release: the base is
  Talos's, so the first apply returns what the description does not state
  to Talos's defaults. The apply names those paths (`returnsToDefault`)
  and waits for a person to acknowledge them.
- A machine added by hand and not described is not covered: an apply
  leaves it alone.
- The covered machines of such an intent change without a new version, as
  matches change.
