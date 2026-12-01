# 0064. The agent says its version in its Hello; the cluster shows it with every snapshot of the session

Date: 2026-11-26

Status: accepted. Refines [ADR-0033](0033-agent-link-protocol.md) and
[ADR-0040](0040-agent-process.md).

## Context

The API promises a connected cluster's agent version, "from its last
report", and the console shows it on the cluster's summary, in the list
and in the attach wizard. Nothing on the agent link carried it: a cluster
attached through the link always showed no version. The agent knows its
version (set at build time); the hub can read nothing of it from the
agent's certificate or from a snapshot, which describes machines.

## Decision

- `HelloRequest` gains `agent_version`. The agent sends its version only
  when it has the form Talos prints its own version in (`v0.2.0`,
  `v0.2.0-3-gabc1234`, `-dirty`), which has no part of free text; a build
  without such a version (a development build, a Go pseudo-version) sends
  none.
- The hub takes a version of another form as none: the `Hello` is granted
  as it would be without it, and nothing of the version is kept or logged.
  A field that is only shown must not cost the observation. The hub's
  report check holds the stored version to the same form as a backstop.
- The process that granted a session remembers what its `Hello` said and
  writes it with every snapshot the session publishes: a version, or none
  when the `Hello` said none, which clears the one shown before. A hub that
  started again takes the chunks of the session in its store without a
  `Hello` of its own; it does not know the version, and the one shown
  before stays until the agent's next `Hello`.
- Nothing in the protocol model changes: the field is data, like the
  session's flags.

## Consequences

- A hub of this version shows the version of agents of this version; an
  older agent says none and shows none. An older hub ignores the field.
- An agent whose version has another form shows none rather than free text
  in the store, and is observed as before.
- The version shown can be absent when the session was granted by a hub
  that did not know the field (agents upgraded before the hub), or absent
  or stale when the hub restarted between an agent's `Hello` and that
  session's first published snapshot. It stays so until the agent's next
  `Hello` (after a pod restart, a new Lease term, a new stream or a
  Fenced answer), which may be days away.
  Keeping the said version with the session's row in the store would
  close this; it is not built.
- The version is the agent's word, like the rest of its report: a holder
  of its key can claim any version of the form.
