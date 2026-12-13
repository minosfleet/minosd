# 0088. The console takes the look and frame of an admin console: a dark top bar with the scope, a left navigation that becomes a cluster's tree, and page headers

Date: 2026-12-01

## Context

The console of [0031](0031-interface-look-and-structure.md) was read by
operators as a template without a face: no hierarchy between frame and page,
the same weight everywhere, too many words. Of several mock-up directions
the one kept is the frame of large cluster consoles operators know: a dark
top bar, a light navigation that becomes the tree of the object it is in, a
page header, and cards, tables and alerts in the page.

## Decision

- A dark top bar: the logo, the scope (fleet or a cluster, switched through
  the clusters search), the command palette field, the event stream's
  state, keys, theme, and who is signed in with every grant and sign-out.
- A left navigation: on the fleet Overview, Clusters, Machines, Changes,
  Access, Settings; inside a cluster its tree (a card with name, health,
  mode and machines, then its pages in order). The cluster's tab bar is
  gone; digits and `[`/`]` move through the tree.
- A page header on every page: crumbs, title with its state as icon and
  word, one line of facts, actions on the right. Nothing in it moves when
  data arrives. No status bar.
- The look: grey page, white cards with tinted headers, one blue for links,
  running work and the primary action; green, amber, red for state, never
  colour alone. Light and dark both first-class. System fonts; Lucide icons
  copied unchanged.

## Consequences

- Every screen sits in the new frame; earlier colour tokens stay as aliases.
- Text colours were darkened where they fell below WCAG 2.2 AA contrast.

Later: [0148](0148-the-minos-icons.md): the Lucide icons replaced by the
project's own Minos set.
