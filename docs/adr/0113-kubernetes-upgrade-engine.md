# 0113. The agent's engine for Kubernetes upgrades: image fields tried and kept one by one, the skew held, a pending try confirmed by the same pod

Date: 2026-12-06

Status: accepted. Builds on [ADR-0111](0111-kubernetes-upgrade-requests.md),
[ADR-0104](0104-upgrade-engine.md) and [ADR-0107](0107-upgrade-wiring.md);
uses the apply engine's builder and try mode
([ADR-0066](0066-agent-apply-engine.md)).

## Context

ADR-0111 gave upgrade requests the kind `kubernetes` and left the agent's
engine for it. `talosctl upgrade-k8s` moves the image fields of each
machine's configuration with the Talos machinery's standard patches, and
then syncs the bootstrap manifests. The hub's rules leave the manifests to
the owner. On a stand (Talos 1.14.6, Kubernetes 1.37.2) an image field
tried in Talos's try mode moved the API server's static pod, was kept by an
apply in no-reboot mode and held past the try's end; an unconfirmed try of
the API server and of a worker's kubelet were each taken back by Talos at
the end of their window.

## Decision

- **The same engine, a second kind.** The run's members, order, reports,
  pause, drain, fence and takeover are the Talos upgrade's. Per machine:
  pull the target's images; on a control plane the API server, the
  controller manager and the scheduler, each one change waited on until
  its static pod (Talos's `StaticPodStatus`) runs the target and is Ready;
  the kube-proxy field; then the kubelet, after the request's cordon and
  drain, waited on until Talos runs it on the target and the Node says
  the target and Ready with a heartbeat newer than before the change.
- **Each change** is the machinery's standard patch of that field, applied
  with Talos's patcher to the configuration the machine runs, by the apply
  engine's builder; the result must differ in that one field only. The
  registry, the repository and a kubelet's suffix are kept; a digest-pinned
  image is refused. It is tried in Talos's try mode (ten minutes on a
  control plane, five for a worker's kubelet, 150 seconds for the
  kube-proxy field) and kept with a minute of its window left, after its
  gates passed three reads in a row; otherwise Talos takes it back and the
  request ends `gateFailed`.
- **The skew.** The path is the same minor or the next from the lowest
  version any component or kubelet runs. A control plane the request
  leaves out must run the target. A request on several control planes, or
  with the agent on a control plane, moves every chosen control plane's
  static pods before any kubelet, a patch step included, and each kubelet
  change first reads that every API server runs at least the target.
- **A pending try at a takeover.** The process keeps, in memory, the tries
  it made and has not seen kept or taken back. A machine with a try
  pending is never taken as already at the version, whatever its report
  said. The try is judged at its own field, whichever field of the plan it
  is: a session that takes a run over in the same pod (the Lease lost
  while a single API server restarted) reads the gates of that field and
  keeps the try while its window has the margin left and the machine keeps
  nothing but what it ran before the try; the fields the plan moved before
  it are only read. After Talos took such a try back, the same pod makes
  the change again only when the machine keeps nothing but what it ran
  before the try. A session of another pod waits until Talos takes the
  request's try back and makes it again; it recognises the try only by
  the configuration the machine keeps, so on a machine that keeps none
  since its boot it refuses at once. The hub gives a run to another
  session only after about two minutes without a report, so a kube-proxy
  try (a 150-second window) is not adopted in practice: it is waited out
  and made again. Anything else pending is refused.
- **Cordons.** A node cordoned for a kubelet's change is given back when
  the machine ends done, and when Talos did not take the try (it refused
  it, or the configuration stayed locked). After a try Talos took back, or
  one whose end is not seen, the node stays cordoned: the kubelet is not
  known to be healthy. The agent's log says so with the `kubectl uncordon`
  command.
- **Not checked:** objects of removed APIs (the agent may not list every
  kind of object), removed flags, the images' signatures.

## Consequences

- No new right, object or read in the cluster: the configuration is read
  and applied as the manage mode's apply does, and no `Manifest` or
  `StaticPod` resource is read.
- A failed gate costs up to the try's window plus 90 seconds before the
  request ends, ten minutes on a control plane. The engine does not take a
  try back early: an API server image that does not run, on a cluster with
  one control plane, leaves the Kubernetes API down for the try's window,
  up to ten minutes, until Talos takes it back.
- A cluster whose only API server restarts loses the agent's Lease during
  that change: the pod hands its session over, and the run goes on through
  the takeover once the API server answers and a pod holds the Lease
  again. A pod restarted at that moment cannot confirm its predecessor's
  try: the change is made again after Talos takes it back.
- A machine that keeps no configuration since its boot (its first change
  after a reboot, for example right after a Talos upgrade) cannot be read
  by another pod: a try pending there is not recognised as the request's,
  and the machine is refused (`tryPending`) at once, also after Talos
  took the try back, until a reboot or an apply that keeps. It fails
  closed: the request is asked again.

Later: 2026-12-07, the engine ends with the sync of the bootstrap
manifests, needs Talos 1.13 on every member, and runs `talosctl
upgrade-k8s`'s pre-checks before a minor step
([ADR-0115](0115-kubernetes-manifests-sync.md)).

Later: 2026-12-07, before any machine changes the agent checks the
signature of every image the request sets and refuses an image of another
repository ([ADR-0116](0116-kubernetes-image-signatures.md)).

Later: 2026-12-07, a try whose component reads a terminal signal of a
closed list is taken back at once by an apply of the configuration from
before, without a reboot
([ADR-0117](0117-kubernetes-early-rollback.md)).

Later: 2026-12-07, the gates, the confirmation's included, ask each
control plane's API server for `/readyz` at the address the agent names
it by; the static pods'
status can only refuse ([ADR-0118](0118-apiserver-gate-readyz.md)).
