# 0248. Out of sync is said where people look

Date: 2026-12-24

## Context

The hub knew when a machine's configuration was changed outside minosd and
when the description asked for a newer Kubernetes. It said so only on the
cluster's configuration page. The list of clusters, the alerts and the bell
were silent, or said only that the description asks for an upgrade, without
which or from what.

## Decision

- A cluster's read says who leads it (`leadBy`), the upgrades its
  description asks for (`observed.requestedUpgrades`), the version its
  machines were compared with and how many of them were changed outside
  minosd (`observed.intent.changedOnMachine`). A request stops being named
  while an upgrade to that version runs.
- Two states, never one: "out of sync" is a change made outside minosd and
  is a warning; "version N not applied" is the owner's own next step and is
  a notice.
- The bell rings `outOfSync` when a cluster goes from in sync to changed
  outside, at most once an hour, and never while an apply is open; and
  `versionWaits` once for a version saved by an external writer. A version
  saved in the hub rings nothing: who saved it knows.
- `upgradeWaits` names the kind and both versions, and rings once for them,
  not once for every push that repeats them.

## Rejected

- A state table of its own for sync: the machines' reports already hold it,
  and a second copy could disagree.
- Correcting the difference at once: the owner's setting decides that, and
  the default only reports.

## Consequences

- A cluster whose agent may not import the configuration only counts the
  fields it does not know; such a change reads as "version N not applied".
- An older hub sends none of the new fields; the console then shows nothing
  beneath the state.
