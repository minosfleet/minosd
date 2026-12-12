# 0136. A mixed control plane is said

Date: 2026-12-12

## Context

A Kubernetes upgrade that fails on a control plane can leave it mixed:
one machine runs the new API server and controller manager, the others
the old ones. The failed page said only that a health gate did not pass.
The cluster's overview said nothing needed attention. Activity showed
Talos taking the try back as a change by hand. The hub knows each
component's distinct versions, not the version per machine.

## Decision

- The page of a Kubernetes request that ended short of done shows "The
  control plane is mixed" when the components read after its end show
  a static pod of the control plane on more than one version. It lists
  the API server, controller manager, scheduler and kubelet with their
  versions, and gives `talosctl upgrade-k8s --to <version>`. A read made
  before the end is not used.
- The cluster's overview says the same from the same read, and that an
  upgrade does this for as long as it runs.
- In the history, a modification of a field the request moves, on a
  machine whose step failed, from an image of the request's version to
  any other value, in that step's time, is the request's own: its try
  taken back.

## Consequences

- No version per machine is shown; the command does not need one.
- During a Kubernetes upgrade the overview shows the warning for the
  minutes the control plane is mixed.
- A change by hand that sets such a field back in those minutes is
  counted as the request's.
