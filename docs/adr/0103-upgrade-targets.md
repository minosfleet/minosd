# 0103. Upgrade targets: the versions a request may name, with the hub's checks

Date: 2026-12-04

## Context

An owner upgrading Talos first chooses a version the machines can step to,
whose tables support the running Kubernetes, while etcd is healthy and
nothing else runs. The wizard, `minosctl` and a provider need that list and
those checks: an API read. Talos publishes no signed list; the image factory
serves one (`GET /versions`). The step and Kubernetes tables are compiled
into the Talos machinery the hub links.

## Decision

- `GET /clusters/{clusterId}/upgrade-targets`, for viewers, lists stable
  versions newer than the oldest a machine runs, newest first, at most 100,
  each with its relation (`patch`, `nextMinor`, `other`) and five checks
  (`pass`, `warn`, `fail`, `unknown`, with a word and a machine count):
  `path` (the machinery's `UpgradeableFrom`; a newer machine fails
  `wouldDowngrade`), `kubernetes` (`SupportedWith`), `etcd` (healthy, one
  member per control plane), `agent` (as a create refuses), `open` (another
  request unfinished).
- While the attachment is not `connected` the cluster checks are `unknown`
  (`viewNotCurrent`). A version newer than the machinery knows is `unknown`
  (`targetUnknown`), never `pass`.
- Every answer says what the hub does not check: the installer's signature
  and disruption budgets, which are the agent's.
- The list comes from the factory (`--talos-factory-url`), read at the first
  request, bounded, kept an hour, one read in flight; a failure answers the
  last good copy marked `stale`. An offline hub reads `--talos-versions-file`.
  With neither the read answers 502 (`versionList`).
- Nothing is asked of the cluster or stored.

## Consequences

- One new outbound request, at most hourly.
- A hub built before a Talos minor shows it `unknown`; the agent checks
  path, Kubernetes and etcd again before any change.

Later: 2026-12-06, [0111](0111-kubernetes-upgrade-requests.md):
`?kind=kubernetes` lists Kubernetes versions.

Later: 2026-12-23: a version newer than the machinery knows fails `path`
(`targetUnknown`, no longer `unknown`), and so does `kubernetes` of kind
kubernetes where a machine's Talos is: the agent holds the same tables and
refuses the request, so offering the version misled. Talos 1.15.0 stood in the
factory's list within the hour of its tag. The console says that a newer
minosd is needed.
