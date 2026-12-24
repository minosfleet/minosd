# 0111. Upgrade requests of kind kubernetes: the contract, the hub's rules and its targets; image fields only, the manifests left to talosctl

Date: 2026-12-06

## Context

Owners want Kubernetes upgraded from the hub too. `talosctl upgrade-k8s`
moves each machine's image fields (kubelet; on a control plane apiserver,
controller manager, scheduler) one machine at a time, then syncs the
bootstrap manifests. A stand trial moved a minor by image fields alone, the
manifests left within the skew policy until a later sync. The Talos
machinery knows the Kubernetes versions each Talos minor supports;
Kubernetes publishes each minor's newest stable patch at
`https://dl.k8s.io/release/stable-1.N.txt`.

## Decision

- `UpgradeKind` gains `kubernetes`; `toVersion` is the Kubernetes version.
  `schematic`, `schematicOverride` and `allowTwoControlPlanes` are refused
  for it (`talosOnly`).
- Image fields only; the sync stays the owner's `talosctl upgrade-k8s`.
- The agent says `upgrade_kubernetes`; until then creates are refused
  (`agentCannotUpgradeKubernetes`).
- The hub's rules from the view (422): `versionsUnknown`, `wouldDowngrade`,
  `skipsMinor` (beyond the next minor of the lowest running version),
  `talosNotSupported`, `controlPlanesFirst`.
- `GET .../upgrade-targets?kind=kubernetes` gives at most two versions, the
  newest patch of the running and the next minor; `notChecked` adds
  `removedApis`, `removedFlags`, `imageSignatures`.
- The hub reads the markers when first needed (`--kubernetes-release-url`),
  bounded, kept an hour; an offline hub lists versions in its versions file.

## Consequences

- The cluster runs the new version with old manifests until the owner
  syncs them.
- One new outbound request to `dl.k8s.io`, hourly at most per minor.
- The cluster is judged as a whole: a machine more than a minor behind must
  be brought along outside minosd first.

Later: [0113](0113-kubernetes-upgrade-engine.md): the agent's engine is
built; removed APIs are checked by nobody, as removed flags.

Later: 2026-12-07, [0115](0115-kubernetes-manifests-sync.md): a request
ends with the manifests sync, done by the agent;
[0116](0116-kubernetes-image-signatures.md): the agent checks the images'
signatures first.

Later: 2026-12-25: `talosNotSupported` judges every machine of the cluster,
reached or not, as the version rules do and as the agent does before it
changes a machine. Before, the hub took a request for the control planes
alone that the agent then refused for a worker's Talos. A Talos before 1.13
is refused by it too: the agent does not upgrade Kubernetes there.
