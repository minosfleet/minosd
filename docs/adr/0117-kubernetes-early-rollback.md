# 0117. A Kubernetes upgrade's try that clearly cannot run is taken back at once, on a closed list of signals read from Talos

Date: 2026-12-07

Status: accepted. Amends [ADR-0113](0113-kubernetes-upgrade-engine.md).

## Context

The agent tries each image change of a Kubernetes upgrade in Talos's try
mode, waits for its gates and keeps it only after they pass. A gate that
does not pass leaves the try to Talos, which takes it back at the end of
its window: ten minutes on a control plane. A change that clearly cannot
run (an API server that crashes, an image that cannot be started) keeps a
single control plane's Kubernetes API down for all of it.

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
  `Failed` after its image pull fails for good (136 seconds).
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
  - the kubelet service `Failed` after the try changed the kubelet's
    image, counted only after the service was seen in another state since
    the try.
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
- An apply that is refused or whose answer is lost is followed by a read:
  the machine running the configuration from before ends
  `rolledBackEarly`; otherwise the try's window is waited out, and a
  machine still not running it then ends `rollbackUnconfirmed`, never
  done.
- What is read of a container (its image, restart count, a waiting reason
  of the list, whether its last exit failed) stays in the agent; a reason
  outside the list and every message are dropped where the status is
  decoded. The log names which signal matched.

## Consequences

- A change that clearly cannot run costs a single control plane about one
  and a half minutes of its API instead of ten.
- A failed machine's report is final: a later session ends the request and
  tries nothing again. Between the restoring apply and the report that
  says so, a session that takes the run over finds the machine keeping
  its configuration from before and may try the change once more; it
  ends the same way.
- On Talos 1.13 and 1.14.0 a refused restoring apply leaves the failed
  change running with no timer; that path is held by tests only (no stand
  of those lines), and the machine is reported `rollbackUnconfirmed` for
  the owner to restore it with `talosctl apply-config`.
- A frozen status, or a component that fails in a way the list does not
  name, waits for the window as before.
