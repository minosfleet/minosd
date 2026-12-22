# 0182. An agent that cannot read its cluster says so

Date: 2026-12-18

## Context

The hub's attachment state ages from the agent's last snapshot. An agent
that talks to the hub but cannot read its cluster (Talos unreachable,
no machine listed) sends nothing, so the hub said "Agent offline" and
the console sent the owner to check pods that were running.

## Decision

- The link gains `ReadFailed`: epoch, stream and a reason from a closed
  list (`talosUnreachable`, `noMachinesListed`, `noDigestKey`,
  `readFailed`). Nothing of the error's text or of the cluster is sent.
  The agent sends it when a read fails, then once a period while reads
  keep failing, and at once when the reason changes; only to a hub whose
  session says it takes it.
- The hub keeps the word in a cache table beside the last view; the
  next snapshot deletes it. The word counts as hearing the agent, so the
  attachment state (connected, stale, disconnected) runs from the newer
  of the snapshot and the word.
- The API shows `attachment.readFailure {reason, since}` while the
  newest word is a failure; the reason enum is open.
- The console shows "Cannot read" with the reason, since when and the
  last view, shows what the agent sent before as last known, and names
  a next step per reason.

## Consequences

- An owner is sent to the cause, not to the agent's pods.
- A view shown beside "Cannot read" is never taken as current; upgrade
  checks still read freshness from the snapshot alone.
- An older agent says nothing, and its cluster still ages into offline.
- A stand scenario blinds the agent with a Talos ingress rule on port
  50000 and holds the hub to connected with a reason.

Later: 2026-12-22: `readFailed` is also said when the cluster was read and
its snapshot cannot reach the hub's view: refused by the hub for its size or
its content, or not sent because one object is larger than a chunk. The
agent's log says which. The word is said once a period until the hub takes
a snapshot.
