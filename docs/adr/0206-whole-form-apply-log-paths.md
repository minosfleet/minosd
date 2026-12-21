# 0206. The paths of a whole-form apply log

Date: 2026-12-20

## Context

An agent's apply log names, in its built step, the paths a change
touches, never their values. The link refused a log path that was empty,
and released agents name a document their whole-form change adds with an
empty path. The hub then refused every report of that run, the agent
called it off and Talos rolled the machine back: no whole-form version
that adds a document could be applied with a released agent.

The hub held log paths to the intent with the checker of the patches
form, which refuses the `!kept` values every whole-form text holds. So
the paths of a whole-form log were never held to the version, only
counted.

## Decision

- An empty path is in the link's form. The hub leaves it out of the log
  and counts it in the step's paths left out; the report is taken. Every
  other check of a log path stands: an empty document, a path or document
  past its bound, paths past the report's bytes are refused.
- The paths of a whole-form log are held to the version's rendered paths:
  those of each of its parts rendered alone, `!kept` values included. A
  machine's rendering is of the parts that reach it and its paths are
  among these; a log does not say which parts reached the machine, so it
  is held to all of them. A path outside them is left out and counted.
- A log path of the patches form that is not the intent's still refuses
  the report.

## Consequences

- Released agents apply whole-form versions that add a document.
- A whole-form log keeps only names the version holds. A name of another
  part than the one that reached the machine can be kept; it is still a
  name of the version.
- The parts are rendered for a report only when its log names a path.

Later: 2026-12-21. Of the settings form, the agent's built step also
names the paths its change takes back to Talos's default (the machine
holds them, the rendering does not), and only where config imports are
allowed, as its comparison names them to the hub. The hub keeps such a
path, marked `talosDefault`, when the machine's report of the request's
intent named it as only the machine's and marked it so, and keeps it on
the run's later reports (the comparison after the change no longer names
it); otherwise it is left out and counted as before.
