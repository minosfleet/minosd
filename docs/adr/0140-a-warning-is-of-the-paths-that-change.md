# 0140. A warning is of the paths that change

Date: 2026-12-12

## Context

The hub named the warnings of every path the intent sets. An imported
text, which changes nothing on the machines, still asked to acknowledge
"the kubelet restarts" for fields the machines already held, while the
apply page listed only the paths that differ. The agent already judges
each changed path on its own and refuses a word the request did not
acknowledge.

## Decision

- The warnings an apply request must acknowledge, and those the intent's
  read shows, are of the paths that change: a path every machine of the
  request holds, as the agent's current reports of this version say,
  carries none.
- Without a current report of every machine of the request (none yet,
  another version, or older than ten minutes) every path counts, as
  before. A removal always counts.
- The paths the manage mode never applies are still named and refused
  for every path the text sets.

## Consequences

- A report that went stale between the read and the run can only make
  the agent refuse a machine (`warningNotAcknowledged`); it never lets a
  warning pass unasked.
- The intent's warnings change as the agent's reports come in.

Later: 2026-12-13. A version not compared yet is judged on the current
reports of an earlier version too, for the documents both versions set
alike (every part, identity, path and value); the hub knows no
machine's configuration, and Talos replaces some sections whole, so a
path is never judged apart from its document. A path the earlier report
does not name counts as changing.
