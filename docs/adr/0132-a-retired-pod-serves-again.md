# 0132. A pod that gave the Lease up for the mode serves again when its Deployment manages again

Date: 2026-12-11

## Context

A manage pod reads its own Deployment every 30 s and, once the Deployment no
longer runs the manage mode, gives the agent's Lease up and waits to be
replaced ([0120](0120-two-agent-pods.md)). On a stand the owner's mode was
switched off and back on before the rollout ended: both pods had read
observe and given up, the Deployment came back to the template they ran,
nothing replaced them, and the agent stopped reporting until a rollout
restart.

## Decision

- A pod that gave the Lease up for the mode reads its Deployment every
  30 s and tries for the Lease again once the Deployment runs the manage
  mode: the mode alone, the check a pod makes at its start.
- A pod that took an agent update, or may have, never serves again.
- A Deployment that cannot be read decides nothing.

## Consequences

- Switching the mode off and on in one rollout leaves the agent reporting.
- A pod of an older template may serve during a rollout, as a fresh pod
  of that template would.
- A rollout to observe that never ends costs one read of the Deployment
  per retired pod every 30 s.

Later: 2026-12-22: a pod that took an agent update, or may have, serves
again too, once its Deployment runs the manage mode with the image, by
digest, that the pod runs: two updates that came to nothing had left no pod
serving. While the Deployment names the new image it does not, and reads
that fail come less often, up to five minutes apart.
