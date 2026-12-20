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

- A settings-form log is held as a whole-form log is (ADR 0206): it keeps
  only names the hub makes itself from the version. A path a setting of
  one of its parts names is kept: a value's or a removal's own path, and
  the paths inside a map replaced whole. Any other path, one under a value
  or a removal included, is left out and counted, and the report is
  taken.
- The parts are read each alone: a log does not say which reached the
  machine. A version the hub does not serve keeps no path.

## Consequences

- An apply that puts a default back succeeds; its log counts that path
  without naming it.
- A path the agent names under a value is never stored as it sent it.
- Naming a path a default went back to needs the version it went back
  from: a later change.
