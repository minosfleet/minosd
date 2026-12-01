# 0088. The console takes the look and frame of an admin console: a dark top bar with the scope, a left navigation that becomes a cluster's tree, and page headers

Date: 2026-12-01

Status: accepted. Supersedes the look and the frame of
[ADR-0031](0031-interface-look-and-structure.md); its table, keys, stream,
values and policy stand.

## Context

The console of ADR-0031 (a side bar of sections, a top bar with the
search, a status bar with the keys, tabs inside a cluster, the "slate"
colours) was read by operators as a template without a face: no hierarchy
between the frame and the page, the same weight everywhere, too many
words. Several further directions were drawn as static mock-ups over the
same fleet. The one kept is the frame of the large cluster consoles that
operators already know: a dark bar across the top, a light navigation on
the left that becomes the tree of the object it is in, a page header with
where the page is, its title and state and its actions, and cards,
tables, details and alerts in the page.

What the mock-ups also draw that the contract does not give (a bell of
notifications, one search over clusters, machines, paths and people, the
running operations of the whole fleet, the effect of a change per path)
is not built: the console still calls only what is in the OpenAPI
document.

## Decision

**The frame.**

- A dark top bar across the page: the logo of `docs/brand/` in the bar's
  text colour; the scope ("All clusters", or "Cluster" and its name),
  whose menu switches to the fleet or to a cluster found by any part of
  its name through the clusters list's search; the field that opens the
  command palette; the state of the event stream; the keys; the theme;
  who is signed in with the first role and scope, whose menu holds every
  grant, the end of the session and the sign-out.
- A left navigation. On the fleet: Overview, Clusters, Machines, Changes,
  Access, Settings. Inside a cluster, and on a machine's pages, the
  cluster's tree takes its place: the way back to all clusters, a card
  with the cluster's name, health as an icon and a word, mode and
  machines, then its pages in order: Overview, Machines (ready of all),
  Configuration, Apply requests (only where the agent manages), Activity
  with Changes under it, Settings, Access, Attachment. The cluster's tab
  bar is gone; the digits open the tree's pages in its order, `[` and `]`
  the previous and the next.
- A page header on every page: crumbs, the title with its state as an
  icon and a word, one line of facts, actions on the right (primary blue,
  dangerous with a red outline). Nothing in it moves when data arrives.
- No status bar: who is signed in moved to the top bar, the keys are in
  the keys dialog.

**The look.** A grey page, white surfaces with a soft border and shadow,
card headers on a tinted ground, a light navigation and a dark top bar.
One blue for links, for what runs and for the primary action; green,
amber and red for state, never colour alone. Light and dark are both
first-class; the system's choice is followed unless the viewer overrides
it, kept in that browser. Monospace for addresses, versions, paths,
commands and times. System fonts only; icons are Lucide's, copied
unchanged, only those in use.

**Shared parts** (`web/src/ui/page.tsx` and `parts.tsx`): the page header, a state badge,
a card with a tinted header, label-value details in one or two columns,
an alert band with its button, the ⋮ menu of a row, and the table
toolbar's styles. Menus are popovers in the browser's top layer; the
accessible dialog and palette stay as they were.

## Consequences

- Every screen sits in the new frame and takes the new colours through
  the names of the earlier tokens, kept as aliases; their bodies are
  redrawn screen by screen on these parts.
- The digits of a cluster's pages follow the tree: on a cluster whose
  agent observes, Attachment is 8, on one that manages 9.
- The shell grows by the tree and the menus; the scope's list is loaded
  when its menu first opens. The sizes measured by `make web-budget` are
  in the pull request that built this frame; every build changes them.
- Text colours of the reference were darkened where they fell below the
  contrast of WCAG 2.2 AA on the page's grey (the third text colour, green
  and amber in the light theme), and the primary button of the dark theme
  takes a deeper blue so that its white label keeps its contrast.
