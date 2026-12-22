# 0226. Held pods are deleted during the wait, on a person's pick

Date: 2026-12-22

Status: accepted. Amends [ADR-0123](0123-held-drain-pause-and-picked-pods.md).

## Context

A drain a disruption budget holds waits up to the drain timeout before the
request pauses, and only the pause offered to delete the held pods. A
person who watches and has decided waited minutes for nothing.

## Decision

- While the request waits, `deleteHeldPods` takes picks of the pods it
  waits for. The console brings the pause's boxes and its confirmation
  forward to the wait. There is no pause and no resume.
- The hub takes a pick only of a pod the agent last said held, on a
  machine whose step says that the agent takes picks (`takesPicks`). It
  keeps who and when, and audits each pod. The agent is given the picks in
  the reply of a poll until it no longer says the pod held.
- The agent believes no name the hub gives it by itself: it takes a pick
  only while its own last report holds that pod, by namespace, name and
  UID, on that machine.
- A pick ends the wait before the cordon. The node is cordoned first, so
  that the pod is made again elsewhere; the drain then deletes it by its
  UID, with its own grace period, never by force. Other pods are evicted
  as before and may still hold the drain to its bound.
- A pick lasts until the request's next pause. Another session of the
  agent is given none.
- The agent says which picked pods it deleted (`deletedAt`), after a pause
  too.

## Consequences

- A Talos upgrade that waits before its install installs first: the pod is
  deleted minutes later. The confirmation says so.
- After a pick the drain waits for the other pods with a bound of its own,
  so the pause can come later than was first said.
- An agent of an earlier release takes picks only at the pause; the
  operation answers `agentCannotDeletePods`.
- The rights of the manage mode do not change.
