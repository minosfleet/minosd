# 0107. The agent runs upgrade requests: said only with its rights, a reboot only after its report was taken, fenced before the hub's takeover

Date: 2026-12-04

## Context

The engine ([0104](0104-upgrade-engine.md)) and its drain
([0106](0106-upgrade-drain.md)) ran nowhere; the hub gives a request to a
session that says `upgrade_requests` and takes a run over after two minutes
of quiet ([0105](0105-upgrade-takeover.md)). The two minutes are not a
lock: the earlier process must stop on its own.

## Decision

- The agent says `upgrade_requests` only in the manage build and mode, when
  the cluster answers yes to a SelfSubjectAccessReview of each drain right.
- One run per offer. Proceed returns only after a report made after the
  call was taken without stop in the request's session.
- Every machine is reported `rebooting` and waits until the hub took that
  report before Reboot; call-off and fence are read again right before it.
- The run's fence ends 90 s after the last taken report was sent, or at once
  when the session, the hub's offer, the Lease or the process ends. After it
  no change begins and running steps are cut; 30 s remain before the hub's two
  minutes. The next session takes over.
- The cluster's only Ready, schedulable node is never cordoned or drained
  (`notDrainedOnlyNode`).
- The manage Deployment tolerates `node.kubernetes.io/unschedulable`, so the
  agent returns to its own cordoned machine after its reboot.

## Consequences

- A cut install may go on inside Talos; a takeover may then fail the machine.

Later: 2026-12-06, [0109](0109-upgrade-reports-revision-and-node-uid.md):
the fence's timer has a generation.

Later: 2026-12-08: a node is cordoned only once the hub took the report that
says `cordoning`; a cordon a run keeps is said in the log, the console and
the attach inventory.
