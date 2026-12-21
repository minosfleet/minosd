# 0217. A layer by keys in the settings form

Date: 2026-12-21

## Context

A layer may name its machine by keys that the cluster's agent matches
(0187). It was kept to the patches form: the whole form's renderings hold
a layer for one machine to the hub's own ids. The settings form reads its
reports through the same holding as the whole form, by the machine the
agent matched, and its agent already matches such layers. A cluster
converted to settings (0216), and a cluster description that names
machines by keys, need them there.

## Decision

- A layer that names its machine by keys is taken in an intent of the
  patches or the settings form, and refused in one of the whole form.
- In the settings form the hub holds the layer to the machine the agent
  matched it to: its reports, its renderings and the apply's checks read
  it as a layer for that one machine, or for none while the keys match
  none, several, or a machine of the other role.
- A layer by keys that reaches no machine blocks every apply of the
  intent, as in the patches form (machineLayerUnresolved).

## Consequences

- An owner of a converted cluster can give one machine settings by its
  host name, address, MAC address, UUID or serial.
- A cluster description can be saved in the settings form next; which
  machines such an intent covers is decided with it.

Later: 2026-12-21, the keys are a host name, an address, a MAC address
or a serial number; a machine's UUID is not a key (0187), as this record
said by mistake.
