# 0231. A hand change made around a save is told from the save's

Date: 2026-12-22

## Context

The agent compares every machine about once a minute, and the hub calls a
path changed on the machine when its state came while the version stayed
(0164, 0222). A change made by hand between the last comparison and a save
first shows in a comparison with the new version, so it was taken for the
save's and an apply overwrote it unasked. A stand showed it in the patches
form.

Only the agent sees both what the machine held then and what it holds now.
Sending the values, or a digest per path, would put more about the machines
in the hub.

## Decision

- The agent remembers, in memory and with Talos's redaction, what each
  machine held when the hub last took a comparison of it. A path that does
  not match is said to be changed when the machine held another value there
  then.
- The memory is of one session: another agent may have applied since. A
  machine is forgotten before an apply writes to it, and a read that the
  write overtook is not kept. A comparison the hub did not take moves
  nothing.
- The hub marks such a path (`changedOnMachine`) when the version is another
  than the last report's and no apply ran since that report.
- An intent of patches can be applied before its new version is compared. The
  engine then refuses a machine that holds another value than remembered
  (`changedSinceCompared`), as it does for a value changed after the
  comparison.

## Consequences

- What is still not told: a change made in the same minute as a save when the
  agent began a new session, or an apply wrote to that machine, in between.
- Nothing about values leaves the cluster: one more bit per path does.
- An agent or a hub of an earlier release behaves as before.
- The agent holds one redacted configuration per machine, twice for a moment.
