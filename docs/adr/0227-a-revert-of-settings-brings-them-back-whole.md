# 0227. A revert of settings brings the settings before back whole

Date: 2026-12-22

## Context

An apply of patches can be reverted ([0082](0082-revert-of-an-apply.md)).
The settings form ([0207](0207-the-settings-form-end-to-end.md)) could not:
its owner had to find the old text in the history and save it by hand.

## Decision

- For an intent of the settings form the revert saves the text and the
  layers of the version last applied before, with their targets, as a new
  version. It writes no removal and asks for no choice: a machine's
  configuration is Talos's base with the settings over it, so what no part
  says goes back to the base. A choice gets 422 `choiceNotAsked`.
- The new version keeps the current contract and covers the current
  machines. It is refused (409), on a dry run too, when the version before
  is of another form (`otherForm`), of another contract (`otherContract`),
  or did not cover each current machine (`otherMachines`): there the old
  settings would mean another configuration, or put a machine whose
  settings nobody read back to Talos's defaults.
- A layer that was for other machines before is refused
  (`targetChanged`), as for patches: the paths would not say who gets what.
- A dry run says per part what comes back (`restore`) and what is no longer
  set (`unset`).
- The whole form stays without a revert: it is on its way out.

## Consequences

- Nothing changes in a cluster until the new version is applied, with the
  same check, warnings and gates as any version.
- A change by hand made since is not brought back; the apply asks before it
  overwrites one.

Later (2026-12-23): the version before is also one saved from a config
import, whichever is later: the machines held it as they were read. The hub
marks it so at the save, unless an apply was at work since the read began,
and keeps the last two so marked beyond the bound of the history.
