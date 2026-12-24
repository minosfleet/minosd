# 0240. A configuration starts in settings: an import, or a text with its Talos version

Date: 2026-12-23

## Context

A cluster's configuration in the hub has one form that says all of it: the
settings, a difference from Talos's defaults of a named version
([0207](0207-the-settings-form-end-to-end.md)). Two older forms are still
read, patches and the whole form. New ones kept appearing, because the
shortest ways to start made them: a create without a Talos version, a layer
where there is no configuration, an import with no form named, and the
proposal from the last report ([0102](0102-intent-import-proposal.md)).

## Decision

- Creating an intent without `contract` is refused (422), and the answer names
  the import. With it the intent is of the settings form and covers no machine
  yet ([0229](0229-settings-written-by-hand-cover-no-machine.md)).
- A layer added to a cluster with no intent is refused (409).
- An import with no form named is proposed and saved as settings where the read
  gives every machine's. Where it does not, it is of the whole form and
  `settings` says why. Either form can still be asked for by name.
- `GET .../intent/import-proposal` answers 409 `useConfigImport` always. The
  operation stays until the patches form goes.
- One start in patches is left: a description with `base: imported` pushed to
  a cluster that has no intent. It goes with that base.
- An intent of an older form stays as it is: read, edited, applied, reverted.
  An import converts it.
- In the console the empty page has one main action, the import, and a second
  one, a text by hand with its Talos version. Where imports are forbidden it
  names a description with `base: generated`: a text by hand would
  cover no machine for good. A configuration that covers no
  machine says so and leads to the read of all of them.

## Consequences

- A client that created intents of patches must send `contract` or import.
  The shape of the contract does not change, so the check for breaking changes
  does not show it; the upgrade notes do.
- A cluster whose agent may not read the configuration is managed through a
  description with `base: generated`, or not through the hub.
- Settings are edited on the Settings page only once a configuration exists.

Later: [0246](0246-settings-are-the-only-form.md).
