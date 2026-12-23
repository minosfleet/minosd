# 0235. A machine that could not be compared says why

Date: 2026-12-23

## Context

The agent told the hub only that a machine was not compared. A machine that
waited for its first comparison, one that was rebooting, and one that no
comparison would ever reach (its configuration too large, the version
refused, the report refused by the hub) were the same to a reader: "not
compared yet". An apply of the whole and the settings form was refused with
the advice to wait, for good. The reason stood in the agent's log alone.

## Decision

- The agent's report carries a reason from a closed list
  (`NotComparedReason`): not read, not judged, too large, nothing reaches the
  machine, the version refused by the agent, the report refused by the hub, a
  secret written elsewhere. A report the hub refuses is followed by one that
  says so. No word of a configuration or of an error is in it.
- The hub keeps the reason with the version it was said of and the time it was
  first said. A comparison, or a save, ends it.
- The API gives it as `notCompared` in a machine's report. A reason the hub
  does not know, and that of an earlier agent, is `notSaid`.
- `intent.cannotCompare` of a cluster counts the machines where waiting does
  not help: those reasons, and a machine not read for ten minutes. One that
  nothing reaches is not counted.
- An apply refused because a machine was not compared names it and the reason.

## Consequences

- What is kept is a cache of the agent's word: a hub that lost it hears it
  again at the next comparison.
- The ten minutes are a choice: longer than a reboot or an upgrade of one
  machine takes.
- The console says it once for each reason on the configuration's page, with the
  next step; the overview raises it; such a machine cannot be chosen in an apply
  that needs its comparison. A machine that is waited for reads "not compared".
