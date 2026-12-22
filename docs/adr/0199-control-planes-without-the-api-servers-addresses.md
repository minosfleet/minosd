# 0199. Control planes without the API servers' addresses

Date: 2026-12-20

## Context

ADR 0180 takes the control planes from Talos's `kube-apiserver`
endpoints. Talos fills that resource through the cluster endpoint. On a
cluster with discovery off, whose control planes resolved the endpoint's
name where nothing answered (split DNS), Talos never filled it after an
upgrade's reboots, and the agent listed no machine.

## Decision

- Without those addresses, and with the Nodes listed, each Node's
  machine is asked its `MachineType` through Talos at every address the
  Node gives. Only a machine that says it is a control plane is one; a
  Node's name or label never makes one. etcd and an address two Nodes
  name may only add a conflict.
- Such a list is shown and refused by apply and upgrade until Talos holds
  the addresses again. The snapshot carries the member list's problem
  `no-api-server-addresses`, a condition of the cluster on the hub; the
  console says what to check on the cluster's page and at a refused
  apply or upgrade. A hub that does not take the code gets `read-failed`.
- The agent logs, when it changes, whether Talos holds the addresses and
  whether the list is made without them or from discovery's members.
- When no machine is listed, the agent keeps why in words: what
  discovery, the addresses and the Nodes each gave, and whether machines
  did not answer, conflicted, or all said worker. No source's error text
  goes in.
- The read-failure reasons gain `noAPIServerAddresses`: no machine
  listed and no API server's address. The console checks the agent's
  right to list Nodes first, then the cluster endpoint.

## Consequences

- A cluster in this state is seen, and cannot be changed through minosd
  until it is repaired with `talosctl`.
- A machine whose Talos does not answer is shown as a worker, with the
  list marked unconfirmed, as in ADR 0180.
- An older hub refuses the new word as a request; the agent then tells
  it `noMachinesListed`.

Later: 2026-12-22: a list that misses machines has its own code,
`members-partial`. As `read-failed`, also said of a whole list, it made
the hub drop the missing machines. An older hub gets `read-failed`.
