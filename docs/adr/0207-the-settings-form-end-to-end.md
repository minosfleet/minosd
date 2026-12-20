# 0207. The settings form reaches agents through the API

Date: 2026-12-20

## Context

ADR 0202 lets the agent build an intent of the settings form and ADR
0201 lets the import propose one, but the API could neither save, give
nor apply it, and the agent's refusals stayed in its log.

## Decision

- The contract has the form `settings`. An intent and each kept version
  of it carry their contract, a Talos minor line agents make a base for;
  the store refuses one without the other.
- The agent says in each Hello that it builds the form. Only then, in
  that session, and only when every text passes the agent's own check,
  is it given such an intent. An apply request is refused with
  `agentCannotApplySettings` until then; an offer to another session
  ends it refused.
- `form=settings` asks the import for that form. The proposal names its
  form and contract, and holds no part unless every machine read has
  settings of one contract; a save then fails with `settingsNotReady`.
  The whole form stays the default.
- A report names only what does not match. The hub cannot make the base,
  so it holds each path to the merged settings of the parts that reach
  the machine: a difference under the part whose value takes effect, a
  path no setting gives marked `talosDefault`, as every extra path is.
- Settings the agent cannot give to a machine are invalid entries with
  one of two fixed messages, at a path the settings name, above one, or
  a document. Such a machine is not compared for an apply.
- An apply request is judged and bound as one of the whole form, without
  covered machines. Render, export, preview and revert refuse the form.

## Consequences

- Settings can be imported, saved, compared and applied through the API;
  the console does not show them yet.
- A line deleted from the settings reads as back to Talos's default.
- An agent of an earlier release is given no settings intent.
