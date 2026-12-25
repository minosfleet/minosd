# 0117. A Kubernetes upgrade's try that clearly cannot run is taken back early where the agent can act, on a closed list of signals read from Talos

Date: 2026-12-07

## Context

A Kubernetes image change is tried in Talos's try mode; a gate that fails
leaves the try to Talos's window, ten minutes on a control plane, with the
component down all that time. Talos has no call ending a pending try; an apply of the earlier
configuration without a reboot does what the timer does. No comparable tool aborts on a pod's reason.

## Decision

- While a try is pending, each gate read first looks for a terminal signal
  of a closed list: the changed static pod's container on the target image
  with at least two restarts, a failed last exit and `CrashLoopBackOff` or
  `RunContainerError`; or `InvalidImageName`, `ErrImageNeverPull`; or the
  kubelet service `Failed` twice after being seen otherwise since the try.
  A signal counts only when it is this try's.
- Nothing else is a signal.
- On a signal the agent reads that the machine runs what was tried, applies
  the configuration from before without a reboot, and reads it back: the
  machine ends `rolledBackEarly`, the request `gateFailed`.
- A refused or unheard apply is followed by a read; if not restored, the
  window is waited out (`tryRolledBack` or `rollbackUnconfirmed`).
- A fenced process applies nothing.

## Consequences

- Where the agent keeps its Lease (the controller manager, scheduler and
  kubelet anywhere; the API server with several control planes) a clearly
  failing change is taken back early.
- On a single control plane a crashing API server fences the agent first:
  Talos's window applies as before.
- On Talos 1.13 and 1.14.0 a refused restoring apply leaves the change
  running without a timer (`rollbackUnconfirmed`); the owner sets the image
  back with `talosctl patch machineconfig`.

Later: 2026-12-25, a controller manager's or a scheduler's crash counts only
for a container started after the API was away: a sound one ends too while it
is. Talos 1.13 starts the API server anew when the scheduler changes. On a
single control plane there the agent loses its Lease meanwhile: the window may
end the try of a failing scheduler, and of a sound one, which is tried again.
