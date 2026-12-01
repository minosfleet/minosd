# 0069. Panels grow with the page and close on a click outside

Date: 2026-11-27

Status: accepted.

## Context

The console's dialogs and side panels scrolled inside themselves: the
wizards' panels had the window's height and a body of their own that
scrolled, and on a user's page the Access panel was cut at 300 px, with
the form that gives access scrolling inside it. A page with two or three
scrolls in it hides what is cut off, and the wheel moves whichever box the
pointer is over.

A panel closed by its close button or by Esc only. A click beside it did
nothing, although nothing was lost by closing most of them.

## Decision

- One scroll per page. Dialogs and panels stand in the document, not in
  the window, and grow with what they hold; the page scrolls. A panel's
  head (with its close button) and foot (its buttons) stay in sight.
  Boxes that kept room for a list of unknown length keep it as a least
  height and grow past it.
- Exceptions, each with its reason in the browser test that enforces
  this: the page itself; the long lists, which keep at most 60 rows in
  the page, scroll in their own box with their header in sight and may
  be wider than the window when the viewer widens a column; the palette's
  results, a menu of a fixed height so that the field never moves.
- A click on the free part of the window closes a dialog or panel, as Esc
  does, unless closing would lose something: typed data not sent, an
  attach link nothing has fetched, a value shown once. The owner of the
  dialog says so, with the reason, in one property of the shared dialog.
  Then Esc and a click outside do nothing but show the reason at the
  dialog's foot, and only its close button (or its own buttons) closes it.

## Consequences

- A tall panel makes the page longer; the list behind it scrolls with the
  page while the panel is open.
- Typed data in a dialog is no longer dropped by Esc.
- The long lists still scroll in their own box: making them scroll with
  the page needs a header that stays in sight above a box that scrolls
  sideways, which the table does not have yet.
