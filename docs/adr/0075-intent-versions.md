# 0075. Every saved version of a cluster's intent is kept, the newest 100, read-only through the API

Date: 2026-11-27

## Context

The intent's version number grew with each save, but only the current text
was kept: once replaced, nobody could say what was asked before, by whom,
or which version an apply request applied. Kubernetes keeps ten Deployment
revisions, Argo CD a numbered sync history, Terraform numbered state
versions; a pruned record cannot be read or returned to.

## Decision

- Every save that gives a new version writes an immutable row in the same
  transaction: cluster, version, text, digest, author, time. The newest 100
  per cluster are kept, trimmed in the same transaction. Deleting the intent
  keeps them; deleting the cluster removes them.
- Read-only in the API: `GET /clusters/{clusterId}/intent/versions` lists
  them without text, newest first; `.../versions/{version}` reads one with
  its text; a trimmed one is 404.
- Readers are the intent's; a kept text this hub now refuses is served
  without text and digest, with its refused parts.
- No diff operation: clients compare.

## Consequences

- Up to 100 texts per cluster, 25 MiB at worst.
- The table is minosd-owned, a record of what the owner asked; it is not
  the cluster's configuration.
- Versions beyond 100 are gone; owners keep longer records themselves.

Later: a version also holds the targeted layers
([0076](0076-targeted-intent-layers.md)).

Later (2026-12-22): the last two versions an apply left a machine holding
are kept beside the newest 100. A hundred saves without an apply had pushed
them out, and with them the way back that
[0082](0082-revert-of-an-apply.md) gives.
