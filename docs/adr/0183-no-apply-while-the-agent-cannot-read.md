# 0183. No apply while the agent cannot read its cluster

Date: 2026-12-18

## Context

An agent that is connected and cannot read its cluster (ADR 0182) can
neither compare a version nor apply one: every machine of a request
would fail. The console still offered Apply; on the whole form the hub
refused the request as not compared, and the dialog previewed from an
older read, so the owner met a refusal with no reason and no next step.

## Decision

- Creating an apply request is refused (409) while the cluster's read
  failure is current, as the attachment's `readFailure` says it, with a
  new conflict value `agentCannotRead` whose detail names the agent's
  reason and since when. A request already running is left to the
  agent's own gates.
- The console offers no apply then, and says under the configuration's
  state line what keeps the agent from the cluster and which commands
  check it, with the owner's own talosctl and kubectl.
- No "apply without a comparison": the agent could not apply it either.

## Consequences

- minosctl and any other client get the same answer as the console.
- The remedy is the owner's, in the cluster; Apply comes back with the
  agent's next report.
- Upgrades keep their own gates, which read the machines and refuse.
