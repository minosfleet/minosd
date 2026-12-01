# 0003. A layer over the clusters, not the store of their configuration

Date: 2026-11-20

## Context

If minosd is lost or abandoned, every cluster must stay fully working and
manageable. Managers that keep a cluster's configuration and secrets become
the place without which the cluster cannot be changed, recovered or moved.
At the same time, owners want one place to send configuration through, from
the web interface, from `minosctl`, and one day from Terraform.

## Decision

- **The truth about a cluster is the cluster itself.** No client of the API
  is the source of truth, and neither is minosd. Where the owner keeps their
  own record of intent (Git, files, Terraform) is the owner's business.
- **Configuration travels through minosd.** It enters through the API; the
  cluster's agent pulls it and applies it on top of the cluster's own
  configuration. What is applied lives in the cluster.
- **What travels carries no cluster secrets:** versions, network and machine
  settings, extensions, patches. CA keys, tokens and the secrets bundle of a
  running cluster never leave it. The one exception is the first
  configuration of a fresh machine
  ([ADR-0004](0004-secrets-of-created-clusters.md)).
- **What minosd keeps is a delivery copy:** the last version handed to it,
  marked as such. A fresh minosd reads the applied configuration back from
  the cluster on attach. A change entered and not yet delivered is the only
  thing a lost minosd takes with it.
- **Drift is highlighted.** A change made by hand, `talosctl` included, is
  shown as a difference from the delivered configuration. Whether minosd
  only reports it or re-applies its own configuration is the owner's
  setting per cluster; "report" is the default.
- **`talosctl` stays a full management tool.** minosd takes nothing away
  from the standard tools.
- **minosd is never a required hop:** not the Kubernetes API endpoint, not
  the only way to run `kubectl` or `talosctl`, not the key server for disk
  encryption, not the discovery service.
- Besides delivery copies, the minosd database holds only what belongs to
  minosd: users and access rules, attachment records, policies the owner
  gave it, the audit log, job history, and a status cache that can be
  rebuilt from the clusters.

## Consequences

- Deleting the minosd database loses nothing the clusters cannot give back,
  other than changes not yet delivered.
- Decided, not built yet, with its checks: every API operation except the
  first-configuration one refuses configuration that contains key
  material, with a test; a scenario wipes the database, re-attaches the
  clusters and gets the same view; a schema test fails on a table that is
  not marked as a delivery copy, a cache or minosd's own; a scan of the
  database and logs after an end-to-end run finds no key material.
- Delivering configuration is not in the first release
  ([ADR-0009](0009-first-release-observes.md)).

Later: how tables are marked is decided in [ADR-0020](0020-storage.md).
