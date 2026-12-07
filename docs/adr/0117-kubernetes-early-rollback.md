# 0117. A Kubernetes upgrade's try that clearly cannot run is taken back early where the agent can act, on a closed list of signals read from Talos

Date: 2026-12-07

Status: accepted. Amends [ADR-0113](0113-kubernetes-upgrade-engine.md).

## Context

The agent tries each image change of a Kubernetes upgrade in Talos's try
mode, waits for its gates and keeps it only after they pass. A gate that
does not pass leaves the try to Talos, which takes it back at the end of
its window: ten minutes on a control plane. A change that clearly cannot
run (a component that crashes, an image that cannot be started) keeps
that component down for all of it.

What was read in Talos 1.13.13 and 1.14.7 and tried on two stands (Talos
1.14.7 and 1.14.6, a single control plane each):

- Talos has no call that ends a pending try. Its rollback call reverts the
  boot slot and reboots. Any apply without try ends the pending try's
  timer. An apply of the configuration from before, without a reboot,
  does what the timer does: the changed component restarts once more on
  its old image (the old API server answered again 20 to 50 seconds
  later, the kubelet 5), and the configuration is kept, with no later
  rollback.
- A try of the configuration from before keeps the failed change on Talos
  1.13 and 1.14.0 to 1.14.2, whose stacked try takes the first try's
  configuration as its own rollback target.
- On Talos 1.13 and 1.14.0 a refused apply also ends the timer
  (siderolabs/talos#14343, fixed in 1.14.1).
- Talos keeps each static pod's status as the kubelet reports it. A
  container that cannot start was seen restarting with a failed last exit
  and waiting with `CrashLoopBackOff` (or `RunContainerError` on another
  stand) from about 60 seconds, restarted twice at about 80. A healthy
  restart showed no restart and no reason. The kubelet service ends
  `Failed` after its image pull fails for good (136 seconds); on Talos
  1.13 an error while it stops can show `Failed` for a moment.
- The agent holds a Lease through the Kubernetes API and loses it about
  20 seconds after the API goes down; it is then fenced and changes no
  machine. On a single control plane a crashing API server takes the API
  away, so the agent is fenced 22 to 36 seconds after the try, before its
  crash can be read.
- That status is read from the kubelet, which needs the API server to
  answer Talos: while a single API server is down it can stop changing and
  still show the old pod Ready. `ErrImagePull` and `ImagePullBackOff`
  after the agent's own pull of the images prove nothing.
- No comparable tool aborts on a pod's reason: kubeadm rolls back after a
  fixed five minutes, Cluster API never rolls back, `talosctl upgrade-k8s`
  leaves the failed change in place.

## Decision

- While a try is pending, each read of its gates first reads Talos for a
  terminal signal of the changed component, from a closed list:
  - a static pod the try changed whose container runs the target image,
    with a restart count of at least two, a last exit code that is not 0,
    and a waiting reason of `CrashLoopBackOff` or `RunContainerError`;
  - the same container waiting with `InvalidImageName` or
    `ErrImageNeverPull`;
  - the kubelet service `Failed` on two reads in a row after the try
    changed the kubelet's image, counted only after the service was seen
    in another state since the try.
- A container's signal counts only when it is this try's: a read of this
  try found it without a signal, or its restart count grew since this
  try's first read.
- Nothing else is a signal: a read that fails, a status that does not name
  the target image, `ErrImagePull`, `ImagePullBackOff`, a pod that is not
  Ready. The try then waits for its gates or its window, as before; the
  windows are unchanged.
- On a signal the agent reads that the machine runs exactly what was
  tried, applies the configuration it held from before the try without a
  reboot, and reads it back: the machine ends `failed` with
  `rolledBackEarly`, the request `gateFailed`, and a node whose kubelet was
  tried stays cordoned. Never the rollback call, never a try of the old
  configuration.
- An apply that is refused or whose answer is lost is followed by a
  read; when the machine is not running the configuration from before,
  the try's window is waited out, and the machine ends `tryRolledBack`
  when it is seen back during the wait, `rollbackUnconfirmed`, never done,
  when it is not. The same follows an apply Talos took when the machine is
  not then read running that configuration.
- Whenever the machine is read running the configuration from before
  after the agent's apply, what it keeps decides, as a confirm does: that
  configuration, `rolledBackEarly`; another or none, `configChanged`; a
  read that fails, `configUnread`.
- A fenced process applies nothing, also on a signal: another session may
  have adopted the same try and be about to keep it, and a read followed
  by an apply cannot be made one step with that. So on a single control
  plane the API server's change is left to Talos's window. Whether a
  fenced process could end its own try safely is left open for a later
  model of the run.
- What is read of a container (its image, restart count, a waiting reason
  of the list, whether its last exit failed) stays in the agent; a reason
  outside the list and every message are dropped where the status is
  decoded. The log names which signal matched.

## Consequences

- Where the agent keeps its Lease (the controller manager, the scheduler
  and the kubelet anywhere, the API server on clusters with several
  control planes), a change that clearly cannot run is taken back when
  its signal is read, instead of at the end of the window (ten minutes on
  a control plane, five on a worker's kubelet).
- The only times measured come from one stand trial. On a single control
  plane, the case now not covered, a crashing API server's container
  showed the signal about 76 to 81 seconds after the try, and the old API
  server answered 20 to 50 seconds after the configuration from before
  was applied. A worker's kubelet given an image that could not be pulled
  showed `Failed` at 136 seconds and ran again 5 seconds after the apply.
  The controller manager, the scheduler and a cluster with several
  control planes were not tried on a stand; they are held by tests.
- A signal already present at the watch's first read counts only when it
  grows, so a try the agent adopts, or makes again after a takeover, may
  wait for the window.
- On a single control plane a crashing API server is not rolled back
  early: the agent is fenced before the crash can be read, and Talos
  takes the change back at the end of its window, as before.
- A failed machine's report is final: a later session ends the request and
  tries nothing again. Between the restoring apply and the report that
  says so, a session that takes the run over finds the machine keeping
  its configuration from before and may try the change once more; it
  ends the same way.
- On Talos 1.13 and 1.14.0 a refused restoring apply leaves the failed
  change running with no timer; that path is held by tests only (no stand
  of those lines), and the machine is reported `rollbackUnconfirmed` for
  the owner to set the changed image field back with
  `talosctl patch machineconfig`.
- A frozen status, or a component that fails in a way the list does not
  name, waits for the window as before.
