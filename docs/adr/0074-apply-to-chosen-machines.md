# 0074. An apply request may be limited to chosen machines; the engine names machines by their node IP

Date: 2026-11-27

Status: accepted. Refines [ADR-0066](0066-agent-apply-engine.md),
[ADR-0067](0067-apply-requests.md) and
[ADR-0068](0068-machine-named-by-node-ip.md).

## Context

An apply request ([ADR-0067](0067-apply-requests.md)) changes every
machine of the cluster, one at a time. An owner who wants to try a change
on one worker first, and on the rest later, could not. The intent stays
the cluster's: a request limited to some machines leaves the others
showing that they differ until a request reaches them.

The engine named machines by their first address, while the cluster's
view names them by their node IP ([ADR-0068](0068-machine-named-by-node-ip.md)).
A machine chosen in the console by the view's name would not be found on a
machine with two networks.

An agent of an earlier version knows nothing of a list of machines. A
field it does not know is dropped when it reads the reply, so a list added
to the existing offer would let such an agent run a request of a few
machines on every machine.

## Decision

- **The API.** `createApplyRequest` takes an optional `machineIds`, the
  ids of the cluster's machines as its machines read them, 1 to 256, each
  once. Absent, the request is of every machine. A machine that is not the
  cluster's now, one named twice, or an empty list is refused with 422 and
  a `rule` (`unknownMachine`, `machineTwice`, `noMachine`); the hub refuses
  the empty list itself, so that it can never be read as every machine. The request keeps the list, and the
  read returns it as sent. The hub stores the addresses the view names
  those machines by, from which their ids are made, so the ids read back
  are the ones sent.
- **The link.** The agent's `Hello` says `chosen_machines` in the manage
  mode, and the hub records it with the mode. A request with machines is
  given in a reply of its own, `Chosen`, with the addresses, and only to a
  session whose `Hello` said so. Otherwise it is refused at create (409
  `agentCannotChoose`) or fails at the offer (`agentCannotChoose`). An agent
  that does not know `Chosen` reads it as an answer it cannot use and runs
  nothing. The agent takes an `Offer` that names machines, or a `Chosen`
  without them, as no answer.
- **The engine.** It names every member as the agent's snapshots do: by
  the first address of its node IP that is one of the member's own
  addresses, read at its first address, or else by its first address. It
  reads and applies at that address. With chosen machines, only those are
  judged and changed, in the usual order and with every gate. Every
  control plane of the cluster, chosen or not, is gated before each chosen
  control plane and again before the first chosen worker. Every other
  machine is `notChosen`, a new state of the closed list: its configuration
  is not read and nothing is sent to it. The rollout is refused before
  anything is read for a change when a chosen address names no member
  (`chosenMachineGone`, a new reason of a request), or when a member whose
  node IP could not be read has a chosen address among its own
  (`membersUnknown`: it cannot be told apart).
- **The hub holds reports to the choice.** A machine not chosen must be
  `notChosen`, a chosen one never is, the end of a run names every chosen
  machine, and a request of every machine has none `notChosen`. A report
  that breaks this is refused, and the refusal stops the run. `notChosen`
  machines count towards `done`.
- **The console.** The confirmation offers "All machines" (the default) or
  "Chosen machines", with a box for each machine and its role. The button
  names the count.

## Consequences

- A canary is one request for one worker, then a request for the rest.
  Between the two the other machines show that they differ from the intent.
  A patch aimed at a machine, a role or a label is a separate decision.
- A chosen machine that left, or whose node IP changed since it was chosen,
  makes the agent refuse the whole rollout. Nothing is changed, and the
  owner chooses again. A worker that cannot be reached does not hold up a
  rollout limited to other machines, unless its node IP cannot be read and
  one of its addresses was chosen.
- The engine reads each member's node IP once per rollout, within the read
  timeout. On a machine with two networks, every apply report now uses the
  address the console shows.
- An agent of an earlier version keeps taking requests of every machine.
  A request with machines waits for the agent to be updated. An agent
  updated before the hub says that it takes chosen machines only at its
  next session: until then the hub refuses such a request, and a restart
  of its pod starts one.
- The engine reads the members' node IPs one at a time before anything
  else, each within the read timeout; a pass with a read that failed, or
  one longer than 30 seconds, is said in one line of the agent's log.
- The hub cannot stop an agent that changes a machine it was not given. It
  refuses a report that says so, which calls the run off. The engine's
  tests are what hold that it does not.

Later: 2026-11-27, [ADR-0066](0066-agent-apply-engine.md)'s Later line of the
same day: a control plane that is not chosen has its configuration read
before each chosen machine's try, for the controller manager's node monitor
only; nothing is sent to it, and a worker not chosen is still not read.
