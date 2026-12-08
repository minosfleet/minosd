# 0003. A layer over the clusters, not the store of their configuration

Date: 2026-11-20

## Context

If minosd is lost or abandoned, every cluster must stay fully working and
manageable. Managers that keep a cluster's configuration and secrets become
the place without which it cannot be changed or recovered. Owners still
want one place to send configuration through.

## Decision

- The truth about a cluster is the cluster. No API client is the source of
  truth, and neither is minosd; where the owner keeps intent is theirs.
- Configuration enters through the API; the agent pulls it and applies it
  over the cluster's own; what is applied lives in the cluster.
- What travels carries no cluster secrets. The one exception is a fresh
  machine's first configuration ([0004](0004-secrets-of-created-clusters.md)).
- minosd keeps a delivery copy, marked as such; a fresh minosd reads the
  applied configuration back on attach.
- Drift, `talosctl` changes included, is shown as a difference; reporting
  or re-applying is the owner's setting, "report" by default. `talosctl`
  stays a full tool.
- minosd is never a required hop: not the API endpoint, not the key server,
  not the discovery service.
- The database holds only minosd's own records, delivery copies and a
  rebuildable status cache.

## Consequences

- Losing the database loses only changes not yet delivered.
- Every API operation but the first configuration refuses key material; a
  wipe-and-reattach scenario gives the same view; a schema test refuses
  unmarked tables; a scan after an end-to-end run finds no key material.

Later: table marks in [0020](0020-storage.md).
