# 0118. The upgrade gates ask a control plane's API server for /readyz where it runs, sending the token only to an API server; Talos's static pod status can only refuse

Date: 2026-12-07

## Context

The gates took an API server as up when Talos's `StaticPodStatus` said
Ready. Talos refreshes it from the kubelet, which authorizes through the API
server, so the copy freezes exactly while the API server is down. Asked directly, `GET /readyz` at the
node IP was refused within seconds of a break and answered 200 16-28 s after
the restore.

## Decision

- A control plane's API server passes only when an HTTPS `GET /readyz` made
  then answers 200, within 3 s:
  - at the address the agent names the machine by and the API server port
    of its configuration (6443 by default); never a VIP or Service;
  - with the agent's token, sent only after both hold: the Node at that
    address carries `node-role.kubernetes.io/control-plane` (which a kubelet
    cannot set on itself), and the server's certificate chains to the
    cluster CA, names the address and has exactly the subject Talos gives
    the API server (`CN=kube-apiserver`, `O=kube-master`), which a kubelet
    serving certificate cannot have.
- Every other outcome fails the gate; the log names a class, never the body.
- `StaticPodStatus` Ready can only refuse.
- Manage build only; no new right.

## Consequences

- A frozen status no longer passes a gate.
- A firewall to the API server port, an API server bound elsewhere, a
  control plane Node without the role label, or a removed
  `system:public-info-viewer` binding makes every gate fail; stated in the
  limits.
- The certificate subject check is the one that holds; the Node check is a
  second line.

Later: 2026-12-07: the apply engine's gates ask `/readyz` the same way,
through `internal/agent/apigate`, under `apiServerNotReady`.

Later: 2026-12-25: a frozen status still passed the gate of the component's own
pod: a change made again right after Talos took it back was kept 11 s later, on
the status of the first try. A ready status that may be from before now counts
only 30 s later: after a try of a pod it said ready already, after a try taken
up again, and after the last read at which another gate was closed.
