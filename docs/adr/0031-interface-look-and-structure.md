# 0031. The interface's look and structure: a dense console in the "slate" style

Date: 2026-11-22

## Context

The interface is a client-only React application under a budget
([0008](0008-web-interface.md)). Three structures and three visual
directions were drawn as mock-ups and scored by an operator of fifty
clusters, a performance reviewer and a keyboard and accessibility
reviewer. The contract pages lists from the server, up to 200 items.

## Decision

- A dense operator console: sections in a side bar, search opening a
  command palette, stable addresses for every screen.
- The overview puts every problem first, each with one sentence, its next
  step and the `talosctl`/`kubectl` commands that check it without minosd.
- One table for every long list: server-side pages, sort and filter;
  at most 60 rows in the page; fixed row height, so nothing moves; filter
  and sort kept in the address.
- A keyed digest is never shown as a value.
- Keys: `/`, `g` + letter, `j`/`k`, `Enter`, `?`, `Ctrl K`, `Esc`.
- One event stream per tab; nothing polls.
- The "slate" look: cool neutrals, hairlines, one blue accent, system
  fonts, light or dark from the system; colour never the only signal;
  Lucide icons copied as used.
- A content security policy of the own origin only, no inline script, no
  fonts or frames; the smoke test fails on a violation.

## Consequences

- What the contract lacks shows in the interface (counts from the first
  page, no total, no severity sort); each is a contract change.
- Issued secrets are shown once; detach is a dry run with the commands.

Later: the Differences screens removed
([0051](0051-no-comparison-of-machines-of-a-role.md)); the logo replaced
(2026-11-25); the look and frame superseded by
[0088](0088-console-admin-look.md), the table, keys, stream and policy
standing; the budget blocking (2026-12-01); the icons are the project's
own ([0148](0148-the-minos-icons.md)).
