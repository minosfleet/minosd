# 0058. The console shows a cluster's intent as a fifth tab of the cluster

Date: 2026-11-25

Status: accepted. Refines [ADR-0031](0031-interface-look-and-structure.md)
and [ADR-0057](0057-cluster-intent.md).

## Context

[ADR-0057](0057-cluster-intent.md) gives a cluster an intent and the agent's
report of how each machine stands against it. The console has to answer
"which nodes differ, and on what path", let the owner edit the patches, and
stay inside the interface's budget: one way to do each thing, a stable
address for every screen, a word cap per screen. Three layouts were mocked
and counted: a tab of the cluster with one row per path; a panel on the
cluster's summary with a column in its machines list and a dialog editor;
and a screen of its own with a matrix of nodes and paths.

## Decision

- A fifth tab of a cluster, "Intent" (key 5; the keys of the other tabs do
  not move), at `/clusters/<id>/intent`: one row per path the intent names,
  with the hub's counts of machines that match, differ, lack it, cannot take
  it, and were not compared. A row opens the nodes that differ, lack it or
  cannot take it (not the ones that match), with their Talos versions and
  the agent's validation message; rows where a node differs are open from
  the start.
- The patches are edited in an edit mode of that tab, with its own address
  (`/clusters/<id>/intent/edit`, key e): a save carries the version it was
  read at (If-Match), and a refused save lists the refused parts by line,
  path and reason, and nothing else of the answer. Leaving with unsaved text
  through the console (a link, a key, the palette, Esc) asks first; the
  browser's Back and Forward do not. A cluster without an intent shows that nothing is declared and
  nothing is compared.
- A machine's page has a short block of its own report: a line per state
  with its count and paths, and the validation message of an invalid one.
- A cluster's summary has one item in "Needs attention" when a node differs
  or cannot take the intent, linking to the tab; no panel of counts.
- What happens when a node differs ("report") is shown as a fact, not a
  control, until the agent can do anything else.

## Consequences

- The facts live in one place with an address; the machine page and the
  summary only point to them, and the edit mode is the only way to change
  the patches.
- The tab reads every machine's report (at most 1,000) to name the nodes of
  a row; the counts per path come from the hub and cover every machine.
- A cluster without an intent costs one read of its paths, not a 404: an
  intent names at least one path.

Later (2026-11-26): applying the intent lives in the same tab, as three
layouts were mocked and counted (the tab, a sixth Apply tab with a dialog,
a right-side panel) and the tab said the fewest words with no second place
to do it. The Declared panel gains the agent's mode, the cluster's setting
`apply` (written with the cluster's replace) and the Apply button (key a);
the confirmation opens at the top of the tab and its button names the
version and the machine count, with no name to type: every machine is under
Talos's try and is taken back if it fails its checks ([ADR-0067](0067-apply-requests.md)).
A request has its own address (`/clusters/<id>/intent/requests/<request>`)
with its machines as the agent reports them, read again on each event of
the stream; Cancel is one click. The newest requests are listed on the tab
and at `/clusters/<id>/intent/requests`, filtered by state on the server.
"What happens when a node differs" is no longer a row: the setting is.
