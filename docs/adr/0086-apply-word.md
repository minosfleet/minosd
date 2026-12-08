# 0086. The hub's word: a held call that tells the agent an apply request was made or canceled

Date: 2026-11-29

## Context

A manage agent asks for an apply request every 30 s and reports a run at
least every 15 s ([0067](0067-apply-requests.md)), so a request waited up to
30 s and a cancel up to 15 s. The link has no way for the hub to speak first:
the agent makes every call, each unary, which lets the agent decide what it
asks for.

## Decision

- A new unary call, `ApplyWait(epoch, stream, mark)`, held by the hub up to
  ten seconds, answers `Word(mark)` when the same process committed a
  request or a cancel for the cluster, `Quiet(mark)` when the hold ran out,
  or `Fenced` for a session that is not active.
- The word carries nothing but a mark. On a word the agent makes the call
  its next poll would make, so every check still holds; a false word makes
  it ask more often, at most once a second.
- Lost words are harmless: the poll stays. The mark (process number and
  sequence) lets the hub answer at once a wait that missed a word.
- The session says `apply_wait` when the hub takes the call; the agent asks
  only then, in the manage mode. Older sides keep polling.
- A wait writes nothing, so the protocol model
  ([0033](0033-agent-link-protocol.md)) is unchanged.

## Consequences

- A request is taken, and a cancel reaches its run, about a second after the
  commit on a hub with `--role all`.
- Each manage agent holds one call open; each wait uses its own connection,
  so certificate renewal and disconnects still take effect.
- A hub split by roles gains nothing until words cross processes.
