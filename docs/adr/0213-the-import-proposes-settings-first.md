# 0213. The import proposes settings first

Date: 2026-12-21

## Context

The hub proposes an import in two forms: the whole configuration, or the
settings, the machines' differences from Talos's defaults of one version
(ADR 0209). The console asked only for the whole form, while the one
model makes settings the form every cluster is to have.

## Decision

- The import page asks for the proposal in the settings form first. When
  it is ready the page shows the parts, says of which Talos version the
  defaults are and that everything else is Talos's default, and saves in
  the settings form.
- When the read gives no settings (an older agent, a machine whose
  configuration is no version's defaults, machines of different
  versions), the page says why in one sentence, asks for the whole form,
  and saves that as before.
- The version is the one the agent found closest; choosing another needs
  the agent to read the machines against it and is not offered yet.

## Consequences

- A cluster imported with a current agent gets the settings form; an
  intent of the whole form stays until the owner imports again.
- The whole form is asked for only after the settings form gave none: one
  request more on such a cluster.
