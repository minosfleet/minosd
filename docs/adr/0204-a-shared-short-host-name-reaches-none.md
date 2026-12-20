# 0204. A short host name shared with another machine's full name reaches none

Date: 2026-12-20

## Context

Talos keeps a machine's host name and its domain apart; its full name
joins them. A key `hostname` matches either
([0187](0187-a-layer-names-its-machine-by-keys-matched-in-the-agent.md)).
With a machine `node1` and a machine `node1.example.com` in one cluster,
both have the key `node1`.

Preferring the machine whose full name is `node1` was weighed and set
aside: when that machine leaves, the same key would match the other one,
and the next apply would write the first machine's layer (its addresses,
its labels) onto it.

## Decision

- A host name key matches a machine's short name or its full name,
  exactly, as before.
- A short name that is one machine's name and another machine's first
  label matches both: the layer is `several` and reaches none, by
  design.
- The contract's `hostname` field says so, and the console's words for
  `several` by a host name say to give the full name or another key.

## Consequences

- A layer by keys never moves to another machine because one left; an
  ambiguous key stays visible until the owner changes it.
- `node1.example.com` given in whole matches that machine alone.
