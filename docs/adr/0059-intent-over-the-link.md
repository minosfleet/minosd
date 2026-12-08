# 0059. The intent reaches the agent over its link, and the comparison comes back the same way

Date: 2026-11-25

## Context

[0057](0057-cluster-intent.md) put the comparison in the agent and left open
how the intent reaches it and the result returns. The agent holds one
credential towards the hub, its link certificate; a second one would be one
more thing to guard and remove.

## Decision

- Two new unary calls made by the agent: `Intent` reads its own cluster's
  intent (text, version, digest) or "none"; `IntentReport` sends, per
  machine, the version compared against, the Talos version and, per path,
  document, path and state, with a fixed message for `invalid`; never a
  value.
- Both are held as a chunk is: only the active session of the active
  binding is answered.
- The hub checks a report whole: the current version (older answers "the
  intent changed"), a machine in the current view, exactly the intent's
  paths, the four states, messages only in fixed forms.
- An equal report writes nothing; the newest report per machine is kept as
  a cache and goes with the intent.
- The agent compares after each published snapshot, reading through the
  Talos reader it already has. Validation errors count only when the intent
  adds them; a path whose patch changes nothing is `matches`.
- A machine that cannot be compared is reported "not compared".

## Consequences

- Nothing new in the cluster; the observe agent still has no write call; a
  leak probe test plants markers in every owner-set string on both lines.
- An operator can learn a non-secret value by trying values, as they could
  read it in the hub's view.

Later (2026-11-26): a value Talos's merge takes whole (`merge:"replace"`
fields, `extraArgs` values) is judged by equality, read from the
machinery's tags field by field and held by a test; image verification
rules can still read `matches` while applying would drop fields.
