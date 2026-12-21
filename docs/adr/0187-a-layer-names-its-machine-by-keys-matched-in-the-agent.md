# 0187. A layer names its machine by keys, matched in the agent

Date: 2026-12-18

## Context

A cluster description names machines by keys the owner knows before
the hub does: hostname, address, MAC, serial or SMBIOS UUID. The hub
names a machine by an id derived from its address.

Talos derives the key of a disk encrypted with `nodeID` from the UUID
and a public label: the UUID is that key's whole secret input. Serials
and MACs are personal data in some readings.

## Decision

- An intent layer's target may be `{"kind": "match", "match": {...}}`
  with any of `hostname`, `address`, `mac` and `serial`, all of which
  must hold; a machine's rank; patches form only. `uuid`, a serial in a
  UUID's form, unknown keys and placeholders are refused.
- The hub sends the keys to the agent with the intent. The agent reads
  `HostnameStatus`, `LinkStatus` and `SystemInformation` and says, per
  layer, `matched`, `none`, `several` or `unread`, with the addresses of
  the machines that have the keys. Nothing the agent reads of a key
  leaves the cluster.
- The hub holds a layer to the matched machine while its view has it,
  caching the outcome per keys; a read gives it as `matched`.
- The agent matches again before a comparison and before an apply
  writes; keys that no longer give that machine reach none and refuse
  the apply.
- An apply is refused (`machineLayerUnresolved`) while a layer by keys
  matches no one machine, and (`agentCannotLayer`) by an agent that has
  not said it matches keys.
- `minosctl describe validate` refuses placeholders and warns that a
  `uuid` stays in the file.

## Consequences

- The hub reads no key of a machine and holds only the keys an owner
  gave it, never a UUID. The answer confirms a guessed key: up to 100
  per comparison period for whoever writes the intent.
- One machine whose keys cannot be read makes every layer by keys
  `unread`.
- A layer by keys reaches nothing while its machine is away or the keys
  are ambiguous; the console says which.
- A container has no serial: a serial matches `none` there.

Later: [0204](0204-a-shared-short-host-name-reaches-none.md); [0217](0217-a-layer-by-keys-in-the-settings-form.md) takes such a layer in the settings form too.
