# 0081. A cluster's history: versions, applies and observed changes in one read-only feed, in words, without old values

Date: 2026-11-29

Status: accepted. Builds on [ADR-0075](0075-intent-versions.md),
[ADR-0067](0067-apply-requests.md) and
[ADR-0077](0077-intent-validation.md).

## Context

The hub keeps three records about a cluster that owners read together to
answer "what changed, where, when and by whom": the kept versions of its
intent ([ADR-0075](0075-intent-versions.md)), its apply requests
([ADR-0067](0067-apply-requests.md)), and the changes its agent observed in
the machines' configuration. Each had its own list; none said what changed
between two versions, or whether a change on a machine came through the hub
or past it (with `talosctl`, for example).

Paths such as `machine.certSANs` mean little to someone who does not know
Talos's configuration by heart. The configuration schema Talos publishes for
each line, already embedded in the hub for validation
([ADR-0077](0077-intent-validation.md)), describes each field.

Which values may leave the agent, beyond those the intent itself sets, is
not decided yet.

## Decision

- **One list, read-only.** `GET /clusters/{clusterId}/history`
  (`listClusterHistory`) gives the cluster's history newest first by
  default, paged by cursor like every list, filtered by kind (`version`,
  `apply`, `change`). Each entry is one of three shapes, told apart by
  `kind`. The feed is built from the three records at each read and stored
  nowhere. The same callers as the cluster read it: its viewers.
- **A saved version** lists the paths added, removed or changed against the
  kept version before it (`comparedWith`), the intent's own text first and
  then each targeted layer, with the value the new version sets when it is
  at most 200 bytes of JSON. Nothing is said when the version before is no
  longer kept (`pathsNotShown: previousNotKept`) or when this hub refuses
  either text (`refused`). Only the page's versions have their texts read.
- **An apply request** is its request as the request's own read gives it.
- **An observed change** groups the changes of one machine observed at one
  time, with their paths and no value. `throughMinosd` is true only when an
  apply request of the cluster sent that machine a configuration (its step
  was applying, confirmed, rolled back or failed) within the time from one
  minute before the step began to five minutes after it ended (now, when
  it has not ended): the agent's clock against the time of observation, and
  the agent's period between reports. True says a request could have made
  the change, not that it did.
- **Names in words.** A path is named by the first sentence of its
  description in the schema of the newest Talos line among the cluster's
  machines (the newest line the hub has when none is known), trimmed, at
  most 160 characters; the key of a map whose entries have no description
  of their own is named by the map and the key. No name: the path stands.
  Each line's schema is decoded once per process. Nothing else is taken
  from the schema: no default, example or enumerated value.
- **At most 100 paths per entry,** the rest counted in `pathsLeftOut`.
- **The console** shows the feed as a History tab of the cluster, after
  Intent: the time, the entry in words, and Text and "Diff with N" links
  that open the kept versions. The diff is a plain line diff made in the
  browser from two reads of kept versions; the hub has no diff operation.

## Consequences

- No old value and no value of an observed change is shown in this step:
  "changed" stands alone. Showing them waits for the decision on which
  values may leave the agent.
- The mark "not through minosd" is a judgement in time, not a proof: a
  change made by hand during an apply's step on the same machine is shown
  as through minosd, and a change the agent reports more than five minutes
  after a step ended is shown as past it.
- The names come from one line's schema; on a cluster with two lines a field
  that moved between them is named as the newer line names it, or not at
  all.
- Each read lists the cluster's kept versions, its requests and its
  observed changes, and reads the texts of at most two versions per version
  on the page. The records are bounded (100 versions, the kept changes), so
  the cost per read is bounded too.
- A text the browser compares can be 256 KiB per part; a pair too long to
  compare there says so instead of freezing the tab.
