# 0122. An upgrade request is an entry of the history, and the image changes it made are its own

Date: 2026-12-08

Status: accepted. Amends [ADR-0081](0081-cluster-history.md).

## Context

Only an apply request could explain an observed change
([ADR-0081](0081-cluster-history.md)). The agent's own image changes during
an upgrade read "Changed by hand, not through minosd": on a stand, a
Kubernetes upgrade of three control planes and a worker gave 16 such
entries, one per image field and machine. The changes keep their images in
clear, so what an upgrade moved can be told from the record.

## Decision

- The history lists upgrade requests (`upgrade`).
- A change is an upgrade's own only when all hold: a machine the request
  reported, observed from a minute before that machine's step to five
  minutes after it, a field the kind moves (Kubernetes: the API server,
  controller manager, scheduler, kube-proxy and kubelet images; Talos: the
  installer image), and a new image tagged with the request's version.
- An upgrade's own changes are listed inside its entry (at most 100, the
  rest counted), with how many other changes fell in its time. They are
  entries of their own only when changes are asked for without upgrades,
  then naming the upgrade.
- The console's Requests filter asks for applies and upgrades.

## Consequences

- A change made by hand during an upgrade stays "not through minosd",
  also on an image field when its version is not the request's.
- A new kind in the feed's union is a break for a client that refuses
  kinds it does not know.
- Which paths a Talos upgrade changes beyond the installer image is not
  yet seen on a stand.
