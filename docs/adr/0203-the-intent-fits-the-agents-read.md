# 0203. The intent fits what its agent reads

Date: 2026-12-20

## Context

The agent reads at most 256 KiB and 4 KiB more of one answer to its read
of the intent. The API took 256 KiB of the intent's text and 1 MiB of
its layers' texts. Five layers of 60 KiB were saved; the agent's read
then failed on every period, it compared nothing, and neither the hub
nor the console said why.

Raising the agent's read would not help the agents already running, and
the hub would still keep intents an older agent cannot take.

## Decision

- One bound, in the package both ends build from: the largest answer on
  the wire. The agent reads up to it; the hub keeps and gives nothing
  past it.
- Every write of the intent, its layers, a revert, an import and a
  description push included, counts the answer as the link would give
  it, each machine's address at its longest. A write past the bound is
  undone and answered 409 of the problem type
  `https://minosd.io/problems/intent-too-large`, with the sizes. A
  layer's delete is never refused for it.
- An import whose proposal would pass the bound fails as too large; a
  save of one an earlier hub read is refused with 409 `tooLarge`.
- The link gives no agent an answer past the bound, as one an earlier
  hub kept, and says so in the hub's log once per version.
- An agent given an answer past the bound says so in its log, once
  until it takes a read again. The link carries no new word for it.

## Consequences

- An intent the agent could never read is refused where it is written.
- An intent an earlier hub kept past the bound is withheld until a
  layer is deleted or a part made smaller; only the hub's log says so.
- The layers' 1 MiB stays as the store's bound; the agent's read is the
  one that binds.
