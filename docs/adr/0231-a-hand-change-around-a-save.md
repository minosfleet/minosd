# 0231. A hand change made around a save is told from the save's

Date: 2026-12-22

## Context

The agent compares every machine about once a minute, and the hub calls a
path changed on the machine when its state came while the version stayed
(0164, 0222). A change made by hand between the last comparison and a save
first shows in a comparison with the new version, so it was taken for the
save's and an apply overwrote it unasked. A stand showed it in the patches
form.

Only the agent sees what the machine held then and holds now. Sending the
values would put more about the machines in the hub.

## Decision

- The agent remembers, in memory and with Talos's redaction, what each
  machine held when the hub last took a comparison of it. A path that does
  not match is said to be changed when the machine held another value there
  then.
- The memory is of one session: another agent may have applied since. A
  machine is forgotten before an apply writes to it and when its step ends,
  and a read begun before either is not kept. A comparison the hub did not
  take, or an apply that refused the machine, moves nothing.
- The hub marks such a path (`changedOnMachine`) on the agent's word alone:
  an apply refused because of the change must not hide it.
- An intent of patches can be applied before its new version is compared. The
  engine then refuses a machine that holds another value than remembered
  (`changedSinceCompared`), as it does for a value changed after the
  comparison.

## Consequences

- Still taken for the save's: a change made in the same minute as a save when
  in that minute the agent also began a new session, an apply wrote to that
  machine, or the save changed the intent's form.
- A machine that takes another's address may be asked about once for nothing.
- Nothing about values leaves the cluster: one more bit per path does.
- With an agent of an earlier release nothing changes. With an earlier hub the
  engine refuses the first apply, and nobody is asked about the second.
- The agent holds one redacted configuration per machine, twice for a moment.
