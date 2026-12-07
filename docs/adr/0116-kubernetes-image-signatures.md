# 0116. The agent checks the signatures of the Kubernetes images an upgrade sets, before any machine changes; an image it cannot check is refused

Date: 2026-12-07

Status: accepted. Amends [ADR-0113](0113-kubernetes-upgrade-engine.md);
follows [ADR-0096](0096-agent-update.md) and
[ADR-0104](0104-upgrade-engine.md), which check the agent's own update and
the Talos installer the same way.

## Context

In the manage mode the hub chooses the code that runs in the cluster: an
agent update, a Talos installer, the Kubernetes images of an upgrade
request. The agent takes an update and an installer only when it has
checked their signatures itself, so that a compromised hub can put only
released code there. A Kubernetes request named its images by a tag in
whatever repository each machine's configuration held, and nothing was
checked.

The images upgrade-k8s moves are signed by their projects, keyless:

- The Kubernetes project signs `registry.k8s.io/kube-apiserver`,
  `-controller-manager`, `-scheduler` and `kube-proxy` in cosign's older
  form: a `sha256-<digest>.sig` tag of the image list's digest, one layer
  per signature, a simple-signing payload with the signature, the
  certificate and Rekor's signed entry timestamp in its annotations. Two
  layers hang off each list: the staging identity's, and the promoter's
  (`krel-trust@k8s-releng-prod.iam.gserviceaccount.com`, issuer
  `https://accounts.google.com`), whose payload names the image under
  `registry.k8s.io`. Checked on 24 lists of 1.36 and 1.37 on 2026-12-07.
  The registry's OCI referrers hold attestations (provenance, promotion
  records), not image signatures.
- Sidero Labs signs `ghcr.io/siderolabs/kubelet` with a Sigstore bundle
  under the referrers tag `sha256-<digest>` (ghcr.io has no referrers API),
  by `releasemgr-svc@talos-production.iam.gserviceaccount.com`. The tag's
  list carries no predicate type on its entries; the manifest it names
  does.
- sigstore-go reads no container signature by itself. Talos's own image
  verifier builds a Sigstore entity of a `.sig` layer; the same can be
  built as a version 0.1 bundle from sigstore-go's types.

## Decision

- **Before any machine changes**, after the other checks of the plan, the
  manage agent checks every distinct image the plan names, a field already
  at the target included: at a takeover such a field may run the target
  under a try the session taken over sent, which this session would keep,
  and a kube-proxy field at the target is what the manifests sync rolls
  out. It checks the kube-proxy image of every control plane the sync may
  read too: one the request leaves out, one done before a takeover, every
  one of a request that only syncs. A field's change applies only an
  image this run's check passed, and the sync refuses a rendered
  kube-proxy image the check did not pass (`imageRepositoryNotChecked`).
  So a machine already at the target whose image is of another repository
  refuses the whole request, and a request that only syncs needs the
  registries. The
  image must be of its field's repository:
  `registry.k8s.io/kube-apiserver`, `-controller-manager`, `-scheduler`,
  `registry.k8s.io/kube-proxy`, `ghcr.io/siderolabs/kubelet` (with or
  without `-fat` or `-slim`). It is resolved to its digest in that
  registry, and the digest's signature is checked offline against the
  Sigstore trusted root built into the agent: a signed certificate
  timestamp, a transparency log entry, the certificate valid at a time the
  root vouches for (the log's integrated time for the older form; that or
  a timestamping authority's for a bundle), and the identity exactly.
- **registry.k8s.io:** the `.sig` tag of the resolved digest, its layers
  each made into a version 0.1 bundle (the certificate, the log entry from
  the signed entry timestamp, a message signature over the payload; a chain
  annotation is not read); one layer must verify under the promoter's
  identity with a payload of type `cosign container image signature` that
  names exactly the digest and the image's repository. The referrers are
  not read.
- **ghcr.io/siderolabs/kubelet:** the bundles the image's referrers list
  (the API, or the `sha256-<digest>` tag), picked by their own manifests
  (an image signature's predicate type, the image as subject, one bundle
  layer); one must verify under Sidero Labs' identity as an in-toto image
  signature whose one subject is exactly the digest.
- **No override.** An image of another repository
  (`imageRepositoryNotChecked`), a tag the registry does not have
  (`imageNotFound`), no signature (`imageSignatureMissing`), none that
  verifies (`imageSignatureInvalid`), another identity's
  (`imageSignerOther`), the right identity's of another image
  (`imageSignatureOtherImage`) each refuse the whole request; the
  signature words end it `signatureRefused`, the others `refused`. A
  registry that does not answer is asked again every five seconds for up
  to a minute, each check bounded to 30 seconds, then refuses
  (`imageRegistryUnreachable`); a call-off during the check ends the
  request `canceled`. An override in the request was weighed and
  rejected: the hub relays the request, and a compromised hub could send
  it.
- Every read is anonymous and bounded: a `.sig` manifest at 64 KiB, named
  by a HEAD before it is read; a payload at 4 KiB; eight layers; a bundle
  at 64 KiB; four bundles, among at most eight referrers' manifests. A
  registry's word of a size is not trusted: the reader's transport cuts
  every answer at 128 KiB (go-containerregistry buffers a manifest and a
  referrers list whole). Nothing of a signature or a certificate reaches
  a reason or the hub, and the log names the field, the machine and the
  word, not the image, whose registry comes from the machine's
  configuration.
- The code is in the manage build only (`internal/agent/signature`,
  `internal/agent/upgrade`, `internal/ocisig`); no module is added
  (`protobuf-specs`, already linked through sigstore-go, is now imported
  directly).

## Consequences

- What holds: a Kubernetes upgrade request names only the five upstream
  repositories, and is refused unless each tag resolves upstream to a
  digest the Kubernetes release's or Sidero Labs' identity signed.
  What a machine then pulls is governed by the tag, by the registry
  mirrors of its configuration (`machine.registries.mirrors`, which an
  apply request in the manage mode can change, as it can
  `machine.kubelet.image`) and by Talos's
  `ImageVerificationConfig`: a compromised hub can still point a machine
  at other images through an apply.
- Clusters whose images come from a private repository or a mirror's path
  in the configuration cannot be upgraded through minosd: `talosctl
  upgrade-k8s` upgrades them. The agent's pod must reach registry.k8s.io
  (which sends signatures to one Artifact Registry region) and ghcr.io.
- The agent checks the digest the tag names upstream; the machine pulls
  the tag itself, possibly through a mirror, and nothing ties the two:
  Talos's `ImageVerificationConfig` (off by default) is the guard on the
  machine. CoreDNS and flannel, which the bootstrap manifests name, are
  not checked.
- The kubelet's signature names no repository: it binds the digest. A
  signature binds a digest, not a version: an older signed image served
  upstream under the new tag passes, and the static pods' gates read only
  the image's name. Pinning `tag@digest` in the configuration is later
  work.
- Every takeover of a running request checks the images again: a
  registry or its signatures away then ends a rollout that is half done
  `machineFailed` (the machines done stay done; a machine not begun is
  skipped, a worker in its kubelet step fails `halted`). The word reaches
  the API (`refusedBecause`) only when the request ends refused, that is
  when nothing had changed; otherwise it is in the agent's log.
- A signature made with a key Sigstore adds after the agent's root, or a
  change of either project's identity or signing form, refuses every
  Kubernetes request until the agent is updated.
- Upgrades of a version whose signatures registry.k8s.io serves late are
  refused until they are there.
