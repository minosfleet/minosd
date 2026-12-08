# 0069. Panels grow with the page and close on a click outside

Date: 2026-11-27

## Context

The console's dialogs and panels scrolled inside themselves: wizard panels
had the window's height and their own scrolling body, and a user's Access
panel was cut at 300 px with its form scrolling inside. Several scrolls in
one page hide what is cut off, and the wheel moves whichever box is under
the pointer. A panel closed only by its button or Esc.

## Decision

- One scroll per page: dialogs and panels stand in the document and grow
  with their content; their head and foot stay in sight.
- Exceptions, each with its reason in the browser test that enforces this:
  the long lists (at most 60 rows, their own box, header in sight) and the
  palette's fixed-height results.
- A click outside closes a dialog as Esc does, unless closing would lose
  something (unsent typed data, an unfetched attach link, a value shown
  once). The dialog says so in one property; then Esc and an outside click
  only show the reason, and its own buttons close it.

## Consequences

- A tall panel makes the page longer.
- Typed data is no longer dropped by Esc.
- Long lists still scroll in their own box until the table has a sticky
  header over a sideways-scrolling body.
