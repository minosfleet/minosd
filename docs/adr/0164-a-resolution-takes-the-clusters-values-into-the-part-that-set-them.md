# 0164. A resolution takes the cluster's values into the part that set them

Date: 2026-12-15

## Context

After a change made on a machine, the owner keeps the hub's value (the
next apply puts it back) or takes the cluster's into the intent. A
value taken should land where the owner would put it by hand: in the
text when every machine holds it, in a machine's layer when one does,
and nowhere else.

## Decision

- `POST .../config-imports/{id}/resolution` (and `resolution-plan`,
  which changes nothing) takes, per path, the read's value for the
  machines named. It goes into the part that set the path when that
  part reaches only machines named alike; else into each machine's own
  layer, made when it has none. The text and role and label layers are
  never edited while a covered machine was not read or compared.
- Every edit is judged by rendering: each machine read and compared
  must then differ from its read exactly as before, less the paths
  taken. An edit that does not is undone; one with no way left is 409
  `notResolved`.
- `addMachines` puts a read machine's own values in its layer and the
  version covers it.
- A named machine whose comparison no longer names the read's
  differences is refused (`machineChanged`): it changed since the read.
- The hub marks a path whose state came while the comparison stayed
  at one version (`changedOnMachine`): a change made on the machine.
  An apply of such a machine asks for `overwritesChange`.

## Consequences

- Keeping the hub's value is no call: the difference stays.
- A part the resolution edits loses its comments; the plan shows it.
- The mark is a hint: a change made at the moment a version is saved
  counts as the save's, a pass that could not compare the machine
  clears it, and a value changed again in the same state is not
  marked.

Later (2026-12-22): 0222 widens the mark and the question to every form and
every way a layer selects. A failed pass no longer clears the
mark.

Later (2026-12-22): 0231 tells a change made around a save from the save's.
