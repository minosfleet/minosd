# 0007. Apache License 2.0, open for good

Date: 2026-11-20

## Context

minosd is meant to be free for production at any size, self-hosted and
offline included. As of November 2026 Sidero Omni is under BSL 1.1 with a
grant for non-production and home-lab use only. minosd links the MPL-2.0
Talos libraries.

## Decision

- Apache-2.0, for every stable release.
- No contributor agreement that would allow relicensing.

## Consequences

- Companies can self-host minosd at any size without a separate licence,
  and a hosted clone needs no permission; accepted.
- Linking the MPL-2.0 Talos libraries is compatible. Linking AGPL code into
  the binary is not: AGPL projects are interoperated with, never embedded.
