# 0246. Settings are the only form of a configuration

Date: 2026-12-24

## Context

Settings, a difference from what Talos generates for a named version, are
the form every start makes ([0240](0240-a-configuration-starts-in-settings.md)).
Two older forms were still edited, compared, applied and reverted: patches
over each machine's own configuration, and the whole configuration. Each was
one more path through the API, the hub, the agent and the console, with
faults of its own. Nothing needs them any more: an import that gives no
settings says why, by the field, and a description converts with one command
([0238](0238-an-old-description-is-converted-from-a-read-of-its-machines.md)).

## Decision

- The API has no `form`. The operations only the old forms had leave: the
  proposal from the last report, the preview of a whole configuration, the
  differences of a read, and taking one value of a read. The break of an
  alpha API is accepted once and listed.
- An intent saved in an old form keeps its row and says
  `oldForm`. It can be read and deleted. No agent is given it, nothing is
  compared or applied, and other writes answer 409. A saved import or a
  pushed description replaces it.
- A description over `base: imported` is refused with the command that
  converts it. One the hub keeps can still be pulled.
- An import that gives no settings saves nothing and names what stands in
  the way on each machine.
- The agent takes settings only.
- The contract is a field of a replace: another one makes a new version with
  the same layers, checked over the new defaults. No machine changes before
  an apply, and the comparison names what would go back to a default.
- Formatting keeps the tags of settings where they stand. A comment right
  after a tag is refused, since the parser gives it to the next field, and a
  rewrite moves no field with a tag on, over or in it.

## Consequences

- The hub is upgraded before its agents, as always; an agent of the release
  before works with it.
- An owner with an old form sees it read-only, with two ways on: convert it
  by an import, or delete it. The cluster is not touched.
