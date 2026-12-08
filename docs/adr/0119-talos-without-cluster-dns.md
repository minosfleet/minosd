# 0119. The agent reaches Talos through the API servers' addresses it learned, beside the name the credential gives

Date: 2026-12-07

## Context

The credential of "Talos API access from Kubernetes" names the Talos API by
`talos.default`, which only cluster DNS resolves. On a stand with CoreDNS
down, the agent held its Lease and session yet could not read Talos for
63 s while every control plane answered. Talos holds the API servers'
addresses, from the EndpointSlices the API servers keep, in
`Endpoints.kubernetes.talos.dev` `kube-apiserver`; the member list says
which machines are control planes only in each machine's own words.

## Decision

- Every Talos client of the agent, in both builds, opens with the
  credential's endpoints plus each learned address at port 50000,
  deduplicated, at most 32; calls go over any ready connection.
- The addresses come only from the `kube-apiserver` endpoint resource; the
  members never (a test pins the id). Loopback, link-local, multicast and
  unspecified addresses are not taken; a failed read keeps what was learned.
- Every pod learns while its agent runs, Lease or not: at start, then every
  three minutes with jitter; a stopped agent learns nothing.
- The resource joins the reviewed list of Talos reads; no new role, right
  or call.
- The wait after a Busy answer is at most 10 s instead of 30.

## Consequences

- A pod that learned the addresses reads Talos at once when DNS is down; a
  pod started while DNS is already down waits for it (stated in the
  limits).
- Each learned address is trusted only as the credential's own: the server
  must chain to the Talos CA and name that address.
- Egress must allow port 50000 of the API servers' addresses.
