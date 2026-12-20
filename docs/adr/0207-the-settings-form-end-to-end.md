# 0207. The settings form reaches agents through the API

Date: 2026-12-20

## Context

ADR 0202 lets the agent build an intent of the settings form, and ADR
0201 lets the import propose one. Neither could be saved, given or
applied through the API, and the agent's refusals were known only in its
log.

## Decision

- The contract has the form `settings`. An intent and each kept version
  of that form carry their contract, a Talos minor line the agent makes a
  base for; the store refuses one without the other.
- The agent says in each Hello that it builds the form. The hub gives an
  intent of that form only to an agent that said it in the live session,
  and only when every text passes the agent's own check of the form. An
  apply request on it is refused with `agentCannotApplySettings` while the
  agent has not said it, and an offer to such a session ends the request
  as refused.
- An import is proposed in the settings form when asked with
  `form=settings`. The proposal says its form, its contract, and whether
  every machine read has settings of one contract; when not, it holds no
  part and its save is refused with `settingsNotReady`. A save with
  `form: settings` writes that form and that contract. The whole form
  stays the default, and the import's check merges the parts with the
  agent's own merge.
- A report of the form names only what does not match. The hub cannot
  render the base, so it holds each path to the merged settings of the
  parts that reach the machine: a difference is named under the part
  whose value takes effect, and a path no setting gives is marked
  `talosDefault`. An extra path is always so.
- Settings the agent cannot give to a machine (parts that merge otherwise
  than Talos applies them in turn, or a `!kept` value the machine does not
  hold) are reported as invalid entries with one of two fixed messages, at
  a path the settings name, a path above one, or a document alone. Such a
  machine is not compared for an apply.
- An apply request of the form is judged and bound as one of the whole
  form, without a list of covered machines.
- Render, export, preview, differences and revert refuse the form.

## Consequences

- An owner can import, save, compare and apply settings through the API
  alone; the console does not show them yet.
- A path deleted from the settings reads as "back to Talos's default".
- The history of a settings version lists its paths as the patches form
  would.
- An agent of an earlier release is given no settings intent.
