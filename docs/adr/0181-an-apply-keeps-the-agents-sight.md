# 0181. An apply is kept only if the agent still lists every machine

Date: 2026-12-17

## Context

An apply in the manage mode keeps a change on a machine only once its
gates hold within Talos's try window; otherwise Talos takes the change
back. The gates read the named machines by address. A change could pass
them and still blind the agent: on a stand, switching Talos discovery
off left the agent listing no machine, the hub showed the cluster
offline, and the console could not repair it. Listing without discovery
(ADR 0180) closes that cause, not the class: a Node right taken away, or
a firewall between machines, can blind the agent the same way.

## Decision

- When a rollout begins, the engine keeps the addresses of every
  machine it named, chosen or not.
- Once the other gates of a machine hold, the agent lists the machines
  as its snapshots do. The list must come without an error and hold
  every one of those addresses. Otherwise the gate
  `machinesNotListed` fails, naming the first machine missing, and the
  change is not kept.

## Consequences

- A change that blinds the agent is taken back by Talos within its try,
  and the request ends with that gate in the machine's log.
- The contract's open list of gates gains one word.
- One more list per machine, read once the other gates hold.
- An upgrade request has no such gate: it does not change the
  configuration that discovery and the agent's access depend on.
