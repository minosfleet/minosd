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
- An agent says in its match that it held each layer to its role. The
  hub keeps nothing of an agent that does not, so an older agent leaves
  such a layer unresolved.
- `describe plan` names the machine and what it is, and exits 1; the
  console says the same beside the layer.

## Consequences

- `otherRole` is a new value of an open enumeration; `role` is an
  optional field of the match target.
- A described machine with no machine or group layer has nothing for
  the agent to match, and its role is not compared.
- The fingerprint of a description with such layers changes once, with
  the role in it: an offer kept from before is not taken until the
  writer sends its version again, and that version is an offer anew.
