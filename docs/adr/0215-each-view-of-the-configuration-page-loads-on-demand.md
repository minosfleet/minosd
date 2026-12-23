# 0215. Each view of the configuration page loads on demand

Date: 2026-12-21

## Context

The configuration page (0211) carried the code of all three views in one
screen chunk: 49.1 of the 50 kB a screen may load on demand. Differences
was next to grow, into a table that says why each machine differs, and
had no room.

The budget gate counted a part that imports from its screen's chunk
together with the screen's other parts, as if one address showed two
views. No address does.

## Decision

- The Settings view (the parts and their texts) and the Differences view
  (what reaches each machine, the version against the machines) are
  parts of the screen: chunks of their own under `src/screens/`, loaded
  when their view is shown. The first line, the bands and the version's
  panel stay in the screen.
- What both the screen and a part use moves out of the screen: `Part`
  and `declaredFor` to `lib/layers`, `isOff` to `lib/intent`, the Target
  cell to `ui/target`.
- The gate counts as a part of a part only what the part's own chunks
  load on demand.

## Consequences

- Measured on the build: the screen 44.8 kB, with Differences 48.4 kB,
  with Settings 48.0 kB. Each view has its own room.
- A view shows a moment after the page around it: its chunk is fetched
  on first use.
- A test that reads a view's text waits for it (`findBy`), as for any
  part.

Later: 2026-12-22: the machine's configuration is the third view in a
chunk of its own: 47.2, 48.4 and 46.9 kB.

Later (2026-12-23): the description's card is a part too, asked for only
where the cluster has a description: with Settings 45.8 kB, with the card
45.0; the two together, as a described cluster shows them, 49.7.
