# 0146. The hub's advice where an apply is decided

Date: 2026-12-13

## Context

The console validates a text a moment after the last key. A layer typed
and saved quickly left the screen before the hub's answer came, and the
Apply dialog of the version said nothing of it: the apply failed on its
first machine for a conflict the hub had found.

## Decision

- The Apply dialog validates every part of the version (at most 20) and
  shows the problems in an alert; an error keeps Apply closed, as in the
  editor.
- A save pressed before the hub's answer was on the screen, when that
  answer has problems or warnings, saves nothing and says so; the next
  press saves.
- When Talos 1.14 refuses a component's section of the machine
  configuration, the run page names the document to write instead.

## Consequences

- Opening the Apply dialog asks the hub one validation per part.
- A version with more than 20 parts is not validated in the dialog.
