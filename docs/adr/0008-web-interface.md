# 0008. The web interface: a client-only React single-page application with a measured budget

Date: 2026-11-20

## Context

The interface must be very fast, logical, minimal and functional, and can
do nothing the API cannot ([0005](0005-api-first.md)). Compared in November
2026 on adoption, maintainers, advisories, size and library fit, React led
every confirmed measure and was the only candidate with two proven libraries
for each of eleven needs; its price is weight (about 80 kB compressed for
runtime, router and table). Svelte lacked a proven router and a broad
maintainer base; Preact had one maintainer.

## Decision

- A single-page application over the public API, built into the hub, with
  a client typed from the OpenAPI document.
- React 19, client only: no server components, server rendering or
  meta-framework. Vite, react-router, TanStack Query and Virtual,
  react-aria-components, an orval-generated client, plain CSS; each library
  behind a module of our own and recorded before it is added.
- "Fast" is a number that turns the build red, measured on the production
  build with the processor slowed four times: script and style sizes,
  moving between screens, reaction to input, no layout shift, 1,000 rows.
- No web fonts, no third-party request, no analytics. Lists are filtered,
  sorted and paged by the server; one live stream per tab; every screen has
  a stable address and works from the keyboard. No workload dashboard.

## Consequences

- An npm tool chain under the same pinning rules. Vue 3 is the fallback if
  the budget cannot be held.

Later: server rendering weighed again and set aside (2026-11-21); look in
[0031](0031-interface-look-and-structure.md); served from the binary,
[0034](0034-interface-in-the-binary.md); the budget calibrated and blocking
on 2026-12-01 (shell 140 kB, screen 50 kB, direct link 190 kB, styles
20 kB, 2 s on 9 Mbit/s); the YAML editor's own 150 kB for the two
screens that edit a text, and 6.5 s on 1 Mbit/s for a direct link to
them ([0170](0170-the-yaml-editor-is-codemirror.md)). The processor slowdown is calibrated to a reference machine
([0218](0218-the-timing-gate-calibrates-its-processor-slowdown.md)).
