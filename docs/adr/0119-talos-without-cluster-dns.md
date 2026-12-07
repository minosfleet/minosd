# 0119. The agent reaches Talos through the control planes' addresses it learned, beside the name the credential gives

Date: 2026-12-07

Status: accepted. Amends [ADR-0112](0112-the-session-goes-with-the-lease.md).

## Context

The credential that "Talos API access from Kubernetes" mounts into the
agent's pod names the Talos API by the Service `talos.default`, which only
the cluster's DNS resolves. On a QEMU stand both CoreDNS pods ran on a
worker whose virtual machine was paused: the agent's new pod held the
Lease and its hub session and still could not read Talos for 63 seconds,
each read failing after 10 seconds, while every control plane answered.
Any cluster whose DNS is down shows its agent stale with a healthy control
plane.

Talos offers no path around DNS for these clients. Its client accepts
several endpoints and then dials each one by itself, with the host of each
endpoint as the name it verifies: an endpoint that cannot be resolved fails
alone, and a call goes through any connection that is ready. Talos puts
every routed address of a machine into the certificate of its API (not the
Service's ClusterIP), and serves API access from Kubernetes on control
planes only. The members Talos lists say which machines are control planes
and give their addresses, when discovery is on; Talos also holds the API
servers' addresses, read from Kubernetes, in the unmarked resource
`Endpoints.kubernetes.talos.dev` `kube-apiserver`. Talos rewrites the
credential's Secret when its endpoints differ from its own, so the file
cannot carry more.

In the same stand run the new pod also waited 27 seconds of a Busy backoff
that had grown to 30 seconds, past the moment the old session ended.

## Decision

- Every Talos client of the agent, in both builds (the observe reads, the
  apply engine, the upgrade engine and the manifests sync), is opened with
  the endpoints of the credential's context first, as the file names them,
  then each learned control-plane address at Talos's port 50000, IPv6 in
  brackets, deduplicated, at most 32. With nothing learned the client is
  opened exactly as before.
- The addresses are learned from Talos: the members whose machine type is
  `controlplane` or `init` (workers never), or, when the members name no
  control plane, the `kube-apiserver` endpoint resource. Loopback,
  link-local, multicast and unspecified addresses are not taken. A read
  that fails or gives none keeps what was learned; nothing empties the set.
- They live in the process's memory only, never in a file, a Secret or a
  snapshot.
- Every pod learns, whether or not it holds the Lease: one read at its
  start, then every three minutes (every 30 seconds while it knows none),
  with up to a quarter more at random, each bounded to 15 seconds. It opens
  no hub session and sends nothing. The pod that reports also learns from
  each pass's member list.
- The endpoint resource is added to the reviewed list of Talos resources
  the agent reads; no new Talos role, Kubernetes right or call.
- The wait after a Busy answer grows to at most 10 seconds instead of 30.

## Consequences

- A pod that takes the Lease while the cluster's DNS is down reads Talos
  at once, if it learned the addresses before; so does a running agent
  when DNS goes down.
- A pod that starts while DNS is already down knows no address and waits
  for DNS, as before; this is stated in the limits.
- Each client dials every endpoint, so a pass makes a few more TLS
  connections (one per control-plane address).
- An address the API certificate does not name (a virtual IP outside the
  machine's addresses, a stale address of a replaced machine) fails alone
  and is never trusted.
- A pod waiting on Busy says Hello every 5 to 10 seconds, one more store
  write at the hub each time, and gets its session within 10 seconds of the
  old one's end.
