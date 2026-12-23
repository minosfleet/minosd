# 0241. The lists of clusters say whose agent can be updated

Date: 2026-12-23

## Context

After the hub's upgrade its agents are a release behind until each is updated.
Only a cluster's attachment page said so: with many clusters nobody opens
every one. The first mock-up, an arrow beside the cluster's name, was read as an
update of the cluster itself.

## Decision

- The overview and the clusters list say "update agent" beneath the cluster's
  mode, the column that is about the agent. It leads to the attachment page,
  where the update is made: by a button in the manage mode, by attach in the
  observe mode. The overview's Versions card counts such clusters.
- It is said of a connected agent of an older release than the hub's, when the
  hub has an image for its mode. An agent that says its image must run one of
  the hub's repository, as the attachment page asks. A silent agent has another
  trouble first.
- It is no alert: an agent one release behind works.
- The console works it out from what the API gives already: the attachment, the
  hub's version, its agent images.

## Consequences

- An agent whose image comes from another repository than the hub's is not
  marked, though it may be older: the hub cannot update it.
