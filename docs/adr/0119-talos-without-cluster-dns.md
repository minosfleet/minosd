# 0119. The agent reaches Talos through the API servers' addresses it learned, beside the name the credential gives

Date: 2026-12-07

Status: accepted. Amends [ADR-0112](0112-the-session-goes-with-the-lease.md),
[ADR-0040](0040-agent-process.md) and [ADR-0017](0017-agent-link.md).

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
planes only. Talos holds the API servers' addresses, read from the
`default/kubernetes` EndpointSlices that the API servers themselves keep,
in the unmarked resource `Endpoints.kubernetes.talos.dev` `kube-apiserver`
(namespace `controlplane`), on every machine. The members Talos lists also
say which machines are control planes, but in each machine's own words:
any machine with a join token can publish a member of type `controlplane`
at an address of its choice, and trustd signs a certificate for any
address a machine asks for. [ADR-0118](0118-apiserver-gate-readyz.md)
already refuses discovery as proof that a machine is a control plane.
Talos rewrites the credential's Secret when its endpoints differ from its
own, so the file cannot carry more.

In the same stand run the new pod also waited 27 seconds of a Busy backoff
that had grown to 30 seconds, past the moment the old session ended.

## Decision

- Every Talos client of the agent, in both builds (the observe reads, the
  apply engine, the upgrade engine and the manifests sync), is opened with
  the endpoints of the credential's context, as the file names them, and
  each learned address at Talos's port 50000, IPv6 in brackets,
  deduplicated, at most 32. With nothing learned the client is opened
  exactly as before. Once something is learned, calls are spread over
  every endpoint whose connection is ready, also while DNS works:
  `talos.default` is one endpoint among them, not the first choice.
- The addresses come from one source: the `kube-apiserver` endpoint
  resource, read by its id. The members are never a source, and the
  reviewed list of Talos reads pins that id: a read of the `discovery` or
  `controlplane` endpoint resource fails the test. Loopback, link-local,
  multicast, unspecified and zoned addresses are not taken. A read that
  fails or gives none keeps what was learned; nothing empties the set.
- They live in the process's memory only, never in a file, a Secret or a
  snapshot.
- Every pod learns, whether or not it holds the Lease, while the agent of
  its process runs: one read at its start, then every three minutes (every
  30 seconds while it knows none), with up to a quarter more at random,
  each bounded to 15 seconds. It opens no hub session and sends nothing.
  While the agent of the process says it is stopped (after the hub
  answered `revoked`, `unknown` or `certificate`, its certificate ended,
  or the join token was spent), the learner reads nothing and looks again
  every 30 seconds. A stopped agent that is trying to enrol again with the
  token in its file says it is enrolling, and learns while it does, also
  for as long as the hub cannot be reached. The agent's report pass
  never learns: the learner is the one reader.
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
- Each learned address is one whose backends the API servers named, and
  it is trusted only as the credential's own endpoint is: the agent's
  client verifies that the server's certificate chains to the Talos CA the
  pod mounts and names that address. An address it does not name (a
  virtual IP outside the machine's addresses, a stale address of a
  replaced machine) fails alone and is never used.
- A pod that has never held the Lease cannot know that the agent was
  revoked: its own process never spoke to the hub. It goes on reading the
  API servers' addresses, through the credential the cluster mounts, until
  it takes the Lease, finds itself stopped and stops learning.
- The agent's connections out now include port 50000 of the API servers'
  addresses, beside `talos.default`; an egress policy must allow both.
- A pod waiting on Busy says Hello every 5 to 10 seconds, one more store
  write at the hub each time, and gets its session within 10 seconds of the
  old one's end.
