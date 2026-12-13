# 0148. The console draws its own icons, the Minos set

Date: 2026-12-13

## Context

The console drew 41 icons copied from Lucide (ISC, some shapes from
Feather, MIT). Rounded line icons of one weight made the menu, the states
and the table rows look alike at 16 px. The project's author drew a set
for minosd, Minos, on the same 41 names: square ends and mitred corners,
some solid shapes, a distinct mark per screen, and a state read without
colour (an empty frame, a tick, a triangle, a solid shape with a cut-out
cross).

## Decision

- The console uses the Minos icons through the same `Icon` component and
  the same names; sizes and colour still come from the page's styles.
- Every path sets its own fill and stroke, so the `.i` class sets only the
  size and the colour.
- The sources are kept in `web/icons/`: one SVG per icon and
  `manifest.json`. `web/icons/build.py` (Python 3, standard library)
  writes `web/src/shell/icons.tsx`; that file is not edited by hand, and
  `web/scripts/icons.test.ts` fails when it differs from the sources.
- The set is the author's own work, given to the project under its
  licence, Apache-2.0. Nothing of Lucide remains, so its licence notice is
  removed.

## Consequences

- A new icon is drawn in `web/icons/svg/` by the set's rules (a 24-unit
  grid, straight segments, square ends) and the component rebuilt.
- No icon package and no third-party notice for icons.
