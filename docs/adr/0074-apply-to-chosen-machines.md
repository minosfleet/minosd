# 0074. An apply request may be limited to chosen machines; the engine names machines by their node IP

Date: 2026-11-27

## Context

An apply request ([0067](0067-apply-requests.md)) changed every machine; an
owner could not try a change on one worker first. The engine named machines
by their first address, the view by their node IP
([0068](0068-machine-named-by-node-ip.md)), so a machine chosen by its
console name would not be found on a two-network machine. An older agent
drops unknown fields, so a list added to the existing offer would make it
run a few-machine request on every machine.

## Decision

- `createApplyRequest` takes an optional `machineIds` (1 to 256, each once);
  absent means every machine. Unknown, repeated or empty lists are refused
  with 422 and a rule; the read returns the list as sent.
- An agent says `chosen_machines` in its manage `Hello`; such a request
  goes only in a reply of its own, `Chosen`, to such a session, otherwise
  409 `agentCannotChoose`.
- The engine names members by node IP as the snapshots do. With chosen
  machines only those are judged and changed, every control plane still
  gated; the others are `notChosen`, a new closed state, never read or sent
  to. A chosen address naming no member refuses the rollout
  (`chosenMachineGone`).
- The hub refuses a report that breaks the choice, which stops the run.
- The console's confirmation offers "All machines" or "Chosen machines".

## Consequences

- A canary is one request for one worker, then one for the rest; between
  them the others show that they differ.
- A chosen machine that left or changed address refuses the whole rollout.
- The hub cannot stop an agent changing a machine it was not given; it
  refuses the report, and the engine's tests hold that it does not.

Later: non-chosen control planes are read for the node monitor's settings
only ([0066](0066-agent-apply-engine.md)).
