# 0009. The first release only observes

Date: 2026-11-20

## Context

Small and finished beats large and half-done. Observing a fleet is useful
on its own, proves attach and detach on real clusters, and changes nothing
in them, so it carries the least risk for the first users.

## Decision

The first release attaches existing Talos clusters and shows them in one
place, changing nothing in them:
- attach and detach;
- an inventory of the fleet;
- versions;
- health;
- differences.

Not in the first release: delivering or applying configuration, upgrades,
creating clusters, SideroLink, a Terraform provider, workload dashboards.
Management follows in the next release; creating clusters and SideroLink
after that.

## Consequences

- The README of the release is to say plainly what it does not do.
- Decided, not built yet.

Later: the plan of the first release (2026-11-21) names version skew,
changes over time, and sign-in, roles and an audit log as part of it.
Showing configuration differences needs the full machine configuration,
which only `os:admin` can read ([ADR-0012](0012-agent-holds-os-admin.md)).
Decided later: the agent of the first release has no way to
receive a command ([ADR-0017](0017-agent-link.md)).

Later (2026-11-24): the comparison of the machines of a role with each
other was built and removed; the first release shows no configuration
differences unless the comparison with the owner's intent is built in time
([ADR-0051](0051-no-comparison-of-machines-of-a-role.md)).
