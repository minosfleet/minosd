# 0037. The hub creates its link CA at its first start; the chart keeps it on the data volume

Date: 2026-11-23

## Context

[0035](0035-link-ca.md) put the CA key in one file the hub refuses unless it
is a regular file of its own user, mode 0600, and left open where the file
comes from. A Secret volume fails that check (symbolic links, the group's
read bit under `fsGroup`). A new CA is a new pin: every agent would refuse
the hub. Creating a
CA whenever loading fails would silently replace the fleet's trust root.

## Decision

- The hub creates its link CA only when neither file exists and the store
  records no CA, then loads it back before use.
- The store records the CA certificate's SHA-256 fingerprint before the CA
  is used; on later starts both files must exist and match, or the hub does
  not start and says how to restore or start over. The store's interface
  cannot change the record.
- In every other state the hub loads what is there or refuses, never
  creating a CA because one failed to load.
- The chart keeps both files on the data volume with
  `fsGroupChangePolicy: OnRootMismatch`, held by `make chart-check`; the
  link has its own Service and NetworkPolicy rule.

## Consequences

- A volume snapshot holds the fleet's key; a database backup alone does not.
- A store without its CA does not start; a first start killed between the
  files leaves a key to remove by hand.
- Not seen on a real PersistentVolumeClaim, only read in the kubelet's
  source; a volume that changes modes makes the hub refuse, never replace.

Later: the certificate is also kept in the store
([0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md)).
