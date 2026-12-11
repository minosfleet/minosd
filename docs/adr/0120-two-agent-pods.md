# 0120. The agent runs as two pods on one Lease, placed apart and on control planes first, with a rolling update and no disruption budget

Date: 2026-12-07

## Context

The agent ran as one pod of a Recreate Deployment: when its machine was
rebooted or drained nothing reported until a new pod took the Lease, and an
upgrade waited for its own pod. The Lease ([0040](0040-agent-process.md))
and the session hand-over ([0112](0112-the-session-goes-with-the-lease.md))
already make two pods safe, and every pod learns the API servers' addresses
([0119](0119-talos-without-cluster-dns.md)). Rancher's agent prefers
control planes and spreads by preferred anti-affinity. On a stand a budget of `maxUnavailable: 0` made the
owner's `talosctl reboot --drain` fail.

## Decision

- `replicas: 2` in both modes: one pod holds the Lease and reports, the
  other stands by, learning addresses.
- RollingUpdate, `maxUnavailable: 0`, `maxSurge: 1`, `minReadySeconds: 30`,
  so an image that dies soon leaves the old pods running.
- A manage pod reads its own Deployment before asking the hub and every
  30 s; once it no longer runs the manage mode, or after it made an agent
  update, the pod ends its runs, hands over and gives the Lease up for good.
- `minosctl manage on` and `off` wait (up to five minutes) for the rollout
  to finish.
- Preferences only: an anti-affinity on `kubernetes.io/hostname` (100), a
  node affinity for control planes (50), a toleration of the control-plane
  taint in both modes.
- No PodDisruptionBudget: the standby keeps the agent reporting through a
  drain.
- An agent says its own pod's image in its Hello; an update whose Deployment
  names another image than the pod runs is refused.

## Consequences

- The agent keeps reporting through the loss of one machine when its pods
  run on two; a lost pod holds the Lease 30 s.
- An apply run on an ended pod fails closed; an upgrade run is taken over.
- Existing clusters get two pods at the next `attach` or `manage on`.
- An update is `done` only when a pod of the new image reports; a failed
  start ends `notBack` with the old pods running.

Later: 2026-12-11. A pod that gave the Lease up because its Deployment no
longer ran the manage mode reads the Deployment every 30 s and serves again
once it runs the manage mode again (the mode alone, as at a pod's start).
Switching the mode off and back on
before the rollout ended left the same template on both pods, which had
both given up, and nothing replaced them: the agent stopped reporting. A
pod that made an agent update, or may have, still gives up for good.
