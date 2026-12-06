# 0103. Upgrade targets: the versions a request may name, with the hub's checks

Date: 2026-12-04

Status: accepted. Builds on [ADR-0100](0100-upgrade-requests.md) and
[ADR-0094](0094-member-host-names-in-clear.md).

## Context

An owner who upgrades Talos chooses a version first: one the machines can
step to, whose tables support the Kubernetes the cluster runs, at a time
when etcd is healthy and nothing else runs on the cluster. The console's
upgrade wizard needs that list and those checks before a request is made,
and `minosctl` and a Terraform provider need the same, so they are an API
read.

Talos publishes no signed list of its versions. The image factory serves
one (`GET /versions`, a JSON array of version strings, pre-releases
included), anonymously, and a self-hosted factory has the same API. Which
step a version takes from which, and which Kubernetes it supports, are
tables compiled into the Talos machinery (`compatibility`), which the hub
already links.

## Decision

- **A read** `GET /clusters/{clusterId}/upgrade-targets`, for the
  cluster's viewers like its health. It lists the stable versions of the
  hub's list that are newer than the oldest version a machine runs (all of
  them when no machine's version is known), newest first, at most 100,
  each with its relation (`patch`, `nextMinor`, `other`), whether it is
  the newest of its minor, and five checks, each a result (`pass`,
  `warn`, `fail`, `unknown`), a word of a closed list and, where it says
  so, a count of machines:
  - `path`: every machine's step, by the machinery's `UpgradeableFrom`; a
    machine on a newer version fails it (`wouldDowngrade`), since the
    tables allow a downgrade;
  - `kubernetes`: every machine's kubelet version, by `SupportedWith`;
  - `etcd`: the members of the cluster's view, healthy, voting and one per
    control plane; one or two control planes is a warning;
  - `agent`: the setting `apply`, the manage mode and the agent's word that
    it runs upgrade requests, in the order a create refuses them;
  - `open`: an upgrade request, apply request or agent update unfinished.
- **A view of an earlier time is not judged:** while the attachment is not
  `connected`, `path`, `kubernetes` and `etcd` are `unknown`
  (`viewNotCurrent`), and the answer carries the view's `observedAt`.
- **A version newer than the machinery knows** is listed with `path` and
  `kubernetes` `unknown` (`targetUnknown`), never `pass`. The tables have no
  call that says which minors they know: a minor is known when its table
  takes the step from the version itself.
- **What the hub does not check** is said in every answer (`notChecked`:
  the installer of each machine's schematic with its signature, and
  disruption budgets): the agent checks the first for the whole request
  before any machine changes, and a blocking budget stops the rollout.
- **The list** comes from the factory (`--talos-factory-url`, by default
  `https://factory.talos.dev`), read by the hub, at most 1 MiB and 10,000
  entries within 10 s, at the first read (never at the hub's start), kept
  for an hour. One read is in flight at a time, shared by its callers, on a
  context of its own: a caller that goes away is never counted as a
  failure. A failed read, or a list without a stable version, answers the
  last good copy, marked `stale`, is logged once, and the factory is not
  asked again for a minute. A redirect is followed only to the same scheme
  and host. An offline hub reads a file of the same shape
  (`--talos-versions-file`), checked when a process that serves the API
  starts and read again when it changes. Pre-releases and entries that are
  not versions are dropped. With no list and no copy the read answers 502
  with a problem of its own (`versionList`), never 500.
- **Nothing is asked of the cluster and nothing is stored:** the machines,
  their versions and etcd come from the view the hub already holds.

## Consequences

- The hub makes one new outbound request, to the factory, once an hour at
  most; a hub without a way out is given the file.
- The checks are as fresh as the cluster's view and as the hub's
  machinery: a hub built before a Talos minor shows it `unknown` until it
  is updated. The agent checks path, Kubernetes and etcd again with its own
  tables before it changes any machine.
- The list is the factory's: the hub does not check that a version has an
  installer for each machine's schematic.

Later: 2026-12-06, `?kind=kubernetes` lists Kubernetes versions from the Kubernetes release markers or the versions file ([ADR-0111](0111-kubernetes-upgrade-requests.md)).
