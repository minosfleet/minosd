# 0208. A rendering of the settings form shows the settings that reach a machine

Date: 2026-12-21

## Context

ADR 0207 refused to render an intent of the settings form: the hub cannot
make Talos's base, which needs the cluster's secrets and the cluster's
own name, endpoint and versions. A person who writes settings in parts
(the text, a role's layer, a machine's) still needs to see what reaches
one machine and which part set each value.

## Decision

- A rendering of an intent of the settings form answers the settings
  texts of the parts that reach the machine, merged by the same code the
  agent merges them with, narrower over broader, each value with the
  part that set it and its line. Tags (`!replace`, `!remove`, `!kept`)
  stay as written. A map a narrower removal empties is not shown.
- Parts that do not merge for the machine (a narrower value inside a
  document a broader part removes whole, for example) get 409, as the
  agent refuses that machine.
- The machine's whole configuration (Talos's base with the settings) is
  made by the agent, which holds the secrets; the hub does not show it
  yet.

## Consequences

- The question "what do my settings set on this machine" is answered by
  the API without the agent.
- "Everything" (the base included) and the import's preview of the
  settings form need the agent to render on request: a later change.
