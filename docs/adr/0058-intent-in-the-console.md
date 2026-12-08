# 0058. The console shows a cluster's intent as a fifth tab of the cluster

Date: 2026-11-25

## Context

[0057](0057-cluster-intent.md) gives a cluster an intent and per-machine
reports. The console must answer "which nodes differ, and on what path",
let the owner edit the patches, and keep one way to do each thing, stable
addresses and a word cap. Three layouts were mocked and counted: a tab with
a row per path, a summary panel with a dialog editor, and a matrix screen.

## Decision

- A fifth cluster tab, "Intent" (key 5), at `/clusters/<id>/intent`: one row
  per path with counts that match, differ, lack it, cannot take it, or were
  not compared. A row opens its differing nodes with their Talos versions
  and messages; rows with a differing node start open.
- Editing is a mode of that tab at `/clusters/<id>/intent/edit` (key e): a
  save carries If-Match, a refusal lists parts by line, path and reason;
  leaving unsaved text through the console asks first.
- A machine's page shows a short block of its own report.
- The cluster summary has one "Needs attention" item when a node differs or
  cannot take the intent.

## Consequences

- The facts live in one place with an address; the edit mode is the only way
  to change the patches.
- The tab reads up to 1,000 machine reports to name nodes; counts come from
  the hub.

Later (2026-11-26): applying lives in the same tab (fewest words, no second
place): the agent's mode, the cluster's `apply` setting and an Apply button
(key a) whose confirmation names the version and machine count; each request
has its own address with its machines, and Cancel is one click
([0067](0067-apply-requests.md)).
