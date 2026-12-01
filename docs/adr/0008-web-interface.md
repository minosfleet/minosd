# 0008. The web interface: a client-only React single-page application with a measured budget

Date: 2026-11-20

## Context

The interface must be very fast, logical, minimal and functional, and it can
do nothing the API cannot ([ADR-0005](0005-api-first.md)). Its code will be
written and kept by a small team, so the framework must be proven, widely
known and well supplied with libraries.

Candidates were compared on adoption, maintainers, advisories, size and
speed, and the fit of their libraries (figures as of November 2026):
- React had about ten times the weekly installs of the next candidate; it
  ran on 15.3 % of crawled sites against 7.1 % for Vue, and in 13 of 24
  comparable open infrastructure interfaces.
- It had 99 commit authors in a year, with the most active at 19.6 %, and
  no advisory on `react` or `react-dom` since 2024 (the server-component
  advisories do not apply to a client-only application). It moved under a
  foundation in February 2026.
- It was the only candidate where each of the eleven needs of this
  interface had two independent proven libraries.
- Its price is weight: runtime, router and table measured about 80 kB
  compressed, against about 33 kB for Vue and 16 kB for Svelte, in test
  builds. A test application met the navigation limit: 134 ms at the median
  and 160 ms at worst, with 1,000 rows rendered.
- Svelte was the fastest, but had no proven stand-alone router, key
  libraries each carried by one person, and a developer pool five times
  smaller.
  Preact had one maintainer and covered 3 of the 11 needs.

## Decision

- **A single-page application over the public API**, built into the
  `minosd` binary, with a client typed from the OpenAPI document.
- **React 19, client only:** no server components, no server rendering, no
  meta-framework. A check is to refuse server-side React packages.
- **Companion libraries**, each behind a small module of our own so that it
  can be replaced: Vite; react-router in its declarative mode; TanStack
  Query for server data, no separate state store; a client, query hooks and
  validation schemas generated from the OpenAPI document by orval; the
  browser's EventSource for live updates; TanStack Virtual (for every long
  list) and TanStack Table; react-aria-components for accessible primitives
  and keyboard navigation; react-hook-form; the `diff` package with our own
  rendering; plain CSS with custom properties; Vitest, Testing Library,
  Playwright and axe. Each is recorded with its licence and health before
  it is added.
- **"Fast" is a number that turns the build red**, measured on the
  production build in a headless browser with the processor slowed four
  times:
  - scripts needed to show any screen from a direct link: at most 140 kB
    gzip, the shared shell at most 110 kB of that, each screen loaded on
    demand at most 30 kB; styles at most 12 kB on first load;
  - moving between screens: 150 ms at the median, never 200 ms;
  - a reaction to a keystroke, sort, selection or burst of live updates:
    50 ms at the median, never above 100 ms;
  - nothing on the page shifts when data arrives;
  - a list of 1,000 machines keeps at most 60 rows in the page, scrolls
    without a task longer than 50 ms, and filters within 50 ms;
  - on a 400 kbit/s link the shell shows within 2 s and the list is usable
    within 4 s; a repeat visit is usable within 1 s.
- **No web fonts, no third-party request, no analytics, ever.**
- Lists are filtered, sorted and paged by the server; one live stream per
  tab. Every screen has a stable address and works from the keyboard; one
  way to do each thing.
- minosd shows machines, clusters, versions, health, differences, upgrades
  and access. It does not grow a Kubernetes workload dashboard: it links to
  Headlamp or k9s.
- New screens start as mock-ups in several variants; code follows the
  choice.

## Consequences

- The project takes on an npm tool chain, held to the same rules as the
  rest: every dependency pinned and recorded, versions at least two weeks
  old, install scripts off, the lockfile committed, nothing fetched at
  release time.
- The budget is provisional: it runs in report-only mode for two weeks on
  the first real skeleton, then becomes blocking.
- Vue 3 is the fallback if the first real skeleton cannot be held under the
  size cap or the navigation limit on CI hardware, or if a React major makes
  client-only rendering second-class.
- Decided, not built yet: there is no interface and no budget check yet.

Later (2026-11-21): a server-rendered interface with about 17 kB of script
and no npm was considered again and set aside. Every fleet or
infrastructure console found among comparable projects is a single-page
application, mostly React and often embedded in a Go binary;
server-rendered templates appeared only in two code forges, which add Vue
for their interactive parts; and the costly framework migrations seen in
the category all ended on React. The decision stands. What is taken from
server-rendered practice is the discipline: no component kit, few
dependencies, the budget as a red check, real-browser tests.

Later (2026-11-22): the first skeleton is built in `web/`, with the budget
measured in report-only mode, and its look and structure are recorded in
[ADR-0031](0031-interface-look-and-structure.md). The command palette uses
react-aria-components; TanStack Table, react-hook-form and the `diff`
package are not added until a screen needs them.

Later (2026-11-22): the interface is built into the hub binary and served
from the API's origin, under the headers recorded in
[ADR-0034](0034-interface-in-the-binary.md).

Later (2026-12-01): the budget is calibrated on the built console and is
blocking. Measured on the production build with the processor slowed four
times: every size was at its limit, moving between screens took 33-59 ms
at the median and 119 ms at worst, and the 400 kbit/s line could not hold
by arithmetic (the 110 kB shell alone takes 2.2 s at 50 kB/s); at 9 Mbit/s
the time was round trips and script work, not bytes. Comparable consoles
ship 0.36 to 2.6 MB of script on first load, and none found limits each
screen. The numbers are now: the shared shell at most 140 kB gzip, each
screen loaded on demand at most 50 kB, a direct link at most 190 kB,
styles at most 20 kB on first load; a screen from a direct link usable
within 2 s on a 9 Mbit/s link with 100 ms round trips and within 4 s on
1 Mbit/s with 150 ms, a repeat visit within 1.5 s on the first; moving
between screens and the reaction to input unchanged. `make web-budget`
fails over a size limit; `make web-timing` runs the times alone, on one
worker, and fails over one twice in a row. The reaction to a drag is still
reported only, as in its test.
