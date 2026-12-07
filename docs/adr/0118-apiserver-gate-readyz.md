# 0118. The upgrade gates ask a control plane's API server for /readyz where it runs, sending the token only to an API server; Talos's static pod status can only refuse

Date: 2026-12-07

Status: accepted. Amends [ADR-0104](0104-upgrade-engine.md) and
[ADR-0113](0113-kubernetes-upgrade-engine.md).

## Context

The upgrade engine's gates took a control plane's API server as up when
Talos's `StaticPodStatus` of its pod said Ready. That resource is a copy
Talos refreshes every 15 seconds by asking the kubelet; when a refresh
fails Talos keeps the last copy, and nothing in the resource says how old
it is. The kubelet authorizes Talos's read through the API server, so the
refresh fails exactly while the API server is down. On two single
control-plane stands (Talos 1.14, the `KubeAPIServerConfig` document and
the earlier `cluster.apiServer` contract) an API server broken under a try
left the status frozen about a minute into the outage, once on the old
pod's Ready, once on the failing pod's. `MachineStatus` reads the same
inputs. On the earlier contract the API server's pod has no probes, so even
a fresh Ready says only that the container runs.

Asked directly, the API server told the truth at once: `GET /readyz` at the
machine's node IP was refused within seconds of the break and answered 200
16 to 28 seconds after the restore, before the status showed the new pod
Ready. The node IP is in the certificate Talos makes for the API server;
the pod-network addresses are not. Kubernetes grants `/readyz` to every
authenticated account (`system:public-info-viewer`); the earlier contract
turns anonymous requests off (401), so the agent's own token is needed.

## Decision

- In the upgrade engine's gates, a control plane's API server passes only
  when an HTTPS `GET /readyz`, made then, answers 200:
  - at the address the agent names the machine by, and the port the machine's configuration gives its API
    server (`KubeAPIServerConfig.apiPort`, or
    `cluster.controlPlane.localAPIServerPort`; 6443, Talos's default, when
    neither is set), read through Talos's machinery as Talos reads it;
  - never the cluster endpoint, a virtual IP or the `kubernetes` Service,
    which can answer from another machine's API server; never through a
    proxy of the environment; no redirect followed; no connection kept;
  - with the agent's service account token, which is close to
    cluster-admin in the manage mode, and so only where both of these hold,
    checked before any byte of the request is sent:
    - the machine's Node (the one Node whose InternalIP is that address)
      carries the label `node-role.kubernetes.io/control-plane`, which
      NodeRestriction forbids a kubelet to set on itself; discovery, where
      each member says itself that it is a control plane, is not enough;
    - the server's certificate chains to the cluster CA the pod mounts,
      names the address, and has exactly the subject Talos 1.13 and 1.14
      give the API server's serving certificate, `CN=kube-apiserver` and
      the one Organization `kube-master` (checked in the TLS handshake). A
      cluster that signs kubelet serving certificates with its CA gives
      every node a certificate for its address, as `system:node:<name>` /
      `system:nodes`, which the Kubernetes signer cannot issue under the
      API server's name. The Organization is pinned too: Talos has written
      the same literal in both lines, and a change of it fails closed with
      its own class;
  - a reader without a token or a CA is never made;
  - within 3 seconds, inside the gate's read.
- Every outcome but 200 fails the gate. The agent's log names the class
  when it changes, never the body: `refused`, `timeout`, `unreachable`
  (what a firewall that rejects with an ICMP message gives), `tls`,
  `notAPIServer`, `notControlPlaneNode`, `status <code>`, `portUnread`,
  `canceled`, `address`, `unknown`.
- `StaticPodStatus` Ready of the API server stays a condition that can
  only refuse. The Kubernetes engine's confirmation keeps its own
  condition that the static pods run the target images, and passes the
  same gate.
- The read is its own package (`internal/agent/readyz`), in the manage
  build only, on client-go's REST configuration and the standard library;
  no new right and no new object in the cluster.

## Consequences

- A frozen status no longer lets a control plane whose API server is down
  pass its gates, before a machine, before a reboot or before a try is
  kept.
- An egress policy or a host firewall that keeps the agent's pod from the
  control planes' API server port, an API server bound by its extra
  arguments to another address or port, a control plane's Node without
  the role's label, and a removed binding of `system:public-info-viewer`
  (`status 403`) make every gate fail: requests stop before their first
  machine. This is stated in the limits.
- A machine that holds a worker's configuration and says it is a control
  plane gets no token: a kubelet's certificate does not pass the subject
  check. That check is the one that holds. The Node check is a second
  line against a plain claim in discovery only: whoever may label a Node
  or write a Node's addresses (cluster admins, node controllers, network
  agents, a kubelet for its own Node) can pass it.
- Only the address the agent names the machine by is checked; a virtual
  IP or another address of the machine is not.
- The apply engine's gates still read the API server from the static pod's
  status.
- Not tried on a stand: Talos 1.13 (the earlier contract on 1.14 runs the
  same code), and a cluster of several control planes with KubePrism,
  where the status is not expected to freeze.

Later: 2026-12-07, the apply engine's gates ask a control plane's API
server for `/readyz` the same way, through the same reader, after the same
Node check, with the same port and bound, under its gate
`apiServerNotReady`; the consequence "The apply engine's gates still read
the API server from the static pod's status" no longer holds. The port,
the bounded read and the log's memory are one package both engines use
(`internal/agent/apigate`), in the manage build only.
