# 0031. The interface's look and structure: a dense console in the "slate" style

Date: 2026-11-22

Status: accepted.

## Context

The web interface is a client-only React application over the public API,
held to a measured budget ([ADR-0008](0008-web-interface.md)). Its first
screens show a fleet of attached clusters: what is wrong, where, and what
to do about it. Three structures of the first screens (a dense console, a
calm overview, a list with a detail pane) and then three visual directions
were drawn as static mock-ups and scored by separate reviewers: an operator
of some fifty clusters, front-end performance against the budget, and
keyboard use and accessibility.

The contract ([ADR-0005](0005-api-first.md)) lists, sorts and filters on
the server, by cursor pages of up to 200 items. It has no fleet summary,
no total count in a list, no sort by severity and no search by part of a
name.

## Decision

**Structure: a dense operator console.**

- A side bar with the sections (Fleet: Overview, Clusters, Machines,
  Differences, Changes; Hub: Attach and agents, Access and audit,
  Settings), a top bar whose search opens the command palette, and a status
  bar with the keys.
- Every screen has a stable address. A screen not built yet keeps its
  address and says so.
- The overview puts every problem across the fleet on the first screen,
  most severe first. Each kind of problem has one plain sentence, its next
  step, and the `talosctl` and `kubectl` commands that check the same thing
  without minosd. A row of number tiles is the only decoration.
- Every long list is one table component: rows come from the server a page
  at a time as the viewer scrolls; sorting and filtering are request
  parameters, never done in the page; at most 60 rows are in the page; rows
  are 32 px and the table has a fixed height, so nothing moves when data
  arrives. The filter and the sort are kept in the address. The clusters
  list has a single "Attention" column.
- Values of configuration fields are shown only when the agent sent them in
  clear; a keyed digest is marked as one and is never shown as a value.
- Keys: `/` filters, `g` then a letter jumps to a section, `j` and `k` (or
  the arrows) move through rows, `Enter` opens, `?` lists the keys, `Ctrl K`
  (or `:`) opens search and commands, `Esc` leaves a field or closes.
- One event stream per tab marks what it changed as stale; nothing polls.

**Look: "slate".** Cool neutral surfaces, 1 px hairlines in place of
shadows, one electric-blue accent, and a gradient only on the brand mark
and the number tiles. System fonts only. Light or dark follows the system;
the viewer can override it, and the choice is kept in that browser. Colour
is never the only signal: status marks differ in shape and carry a word.
Icons are Lucide's (ISC licence), copied unchanged, only those in use.

**The policy it works under.** Scripts, styles, images and requests of its
own origin only; no inline script; no fonts; no frames. One inline style
element is allowed by its hash, because the accessibility library adds it
while a dialog is open. The smoke test serves the interface under this
policy and fails on any violation.

Condition wording on a cluster's health: "Failing", "Not met" and
"Holds".

## Consequences

- What the contract lacks shows in the interface. The overview counts from
  the first page of clusters (up to 200) and says so when there are more; a
  list shows how many rows are loaded, not a total; the clusters list cannot
  put problems first, so a quick filter does it; the palette finds a cluster
  by its whole name only. Each is a change of the contract, not of the page.
- The sizes measured by `make web-budget` on 2026-11-22 (gzip): the shared
  shell 93.8 kB of 110, the clusters screen 18.8 kB of 30, a direct link at
  most 112.6 kB of 140, styles 4.7 kB of 12. The command palette, which
  carries the accessible combobox and dialog of react-aria-components, is
  51.5 kB on its own: it is loaded on demand and fetched when the browser is
  idle. Every build changes them; `make web-budget` prints the current ones.
- The budget runs in report-only mode until it is calibrated; timings
  (navigation, keystrokes, slow links) are not measured yet.
- The interface is not yet built into the binary.

Later (2026-11-22): the other screens are built on the same contract and
the same table, with these choices:

- A keyed digest is never shown, not even in part: a value the agent sent
  as a digest reads "differs" in the matrix and "stays in cluster" in a
  change. Two equal digests of one cluster still put machines in one
  group, so the matrix loses nothing by it.
- The matrix letters each path's groups by size (A holds the most
  machines), puts the machines that differ first across the top, and keeps
  at most 60 machines across, as for rows.
- A cluster's tabs are screens of their own over one frame, each loaded on
  demand and measured by the budget on its own; the digits and `[` `]`
  switch between them, as between the tabs of access and audit.
- A timeline marks where its record ends: since an agent stopped
  reporting, and before it first did. Gaps in between are not in the
  contract and are not drawn.
- A secret the hub issues (a join token, a hub token) is shown once in a
  dialog, from a create called outside the query cache, and kept nowhere
  else. Users and role bindings are read, not changed, in the interface;
  hub tokens are issued for the whole fleet and revoked there.
- Detach in the interface is a dry run that names what goes and what Talos
  keeps, with the commands that do it without minosd. Removing a cluster
  from the hub needs its name typed again.

Later (2026-11-22): the policy allows two inline style elements of
react-aria by their hashes, not one, and the one this page names is the
wrong one. The element allowed from the start is added by its press
handling wherever a pressable element is shown; the dialog's element is
added only on iPhone and iPad WebKit, which the smoke test does not run.
Both, and `worker-src 'none'`, are in
[ADR-0034](0034-interface-in-the-binary.md) and the hub's documentation.

## Correction, 2026-11-22

The brand mark has no gradient. The side bar draws the mark of
`docs/brand/` in one colour, the text colour of the theme, as the brand
rules ask. "A gradient only on the brand mark and the number tiles" above
no longer includes the brand mark. The favicon is the small mark of
`docs/brand/`, as two files of the hub, one in the text colour of each
theme, chosen by the system's colour scheme; neither has a style or a
reference, so the hub's content security policy needs no exception for
it.

Later (2026-11-24): the Differences screen, its matrix, the cluster's
Differences tab, the machine's panel and filter and the overview's tile were
removed with the comparison of the machines of a role ([ADR-0051](0051-no-comparison-of-machines-of-a-role.md)).
A digest still reads "stays in cluster" in a change.

Later (2026-11-25): the logo of `docs/brand/` was replaced by the crab mark
with the word. The side bar and the sign-in card draw the whole logo, the
mark with the word, in the text colour of the theme; the favicon is the new
small mark, still as two files of the hub with no style and no reference.

Later (2026-12-01): the look and the frame of this page are superseded by
[ADR-0088](0088-console-admin-look.md): a dark top bar with the scope and
who is signed in, a left navigation that becomes a cluster's tree in place
of its tabs, a page header on every page, no status bar, and the "Admin"
colours. The table, the keys, the event stream, the rules for values and
the policy stand.

Later (2026-12-01): the budget is calibrated and blocking; the numbers are
in ADR-0008's Later line of that date.
