# 0121. Before a step on its own machine the agent hands the upgrade request to its standby pod

Date: 2026-12-07

Status: accepted. Amends [ADR-0104](0104-upgrade-engine.md),
[ADR-0114](0114-upgrade-step-mode.md) and
[ADR-0120](0120-two-agent-pods.md).

## Context

The machine of the active agent pod went after every other machine
([ADR-0104](0104-upgrade-engine.md)): draining or rebooting it ends the
pod. A control plane so went after the workers, the page showed it among
the control planes, and in a Kubernetes upgrade its API server's restart
fenced the run until a takeover. Since
[ADR-0120](0120-two-agent-pods.md) a second pod stands by on another node.

## Decision

- Machines go in the natural order. Before a step on its own machine the
  engine asks for a standby: a pod of the agent's Deployment, of the same
  template, Running and Ready, not being deleted, on another node. It is
  one list of pods in the agent's namespace, on the right the manage
  ClusterRole already holds for the drain.
- With one, and nothing in flight, the run waits until the hub took a
  report made at that boundary, ends without an end, and the pod ends its
  session with a HandOver that names the request and gives up the Lease. It
  takes the Lease again only after 30 s, so the standby takes it.
- The hub marks the request. The next session is given it at once, not
  after the two quiet minutes a takeover otherwise waits, and takes it over
  from the last report.
- Without a standby the machine goes last, as before; its row moves to
  the end when that is decided, so the report's order is the order run.
  A pod hands a request over at most once per machine and step.

## Consequences

- No new object or right in the cluster.
- The console groups the rows by the report's order: a control plane
  reported after a worker is shown last, as "the machine the agent runs
  on". Earlier agents report it so too.
- A hand-over costs seconds: the standby's Lease retry and one poll.
- An older hub ignores the request's name and waits the two minutes.

Later: 2026-12-22, a ready standby is not enough while the agent's
Deployment rolls. Right after `manage on` a run was handed over with a
standby of the new template ready, and the pod of the template before,
which only observes, took the Lease first: the hub ended the request with
no machine changed. The agent now waits, before a step on its own machine,
until no pod of another template is left, for at most three minutes, then
goes on as without a standby.
