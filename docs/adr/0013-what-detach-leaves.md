# 0013. Detach leaves what Talos itself creates for its feature, and says so

Date: 2026-11-21

## Context

Attach switches on "Talos API access from Kubernetes" on control planes
(a field on Talos 1.13, the document `KubeTalosAPIAccessConfig` from 1.14).
Run by hand on 1.13.12 and 1.14.5 and compared with a snapshot before
attach: Talos then creates the CRD `serviceaccounts.talos.dev` with its
APIService, the Service `default/talos` with its EndpointSlices and an
IPAddress, and a key in `kube-system/talos-bootstrap-manifests-inventory`.
Switching the feature off removes none of them. A patch through the Talos
API also drops comments from the stored configuration.

## Decision

- The attach inventory lists these as "created by Talos when the feature is
  on; stays after detach".
- The attach and detach check compares the state after detach with the
  snapshot and allows exactly these items, the IPAddress by kind.
- Machine configuration is compared parsed; the README states the limit.

## Consequences

- Detach is not an empty difference, and the project does not pretend it is.
- An owner's comments in the stored configuration are lost on attach.
- A CRD removed by hand is not created again while Talos's record says it
  exists ([0026](0026-attach-with-the-owners-tools.md)).

Later: the configuration after detach is the one before in form too
([0030](0030-attach-records-what-the-feature-was.md)); the owner's next
`talosctl upgrade-k8s` with the feature off removes the CRD and its record
key together (seen on 1.14.6, 2026-12-06).

Later: 2026-12-29, on Talos 1.15 Talos's API access from Kubernetes is not
switched on; detach leaves only what
[0262](0262-attach-and-detach-write-the-agents-documents.md) lists.
