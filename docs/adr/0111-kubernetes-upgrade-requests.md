# 0111. Upgrade requests of kind kubernetes: the contract, the hub's rules and its targets; image fields only, the manifests left to talosctl

Date: 2026-12-06

Status: accepted. Builds on [ADR-0100](0100-upgrade-requests.md) and
[ADR-0103](0103-upgrade-targets.md); the agent's engine for this kind is
not built yet.

## Context

An upgrade request upgrades Talos. Owners also want Kubernetes upgraded
from the hub. On Talos, `talosctl upgrade-k8s` does two things: it moves
the image fields of each machine's configuration (the kubelet, and on a
control plane the apiserver, controller manager and scheduler) one
machine at a time, and then syncs the bootstrap manifests (kube-proxy,
CoreDNS, the network and its RBAC) into the cluster. A trial on a stand
moved a cluster a minor by the image fields alone: the control plane and
kubelets came up healthy on the new version, and the manifests stayed as
they were, within Kubernetes's skew policy, until a later `talosctl
upgrade-k8s --to` of the same version synced them and restarted nothing.
The sync needs a reading of what Talos renders for the cluster and an
admin kubeconfig, which the agent never reads; it also prunes what Talos
no longer renders.

The Talos machinery carries, per Talos minor, the Kubernetes versions it
supports. Kubernetes publishes, per minor, the newest stable patch as one
line of text (`https://dl.k8s.io/release/stable-1.N.txt`), the files
`kubeadm` reads for its version labels; a minor with no stable release
answers 404.

## Decision

- **The same resource, a new kind.** `UpgradeKind` gains `kubernetes`;
  `toVersion` is the Kubernetes version. The options are those of kind
  `talos`; `schematic`, `schematicOverride` and `allowTwoControlPlanes:
  true` mean nothing for it (nothing is installed, no machine reboots)
  and are refused (`talosOnly`). The store enforces both the kind and the
  absence of those options.
- **Image fields only.** A request of this kind changes the image fields
  of each machine; the manifests sync stays the owner's `talosctl
  upgrade-k8s --to <toVersion>`, said in the contract and the docs. No
  field says "manifests not synced": the kind and `done` say it.
- **The agent's word.** The agent's Hello gains `upgrade_kubernetes`,
  bound to the session like the word for a named schematic. No agent of
  this release says it: the hub refuses every create of the kind with the
  conflict `agentCannotUpgradeKubernetes`, and never offers a request of
  the kind to a session that has not said it, also as a takeover.
- **The hub's rules from the view** (422): `versionsUnknown` when the view
  is not current, names no control plane (the hub writes role worker for a
  machine whose role it cannot tell, so the apiserver's version cannot be
  told), or a machine's Talos or kubelet version, or the version
  of a control plane's apiserver, controller manager or scheduler (all
  ready) is not known; `wouldDowngrade`; `skipsMinor` (more than one minor
  after the lowest version the cluster runs, over every kubelet and those
  components); `talosNotSupported` (by the machinery's tables, for every
  machine the request reaches; a Talos newer than the tables is refused
  too); `controlPlanesFirst` (a list of machines that leaves out a control
  plane not yet on the version).
- **Targets of the kind.** `GET .../upgrade-targets?kind=kubernetes`
  (default `talos`) answers the same model with `kind`: at most two
  versions, the newest patch of the next minor and of the running one;
  never a later minor or a pre-release. `etcd` passes two control planes;
  `agent` needs the agent's word; `notChecked` adds `removedApis`,
  `removedFlags` and `imageSignatures`.
- **The source.** The hub reads the marker of each of the two minors when
  first needed (`--kubernetes-release-url`, default
  `https://dl.k8s.io/release`), keeps each for an hour, one read per minor
  at a time, 10 s and 64 bytes at most, a redirect only on the same host,
  and refuses a body that is not a stable version of the minor asked
  (`source: release`). An offline hub lists the versions in its
  `talos-versions-file`, which may now be an object `{"talos": [...],
  "kubernetes": [...]}`; the array form still works and gives no
  Kubernetes versions.

## Consequences

- The contract, the store and the link are ready for the agent's engine;
  until it is built, a Kubernetes upgrade is `talosctl upgrade-k8s`, and
  the API says so in its refusal.
- After a request of this kind the cluster runs the new version with the
  old bootstrap manifests until the owner syncs them. A sync after Talos
  API access was switched off prunes the CRD `serviceaccounts.talos.dev`;
  that is Talos's own behaviour, not something minosd does.
- The hub makes a new outbound request, to `dl.k8s.io`, at most once an
  hour per minor, only when someone reads the Kubernetes targets; an
  offline hub is given the file.
- The cluster is judged as a whole: `wouldDowngrade` and `skipsMinor`
  count machines a request does not reach, so a machine more than one
  minor behind the others cannot be moved by a request; the owner brings
  them within one minor of each other outside minosd first. Judging only the reached machines
  needs the skew rule (no kubelet newer than an apiserver) checked per
  request against the control planes left out; it waits for the agent's
  engine.
- The hub does not check flags the new version removed, removed APIs, or
  the images' signatures: `notChecked` says so.

Later: the agent's engine for the kind is built
([ADR-0113](0113-kubernetes-upgrade-engine.md)); objects of removed APIs
are checked by nobody in minosd, as removed flags.

Later: 2026-12-07, a request of kind kubernetes ends with the sync of the
bootstrap manifests, done by the agent as `talosctl upgrade-k8s` does it,
and is refused before any machine when a minor step's pre-checks fail
([ADR-0115](0115-kubernetes-manifests-sync.md)).

Later: 2026-12-07, the agent checks the images' signatures before any
machine changes, and `notChecked`'s `imageSignatures` is the agent's
([ADR-0116](0116-kubernetes-image-signatures.md)).
