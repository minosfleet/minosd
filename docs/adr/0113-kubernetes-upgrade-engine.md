# 0113. The agent's engine for Kubernetes upgrades: image fields tried and kept one by one, the skew held, a pending try confirmed by the same pod

Date: 2026-12-06

## Context

[0111](0111-kubernetes-upgrade-requests.md) gave upgrade requests the kind
`kubernetes` and left the engine. `talosctl upgrade-k8s` moves each image
field with the machinery's standard patches.

## Decision

- The same engine, a second kind: members, order, reports, pause, drain,
  fence and takeover are the Talos upgrade's. Per machine: pull the images;
  on a control plane the API server, controller manager and scheduler, each
  waited on until its static pod runs the target and is Ready; the
  kube-proxy field; then the kubelet after cordon and drain.
- Each change is the standard patch of one field; the result must differ
  in that field only. It is tried and kept after three passing gate
  reads; otherwise Talos takes it back (`gateFailed`).
- Skew: the same or next minor from the lowest running version; every
  chosen control plane's static pods move before any kubelet, and a kubelet
  changes only when every API server runs at least the target.
- A pending try at a takeover is judged at its own field; another pod waits for
  Talos to take it back and makes it again.
- A node cordoned for a kubelet is given back when the machine ends done or
  Talos did not take the try; after a rolled-back or unseen try it stays
  cordoned.

## Consequences

- A failed gate on a single control plane leaves the API down up to ten
  minutes.

Later: 2026-12-07, [0115](0115-kubernetes-manifests-sync.md): the run ends
with the manifests sync and runs upgrade-k8s's pre-checks;
[0116](0116-kubernetes-image-signatures.md): image signatures are checked
first; [0117](0117-kubernetes-early-rollback.md): a terminal signal takes a
try back at once; [0118](0118-apiserver-gate-readyz.md): the gates ask each
API server's `/readyz`.
2026-12-10, [0126](0126-every-api-server-first.md): every API server moves
before any other component.
2026-12-22: a run taken over that had begun its machines goes on past a
silent worker the request does not name: it was checked before the first
machine changed. Not with Talos discovery off, where such a machine has no
name: the request ends `membersUnknown`.
2026-12-23: a control plane with kube-proxy off says so (`kubeProxyOff`).
