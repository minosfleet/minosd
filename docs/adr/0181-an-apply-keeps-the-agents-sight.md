# 0181. An apply is kept only if the agent still lists every machine

Date: 2026-12-17

## Context

An apply in the manage mode keeps a change on a machine only once its
gates hold within Talos's try window; otherwise Talos takes the change
back. The gates read the named machines by address. A change could pass
them and still blind the agent: on a stand, switching Talos discovery
off left the agent listing no machine, the hub showed the cluster
offline, and the console could not repair it. Listing without discovery
(ADR 0180) removes that cause; the gates still did not read the agent's
own list.

## Decision

- When a rollout begins, the engine holds the addresses of every machine
  it named, chosen or not. A takeover adds every machine of the run's
  last report, so a try that already blinded the agent is held to what
  the run saw.
- With every pass of a machine's other gates, the agent lists the
  machines. The list must come without an error and hold every one of
  those addresses. Otherwise the gate `machinesNotListed` fails, naming
  the first machine missing, and the change is not kept.

## Consequences

- What the gate catches: a list that loses a machine or fails, and,
  where machines are listed without discovery, a machine whose Talos API
  stops answering the agent (its role is then unconfirmed). Switching discovery off is kept where the agent still lists
  every machine without it.
- A machine that leaves the cluster during a rollout fails the gate of
  every later machine: the rollout stops, and is asked again.
- Each pass reads the list once more. Without discovery that asks every
  machine its type, so on a large cluster a healthy change may not hold
  three passes within its window and is taken back: it fails closed.
- The contract's open list of gates gains one word.
- Proved by the engine's tests, each seen red without the gate. No stand
  step: in the manage mode no configuration change was found that blinds
  the agent and passes the other gates.
- An upgrade request has no such gate: it does not change the
  configuration that discovery and the agent's access depend on.
