# 0009. The first release only observes

Date: 2026-11-20

## Context

Small and finished beats large and half-done. Observing a fleet is useful
on its own, proves attach and detach on real clusters, and changes nothing
in them, so it carries the least risk for the first users.

## Decision

The first release attaches existing Talos clusters and shows them in one
place, changing nothing in them: attach and detach, an inventory of the
fleet, versions, health and differences.

Not in it: delivering or applying configuration, upgrades, creating
clusters, SideroLink, a Terraform provider, workload dashboards. Management
follows in the next release; creating clusters and SideroLink after that.

## Consequences

- The release's README says plainly what it does not do.
- Showing configuration differences needs the full machine configuration,
  which only `os:admin` can read ([0012](0012-agent-holds-os-admin.md)).

Later: the agent of the first release cannot receive a command
([0017](0017-agent-link.md)); the comparison of a role's machines with each
other was built and removed
([0051](0051-no-comparison-of-machines-of-a-role.md)).

Later: management was built in the releases after it, from [0066](0066-agent-apply-engine.md) on.
