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
  settings of one contract (a save fails with `settingsNotReady`).
- A report names only what does not match. The hub cannot make the base,
  so it holds each path to the merged settings that reach the machine: a
  difference under the part whose value takes effect; an extra path
  under the part that removes it, or, where none does, as `talosDefault`.
- Settings the agent cannot give to a machine (parts that merge
  otherwise than Talos, a kept value the machine lacks, a removal Talos
  keeps) are invalid entries with a fixed message, at a path the
  settings name, above one, or a document: not compared for an apply.
- An apply request is judged and bound as one of the whole form, and
  reaches only the machines the import read; a re-import covers a new
  one. Render, preview and revert refuse the form; export leaves it out
  and says so.

## Consequences

- Settings can be imported, saved, compared and applied through the API;
  the console does not show them yet.
- A line deleted from the settings reads as back to Talos's default.
- An agent of an earlier release is given no settings intent.

Later: rendered ([0208](0208-the-settings-that-reach-a-machine.md), [0209](0209-the-agent-renders-each-machine-in-an-import.md)), in the console ([0211](0211-the-configuration-page-has-three-views.md)), with
members ([0219](0219-a-description-of-base-generated-covers-its-described-machines.md)), reverted ([0227](0227-a-revert-of-settings-brings-them-back-whole.md)), a machine
added later ([0228](0228-a-machine-that-joined-is-added-to-the-settings.md)), started by hand ([0229](0229-settings-written-by-hand-cover-no-machine.md)).
