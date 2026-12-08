# 0064. The agent says its version in its Hello; the cluster shows it with every snapshot of the session

Date: 2026-11-26

## Context

The API promises a connected cluster's agent version "from its last
report", and the console shows it, but nothing on the link carried it: a
cluster attached through the link showed no version. The agent knows its
build version; the hub cannot read it from the certificate or a snapshot.

## Decision

- `HelloRequest` gains `agent_version`, sent only in the form Talos prints
  its own versions (`v0.2.0`, `v0.2.0-3-gabc1234`, `-dirty`); a development
  build sends none.
- The hub takes any other form as none and grants the `Hello` as without it;
  nothing of it is kept or logged. The report check holds the stored
  version to the same form.
- The process that granted a session writes the said version with every
  snapshot the session publishes; none clears the one shown before. A
  restarted hub keeps the shown version until the agent's next `Hello`.
- The protocol model is unchanged: the field is data.

## Consequences

- An older agent shows none; an older hub ignores the field.
- After a hub restart the version can be absent or stale until the next
  `Hello`, possibly days; keeping it with the session row would close that
  and is not built.
- The version is the agent's word.
