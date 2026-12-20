# 0205. A described machine is held to the role the description gives it

Date: 2026-12-20

## Context

A description gives each machine a role, and `render` and `validate`
judge its machine and group layers for that role. On the hub the
machine's layers name it by keys only, and its role layers reach it by
the role it really has. A machine described as a worker that is a
control plane got the control plane's role layers and a layer validated
for a worker, and nothing said so.

## Decision

- A match target may give a `role`. A description's machine and group
  layers give the role the file gives the machine.
- The agent reads the machine's own type from Talos beside its keys.
  When the keys give one machine of another role, it says `otherRole`
  with that machine; when the type cannot be read, `unread`. Either way
  the layer reaches no machine: no comparison holds it, the hub makes no
  apply request (`machineLayerUnresolved`), and a rollout already asked
  for is refused before any machine is read for a change.
- An agent says in its match that it held each layer to its role. For
  an agent that does not, the hub keeps `agentOutdated` for each layer
  that gives a role, which reaches no machine, and the console says the
  agent must be updated.
- The read of the description lists the machines of another role
  (`roleMismatches`), so a token limited to the description sees them.
  `describe plan` exits 1 while the file still gives the wrong role, and
  says the push repairs it (a change) when the file gives the real one.
- A push of the same files renders the intent again when its layers are
  not what this hub renders, as for a description kept before roles.

## Consequences

- `otherRole` and `agentOutdated` are new values of an open
  enumeration; `role` is an optional field of the match target, and
  `roleMismatches` of the description's read.
- A described machine with no machine or group layer has nothing for
  the agent to match, and its role is not compared.
- The fingerprint of a description with such layers changes once, with
  the role in it: an offer kept from before is not taken until the
  writer sends its version again, and that version is an offer anew.
