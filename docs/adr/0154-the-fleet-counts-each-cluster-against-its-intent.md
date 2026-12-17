# 0154. The fleet counts each cluster against its intent

Date: 2026-12-14

## Context

The fleet overview said "Nothing needs attention" while a cluster's
intent was invalid on both its machines, or differed from them. Only the
cluster's own page read the comparison, path by path, with a request of
its own. The overview reads one list of clusters and nothing per
cluster, so it could not know. Health and configuration answer different
questions: a healthy cluster can still be one whose next apply would be
refused.

## Decision

- A cluster read, alone or in the list, carries `observed.intent`: its
  machines counted by the worst state of their paths against the current
  intent (invalid, differs, absent, matches), and those not compared,
  with the time of the newest comparison. Counts only, never a value or
  a path. Absent when the cluster has no intent.
- The hub counts them at each read, for the clusters of the page, from
  the reports it already keeps, in a transaction of its own; the text is
  judged outside it, as for every intent read.
- The console raises "Configuration invalid" (critical) or "Differs from
  the intent" (warning) from these counts, on the fleet and on the
  cluster's page alike, with a link to the configuration. Of one
  severity, health and the agent come before the configuration.
- A read-only addition to the contract: no client is broken.

## Consequences

- The overview and the cluster's page say the same, from one rule.
- A list of clusters costs a few more reads per cluster of the page that
  has an intent (its intent and layers, its reports, its machines), and
  after a start of the hub the first list judges each distinct text once.
- A cluster whose intent or reports cannot be read gets no counts, and
  the hub logs it; the read of the clusters does not fail for it.
- A version saved and not yet applied counts as it compares: its nodes
  differ until the apply. A calmer word for that case would need the
  apply's state in the list as well; not done.

Later: a machine on which a declared path is absent counts with those that
differ in "Differs from the intent" (2026-12-17): the Configuration page
already counted it so, and the fleet said "nothing needs attention" of a
saved value no machine had.
