# 0075. Every saved version of a cluster's intent is kept, the newest 100, read-only through the API

Date: 2026-11-27

Status: accepted. Refines [ADR-0057](0057-cluster-intent.md).

## Context

The intent of a cluster ([ADR-0057](0057-cluster-intent.md)) has a
version number that grows with each save that changes its text, but the hub
kept only the current text. Owners asked what they had asked for before,
when, and by whom, and which version an apply request
([ADR-0067](0067-apply-requests.md)) applied; once the text was replaced,
nothing could answer.

Comparable tools keep a numbered, immutable record per revision and bound
how many: Kubernetes keeps the revisions of a Deployment as ReplicaSets,
ten by default (`revisionHistoryLimit`), and `kubectl rollout history`
reads them; Argo CD keeps a numbered history of what it synced; AWS
AppConfig keeps numbered hosted configuration versions; Terraform keeps
numbered state versions. A pruned record means that revision cannot be read
or returned to.

## Decision

- **Kept.** Every save that gives the intent a new version (a create, and a
  replace with another text) writes a row in the same transaction: the
  cluster, the version, the text, its digest, who saved it and when. A row
  is never changed. The newest 100 versions of each cluster are kept,
  trimmed in the same transaction, so the current one is always among
  them. Deleting the intent keeps its versions (its numbering already
  outlives it); deleting the cluster removes them. The migration copies each
  current intent in as its first kept version.
- **Read-only in the API.**
  `GET /clusters/{clusterId}/intent/versions` lists them, newest first,
  paged by cursor like every list, without their text;
  `GET /clusters/{clusterId}/intent/versions/{version}` reads one with its
  text. An unknown version, and one trimmed away, is 404. A Terraform
  provider would read them as a data source.
- **Read like the intent.** The same callers read them: viewers of the
  cluster. A kept text this hub refuses (a later hub, or a later Talos
  machinery, refuses what an earlier one kept) is served without its text
  and its digest, with its refused parts, by the same check as the
  intent's read; in the list, only the page's texts are judged.
- **No diff operation.** Comparing two versions is presentation: a client
  reads both and shows the difference.

## Consequences

- The store holds up to 100 texts per cluster, each up to 256 KiB: 25 MiB
  per cluster at worst, far less in practice, since texts are small.
- The table is minosd-owned: a record of what the owner asked the hub for.
  It is not the cluster's configuration: what was applied lives in the
  cluster, and a lost store loses only this record, as it loses the audit
  log.
- A version beyond the newest 100 cannot be read or returned to. Owners
  who want a longer record keep their texts where they keep their own
  records.
- The versions are read-only; there is no delete of one version. A text
  saved by mistake stays among the kept ones until it is trimmed or the
  cluster is deleted.

Later: 2026-11-27. A kept version also holds the targeted layers the intent
had, read with the version; a version saved by a write of a layer has the
same text as the one before it ([ADR-0076](0076-targeted-intent-layers.md)).
