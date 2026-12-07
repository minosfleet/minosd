# 0120. The agent runs as two pods on one Lease, placed apart and on control planes first, with a rolling update and no disruption budget

Date: 2026-12-07

Status: accepted. Amends [ADR-0040](0040-agent-process.md),
[ADR-0096](0096-agent-update.md) and [ADR-0107](0107-upgrade-wiring.md).

## Context

The agent ran as one pod of a Deployment of strategy Recreate. When that
pod's machine was rebooted, drained or lost, nothing reported until the
scheduler placed a new pod, its image was pulled and it took the Lease:
during an upgrade of the machine it ran on, the run waited for its own pod.
The Lease ([ADR-0040](0040-agent-process.md)) and the session hand-over
([ADR-0112](0112-the-session-goes-with-the-lease.md)) already make two
pods safe: only the holder of the Lease reports and acts, and the hub's
session fences a second writer. Since
[ADR-0119](0119-talos-without-cluster-dns.md) every pod learns the API
servers' addresses whether or not it holds the Lease, so a pod that stands
by can read Talos at once when it takes over, also while the cluster's DNS
is down.

How comparable in-cluster agents place themselves was studied first:
Rancher's cluster agent tolerates the control-plane taints, prefers
control planes and spreads its pods by a preferred anti-affinity per
machine; a required anti-affinity would leave a pod Pending on a
one-machine cluster. On a stand, a disruption budget of `maxUnavailable:
0` made the owner's `talosctl reboot --drain` fail after five minutes and
leave the node cordoned.

What the scheduler does with weights was read in the Kubernetes scheduler's
source: the node-affinity and inter-pod-affinity plugins each scale their
scores to 0-100 before the plugins' own weights (2 each, by default) are
applied, so a weight of 100 on the anti-affinity and 50 on the
control-plane preference does not rank one above the other across the two
plugins; with one term each they count alike, and the other plugins break
a tie. On a stand of one control plane and one worker the pods were placed
one per machine in 18 of 18 placements, with and without a topology spread
constraint.

A Deployment of two pods updated in place gives a moment in which pods of
both images run. A Hello that said the image of the Deployment would then
be wrong for an old pod that takes the Lease: the hub would end an agent
update `done` before any pod of the new image reported.

## Decision

- The Deployment has `replicas: 2`, in both modes. One pod holds the Lease
  and reports; the other stands by, learning the API servers' addresses.
  When the holder ends or loses the Lease, the next pod to ask takes it:
  the standby, or the pod that replaces the holder, whichever asks first.
- The strategy is RollingUpdate with `maxUnavailable: 0` and
  `maxSurge: 1`: a new pod starts before an old one is ended, and for a
  moment three pods run.
- Placement is preferences only, read when a pod is placed:
  - a preferred pod anti-affinity on `kubernetes.io/hostname` (weight 100)
    against the agent's own pods;
  - a preferred node affinity (weight 50) for nodes with the label
    `node-role.kubernetes.io/control-plane`;
  - a toleration of `node-role.kubernetes.io/control-plane:NoSchedule`,
    in both modes; the manage mode also keeps its toleration of a cordoned
    node ([ADR-0107](0107-upgrade-wiring.md)).
  No topology spread constraint is added, and nothing moves a pod later.
- No PodDisruptionBudget: the agent's pods never block the owner's drain,
  and the attach inventory gains no object; the standby is what keeps the
  agent reporting through a drain.
- An agent says the image of its own pod in its Hello, read through a pod
  list by its name and matched on its UID (named by the Downward API), on
  the manage ClusterRole's existing right to list pods. A manage agent that
  cannot read its pod says no image (`imageUnknown`); its Deployment is
  still read for the update itself.
- `minosctl manage on` reads back both tolerations after its apply, as it
  read the cordon's: the observe Deployment must hold exactly the
  control-plane toleration, the manage one exactly both.

## Consequences

- The agent keeps reporting through a reboot, drain or loss of one
  machine, when its two pods run on different machines: a pod that ends
  gracefully gives the Lease and its session up, and the next pod reports
  within seconds; a pod that is lost holds the Lease until it expires
  (30 seconds).
- An apply request whose run is on the pod that is ended does not survive
  the hand-over: it fails closed, and the owner asks again. An upgrade run
  is taken over by the next session as before
  ([ADR-0104](0104-upgrade-engine.md)), and that pod puts its own machine
  last.
- Both pods can end on one machine (one machine Ready when the second pod
  was placed, or the scheduler's other scores); nothing spreads them again
  until a pod is replaced. `kubectl rollout restart` places them anew.
- A stopped agent (revoked, its certificate ended, its join token spent)
  stops both pods: they share the identity Secret, and a pod that has
  never held the Lease learns it is stopped when it takes it.
- A pod that starts while the cluster's DNS is down learns no address and
  waits for DNS; a standby that started before learned them.
- Existing clusters get two pods when the owner runs `minosctl attach`
  again (observe) or `minosctl manage on` (manage); an agent update from
  the console changes only the image and keeps one pod. A manage agent
  switched on by an older `minosctl` reads its pod only after `manage on`
  is run again.
- An agent update rolls the pods over one at a time; each pod says its own
  image, so the update is `done` only when a pod of the new image reports.
  If the new image does not start, the old pods run on, the update ends
  `notBack`, and the owner rolls back with `minosctl`.
- Two pods hold twice the agent's memory and make twice its reads of the
  API servers' addresses; only the holder reads anything else.
