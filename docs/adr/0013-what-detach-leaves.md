# 0013. Detach leaves what Talos itself creates for its feature, and says so

Date: 2026-11-21

## Context

Attach switches on "Talos API access from Kubernetes" on the control-plane
machines: on Talos 1.13 it is the field
`machine.features.kubernetesTalosAPIAccess`, from 1.14 a document of its
own, `KubeTalosAPIAccessConfig`. Attach and detach were run by hand on
local clusters (v1.13.12 and v1.14.5), and the cluster after detach was
compared with a snapshot taken before attach. When the feature is on, Talos
creates:
- the CRD `serviceaccounts.talos.dev`, with the API server's local
  APIService for it;
- the Service `default/talos`, with its EndpointSlices and an IPAddress
  object that is allocated anew on each attach;
- a key in the ConfigMap `kube-system/talos-bootstrap-manifests-inventory`.

Switching the feature off removes none of them, and the Talos code has no
path that would. Any patch through the Talos API also rewrites the stored
configuration file: comments are lost and empty lists are added.

## Decision

- The attach inventory is to list these items under "created by Talos when
  the feature is on; stays after detach".
- The attach and detach check is to compare the state after detach with
  the snapshot before attach and allow exactly these items. The IPAddress
  is named by its kind, not by its address.
- Machine configuration is compared parsed, not as bytes.
- The README is to state this as a limitation.

## Consequences

- Detach is not an empty difference, and the project does not pretend it
  is. The objects can be removed by hand; the ConfigMap key cannot without
  editing an object Talos owns.
- An owner who keeps comments in the stored machine configuration loses
  them on attach, and restores them by hand if wanted.
- Decided, not built yet: there is no inventory, no check and no
  limitations section yet.

Later: the inventory, the check and the limitations exist
([docs/attach.md](../attach.md), `make stand-check`). One sentence above
needs a warning: the CustomResourceDefinition can be removed by hand, but
Talos never creates it again while its record says it did, so the feature
cannot be used a second time until that record is corrected
([ADR-0026](0026-attach-with-the-owners-tools.md)).

Later ([ADR-0030](0030-attach-records-what-the-feature-was.md)): the
configuration after detach is the one before attach also in its form, for
example an explicit `enabled: false`; the check compares it for a
configuration that does not mention the feature and for one that switches
it off.

Later (2026-12-06): the remains stay until the owner's next `talosctl
upgrade-k8s` with the feature off, which deletes the CustomResourceDefinition
and its key in Talos's record together (its manifests sync prunes what
Talos no longer renders); seen on Talos 1.14.6. Talos's record stays
true, unlike after a deletion by hand.
