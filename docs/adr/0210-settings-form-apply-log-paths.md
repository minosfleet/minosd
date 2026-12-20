# 0210. The paths of a settings-form apply log

Date: 2026-12-21

## Context

The hub held the log paths of a settings-form apply as it holds those of
the patches form: a path not in the version's text refused the report,
the agent called the apply off and Talos rolled the machine back. An
apply of the settings form also changes paths no part names: a line
deleted from the settings puts Talos's default back, and the agent names
that path when the default is a value. Such an apply could not succeed.

## Decision

- A settings-form log is held as a whole-form log is (ADR 0206): a path
  a setting of one of the version's parts gives, at the path or above it
  (a removal included), is kept; any other path is left out and counted,
  and the report is taken.
- The parts are read each alone: a log does not say which reached the
  machine.

## Consequences

- An apply that puts a default back succeeds; its log counts that path
  without naming it.
- Naming such a path needs the version it went back from: a later change.
