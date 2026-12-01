# 0086. The hub's word: a held call that tells the agent an apply request was made or canceled

Date: 2026-11-29

Status: accepted. Builds on [ADR-0067](0067-apply-requests.md) and
[ADR-0033](0033-agent-link-protocol.md).

## Context

An agent in the manage mode asks the hub for an apply request every 30
seconds, and reports a run when it changes and at least every 15 seconds
([ADR-0067](0067-apply-requests.md)). A request made in the console
therefore waited up to 30 seconds before anything happened, and a cancel
reached a running run only at its next report, up to 15 seconds later.

The link has no way for the hub to speak first: the agent dials out and
makes every call, each call is unary, and a test fails when a method
streams. Keeping it so is what lets the agent decide what it asks for.

## Decision

- **A long poll, not a stream.** A new unary call, `ApplyWait(epoch,
  stream, mark)`, which the hub holds up to ten seconds (under its own
  bound of a call, 15 s) and answers `Word(mark)` when the API of the same
  process committed a request of the cluster, or the cancel of one the
  agent was given; `Quiet(mark)` when the hold ran out; `Fenced` for a
  session that is not the active one. It is the smallest change that keeps
  the rule above: a stream from the hub would have been the first one, and
  a long-held `ApplyPoll` would have mixed the offer, with its checks and
  its writes, into a call that waits.
- **The word carries nothing.** No id, no state, no intent: a mark only.
  On a word the agent makes the call its next poll would make, `ApplyPoll`
  when it runs nothing, the report of its run when it runs one, so every
  check of those calls still holds and a hub that words falsely can make
  the agent ask more often (at most once a second), nothing else.
- **Lost words are harmless; a word between waits is kept.** The poll
  stays as it was. The mark (a random number of the hub's process and a
  sequence) lets the hub answer at once a wait that missed a word since
  its last answer; repeated words are one word; a mark of another process
  is not trusted. Words live in one process: a hub whose API runs in
  another process tells nobody, and its agents are served by the poll.
- **Mixed versions by a capability.** The session says `apply_wait` when
  the hub takes the call; the agent asks only then, in the manage mode. An
  older agent never asks and is served by its poll; an older hub never
  says it, and one that answers "unimplemented" is not asked again in that
  session. Nothing is needed from the agent in its Hello: the hub sends
  nothing an agent did not ask for.
- **Outside the model.** A wait reads the session's record, writes
  nothing and is not heard by the session timer, so the protocol's model
  ([ADR-0033](0033-agent-link-protocol.md)) is unchanged and was not run
  again.

## Consequences

- A request is taken, and a cancel reaches its run, about a second after
  the commit on a hub that runs the API and the link together (`--role
  all`, the default); the stand's apply test measures it.
- Each manage agent holds one call open at the hub most of the time, one
  goroutine on each side, and the hub holds at most one wait per cluster.
  Each wait goes on a connection of its own that ends with it (about one
  TLS handshake per agent every ten seconds): on the shared connection the
  held stream kept that connection from ever being idle, so a renewed
  certificate and the agent's disconnects never took effect on it.
- A hub process that runs the link without the API does not say
  `apply_wait`.
- A hub split by roles gains nothing until words cross processes (through
  the store or a bus); stated in the documentation.
