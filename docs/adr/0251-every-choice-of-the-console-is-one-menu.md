# 0251. Every choice of the console is one menu

Date: 2026-12-24

## Context

Eleven places of the console let a person take one value of a list, with the
browser's `<select>`. Its open list is drawn by the operating system: it does
not follow the console's theme, has no room for a line that says what a role
may do, and has no search among two hundred machines.

## Decision

- One component, `web/src/ui/Choice.tsx`, is the menu of every such choice: a
  value, an optional line under it, optional headings, and a search field when
  the list is longer than nine.
- It is written on two things the browser has: the select-only combobox of the
  ARIA Authoring Practices for the keyboard and the screen reader, and the
  popover for the list. A popover is drawn above everything, an open modal
  `<dialog>` included, and closes by Esc and by a click beside it.
- A list draws at most 100 options and says how many more the search finds.
- A bare `<select>` in the console's source fails the lint.

## Rejected

- The Select of `react-aria-components`, which is in the console for its other
  parts: it draws its list in the page's body, where a modal `<dialog>` of the
  browser, which the console's dialogs and panels are, leaves it covered and
  not usable. The setting that moves it is marked unstable.
- The browser's own customizable select: not on by default in every browser we
  support, and no search field may stand in it.

## Consequences

- The keyboard, the focus and the search are ours to test: unit tests for the
  keys, browser tests for the focus, the window's edges and accessibility.
- On a phone the list is the console's, not the system's wheel.
