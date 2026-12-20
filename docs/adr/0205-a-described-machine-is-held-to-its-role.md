# 0205. A described machine is held to the role the description gives it

Date: 2026-12-20

## Context

A description gives each machine a role, and `render` and `validate`
judge its layers for that role. On the hub its layers named it by keys
only: a machine described as a worker that is a control plane got the
control plane's role layers and a layer validated for a worker, and
nothing said so.

## Decision

- A match target may give a `role`; a description's machine and group
  layers give the file's.
- The agent reads the machine's own type from Talos beside its keys:
  one machine of another role is `otherRole`, a type not read
  `unread`. Either way the layer reaches no machine: no comparison, no
  apply request (`machineLayerUnresolved`), and a rollout already asked
  for is refused before any machine changes.
- For an agent that does not say it holds layers to their role, the hub
  keeps `agentOutdated`, which reaches no machine.
- The description's read lists the machines of another role
  (`roleMismatches`), which a token limited to the description may
  read. `describe plan` exits 1 while the file gives the wrong role, and
  calls it a change the push repairs when the file gives the real one.
- A push of the same files renders the intent again when its layers are
  not what this hub renders (a description kept before roles).

## Consequences

- `otherRole` and `agentOutdated` are new values of an open
  enumeration; `role` and `roleMismatches` are optional fields.
- A described machine with no machine or group layer has nothing for
  the agent to match, and its role is not compared.
- The fingerprint of a description with such layers changes once: an
  offer kept from before is taken only after the writer sends again.
- After the upgrade, the first push of unchanged files renders the
  intent again once (new layer ids, intent version one more), and
  `describe push` reports it as unchanged.
