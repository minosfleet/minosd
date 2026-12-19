# 0199. Control planes without the API servers' addresses

Date: 2026-12-20

## Context

ADR 0180 takes the control planes from Talos's `kube-apiserver`
endpoints (`Endpoints.kubernetes.talos.dev`). Talos fills that resource
from Kubernetes through the cluster endpoint. On a cluster with
discovery off, whose control planes resolved the endpoint's name to
addresses that drop packets (split DNS), Talos never filled it after an
upgrade's reboots. The agent then listed no machine, and the hub said
only that no machine was listed.

## Decision

- Without those addresses, and with the Nodes listed, each Node's
  machine is asked its `MachineType` through Talos at every address the
  Node gives. Only a machine that says it is a control plane is one; a
  Node's name or label never makes one. etcd, read from a confirmed
  control plane, may only add a conflict: a member whose machine says it
  is a worker.
- Such a list is shown and marked: apply and upgrade refuse it until
  Talos holds the addresses again. The agent logs when this begins and
  ends.
- When no machine is listed, the agent keeps why, in words: what
  discovery, the addresses and the Nodes each gave (listed, none,
  missing, forbidden, unreadable, timeout), and whether no machine
  answered. Its log says them; no error text of a source goes in.
- The read-failure reasons gain `noAPIServerAddresses`: no machine
  listed and Talos holds no API server's address. The console says
  that Talos on the control planes cannot reach the cluster endpoint,
  with the commands that show the resource and the resolvers.

## Consequences

- A cluster in this state is seen, and cannot be changed through minosd
  until it is repaired with `talosctl`.
- A machine whose Talos does not answer is shown as a worker, with the
  list marked unconfirmed, as in ADR 0180.
- An older hub refuses the new word as a request; the agent then tells
  it `noMachinesListed`.
