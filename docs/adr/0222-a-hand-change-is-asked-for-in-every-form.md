# 0222. A hand change is asked for in every form, whichever way its layer selects

Date: 2026-12-22

## Context

An apply that puts the intent's value over a change made on the machine
asks for `overwritesChange` (0164). Tests of 0.2.0-alpha.20 found two
ways past it. In the whole and settings forms a change under a layer for
one machine (by id, address or host name) was not marked: the agent
counts only role and label layers as reached, and the hub read any other
layer's path as one that had just begun to reach the machine. In the
patches form the change was marked and nothing was asked.

## Decision

- A path of a layer for one machine that comes while the version stays is
  the machine's doing. Only a role or label layer can have just arrived,
  because the agent says of those alone when they do. The hub decides
  this, so it holds for agents of earlier releases too.
- A request of an intent of patches asks for `overwritesChange` as the
  other forms do: by the machine's last report, however old, also one of an
  earlier version for the paths the new one still sets.
- The intent's read names the paths beside the warning.

## Consequences

- A layer by keys that begins to match under the same version (a machine
  got the address) makes one apply ask although nobody changed anything.
  The other way round a person's change would be lost.
- A save that takes a machine's value into an intent of patches is asked
  about until the next comparison.
- What is asked for is what a comparison marked. A change made after the
  last comparison, or whose mark a failed comparison cleared (0164), is not
  asked for; a change an earlier hub kept unmarked stays so.
- A script that applies patches over a hand change gets a 409 where it got
  a 201.

Later (2026-12-22): a failed comparison clears no mark. The machine's last
comparison is set aside, in no list, and the next one is held against it; an
apply of patches in between asks by it, also for a machine the intent no
longer reaches.

Later (2026-12-22): values changed again at the same paths mark them all.

Later (2026-12-22): 0231 tells a change made around a save from the save's.
