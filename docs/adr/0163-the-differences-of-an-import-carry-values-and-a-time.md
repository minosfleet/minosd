# 0163. The differences of an import carry values and a time

Date: 2026-12-15

## Context

After a change made on a machine with `talosctl`, the owner decides per
path whether the cluster's value goes into the intent or the hub's
value stays. To decide, they need both values and how long the
difference has stood. A comparison carries paths and states only.

## Decision

- `GET .../config-imports/{id}/differences`: the hub compares each
  covered machine's read with what the intent's current version renders
  for it (the label layers its current comparison said reached it) and
  gives, per path, the machines that differ alike, the layer, and both
  values as YAML (64 KiB each, 8 MiB in all, at most); where the
  machines hold a scalar or a list above the path, that value and its
  path. The values are the read's and
  the intent's: nothing more leaves a cluster. Operators and admins of
  the cluster read it.
- Machines read but not covered, covered but not read, and covered
  without a current comparison are listed apart.
- `IntentPathResult.since`: the hub keeps, per path and state, the time
  its comparisons first named it so, carried from report to report
  across versions while the state stays and the machine is compared
  without a break. The agent sends no time.

## Consequences

- A difference a version was saved over keeps its time. A machine not
  compared for a while (a failed read, a reboot) starts its times
  again, so a time says the difference is at least that old.
- Reports kept before this change have no times until a path's state
  changes.
- The same comparison again is judged without the times, so it still
  writes nothing.
