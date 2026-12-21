# 0220. A settings apply's log names the paths back to Talos's default

Date: 2026-12-21

## Context

An apply of the settings form takes a deleted setting back to Talos's
default: the machine holds a path the rendering does not. The agent's
built step left such paths out, and the hub keeps only paths a part of
the version names, so the log of such an apply named nothing.

## Decision

- The agent's built step of the settings form names the paths only the
  machine holds, and only where config imports are allowed, as its
  comparison names them to the hub. The whole and patches forms do not.
- The hub keeps such a path, marked `talosDefault`, only when the same
  machine's report of the request's intent (its version and digest)
  names it extra and marks it talosDefault. A path it kept so for a
  machine stays kept on the run's later reports: every report carries
  the whole log, and the comparison after the change no longer names
  the path. Any other path is left out and counted.
- The contract's step path gains the optional field `talosDefault`; the
  console shows it as "back to Talos's default".

## Consequences

- A deleted setting is named in the log of the apply that removed it.
- The request's history keeps names the hub judged from a report; a
  report outlives none of them. Both are read by the cluster's viewers.
- Extra names a part takes away are sent and counted; they can fill the
  16 paths of a step after the version's own paths.
