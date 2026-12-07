# 0096. The agent of a manage cluster changes its own image to the hub's manage image, only to a signed release of a higher version, on a right the owner's switch grants

Date: 2026-12-03

Status: accepted. Builds on [ADR-0067](0067-apply-requests.md) and on the
manage switch of `minosctl manage`.

## Context

An agent is updated by running `minosctl attach` (observe) or `minosctl
manage on` (manage) again with a new image: the owner's command, with the
owner's kubeconfig. For a cluster in the manage mode the owner has already
granted minosd the right to change the cluster's configuration through the
agent, and asked for one more thing: to update that agent from the console.

The agent holds `os:admin` in the cluster, so its code is what keeps the
cluster's secrets in the cluster. If the hub chose that code among every
image of the repository, a compromised hub could move the agent back to
the weakest build ever published, or, with a push to the repository, to
code of its own.

The hub has no Kubernetes credentials of any cluster and must not get any.
A separate updater object in the cluster would be a new object for the
attach inventory and for detach, for one field. A rolling update with a
hand-over between two agent pods would be a new protocol: the Deployment is
Recreate on purpose, so that one pod holds the agent's Lease.

What the release publishes: each image is signed keyless by the release
workflow with cosign 3, as a Sigstore bundle (an in-toto statement of
predicate type `https://sigstore.dev/cosign/sign/v1`, its subject the
image's digest with the annotations `image`, the short name of the image,
and `version`), attached to the image as an OCI referrer; registries
without the referrers API (ghcr.io) list it under the tag
`sha256-<hex>`. The same workflow attaches SBOM attestations to the same
digest, signed by the same identity, and signs the observe agent's image
too: neither the identity nor the digest alone tells a signature of the
manage agent from those.

## Decision

- **The agent checks the signature itself, offline.** The manage build
  links `sigstore-go` (only it; the observe binary holds none of it) and a
  Sigstore trusted root (`trusted_root.json` of the public-good instance,
  pinned in the tree with its SHA-256 and refreshed by `make
  agent-trusted-root` through Sigstore's TUF repository; never fetched at
  run time). The hub cannot replace it. The agent takes an update only when
  all hold, else it refuses with one word:
  1. the bundle verifies against the built-in root with one transparency
     log entry, one signed certificate timestamp and one RFC 3161
     timestamp of a timestamping authority of the root
     (`signatureMissing`, `signatureInvalid`);
  2. the certificate's issuer is GitHub Actions and its identity is this
     repository's release workflow at a release tag,
     `…/.github/workflows/release.yml@refs/tags/v<semver>`, with the same
     source repository and ref (`signerNotRelease`);
  3. the statement is an image signature (`notSignature`) of exactly the
     offered digest (`otherDigest`);
  4. its signed `image` is `minosd-agent-manage` (`otherAgentImage`) and
     its signed `version` is the tag of the identity (`versionNotSigned`);
  5. that version is higher than the agent's own build version, by
     semantic versioning (`notNewer`); a build without a release version
     takes none (`ownVersionUnknown`).
- **The hub relays the bundle.** It reads it from the registry of its
  configured `agent-manage-image` (go-containerregistry: the referrers
  API, then the `sha256-<hex>` tag; an anonymous pull, within 30 s; only
  the referrer whose predicate type annotation is an image signature, of at
  most 48 KiB), or from the file its operator gives
  (`agent-manage-image-bundle-file`) for a registry without referrers or a
  hub without a way to it. A hub that has no bundle refuses the request
  (409 `noSignature`, with what to do) and fails an open one
  (`noSignature`).
- **The right.** The manage mode's Role `minosd-agent-manage`, which only
  `minosctl manage on` writes and which `manage off` and detach delete,
  gains one rule: `apps` `deployments`, `resourceNames: [minosd-agent]`,
  verbs `get` and `patch`. The rule covers the whole Deployment; the
  agent's code limits the change to the image. The observe agent never
  holds it. A cluster switched to the manage mode by an older minosctl
  lacks it: the agent reads its image through the observe Role's `get`,
  and the cluster refuses the dry run of the change (`noRight`), before the
  Event; where an older observe Role cannot read the Deployment either, the
  agent says no image and the hub refuses the request (`imageUnknown`).
  Both say to run `minosctl manage on` again.
- **What changes, as attach's own.** The agent applies server-side under
  the field manager `minosctl`, the fields `minosctl` applied (read from
  the Deployment's managed fields) with only the image replaced, at the
  Deployment's resource version. The image stays attach's own, so `minosctl
  manage on`, `minosctl attach` and `kubectl apply --server-side
  --field-manager=minosctl` put the previous image back without a conflict.
  A Deployment changed after the read is refused by the API server
  (`deploymentChanged`); an image last written by another manager is not
  taken over (`ownedElsewhere`). The order: the checks that read nothing,
  the read, the signature, a server dry run whose result must differ from
  the Deployment in the image alone (`notOnlyImage`), an Event naming both
  images and the signed version (without it nothing changes), the apply. A
  lost answer is read back before it is reported; when the change is still
  not known (the read failed or still showed the old image, or the apply
  was accepted with an unexpected answer), the agent reports nothing and
  takes nothing more until its pod is replaced or restarted.
- **A process that took an update asks for nothing more**: it says no image
  in any later Hello and asks for no apply request, until its pod is
  replaced.
- Which image: only the hub's configured `agent-manage-image`. The API
  request carries no image. The hub refuses a request when the agent
  observes, has not said its image, already runs the hub's image or one of
  another repository, the cluster's setting `apply` is `report`, the hub has
  no bundle, or another update or an apply request of the cluster is open
  (409 with the rule). An apply request is refused while an update is open
  (`agentUpdateOpen`), and none is offered to the agent while one is.
- The resource `POST/GET /clusters/{id}/agent-updates`: states `requested`,
  `sent`, `done` (the Hello of a later session than the one it was given in
  says the new image's digest), `refused` (the agent's word), `failed` (not
  taken, or not back with the new image, within ten minutes; the hub's image
  changed; the agent runs another image than the one the update was asked
  against; no bundle; the setting `report`; the agent observes now). One
  open per cluster. The same role as an apply request (operator). The call
  is in the audit log, and so is each end, written by the hub.
- The offer travels in the reply of the agent's poll for apply requests,
  with the bundle, only to a session whose Hello said the manage mode and
  that it takes updates and the image the update was asked against.

## Consequences

- A compromised hub can, for a cluster in the manage mode, offer only an
  image this project's release workflow signed as the manage agent, of a
  higher version than the one running. It cannot move the agent back, nor to
  an image of its own. Who can make the release workflow sign can.
- The embedded root fails closed: a signature made with a Sigstore key
  added after the agent was built is refused (`signatureInvalid`). The
  owner then updates the agent once with `minosctl manage on`; the new
  image carries a newer root.
- `sigstore-go` links an HTTP client (its TUF client, the Rekor and CT
  clients) into the manage binary; the verify path makes no network call
  (a test holds it), and the packages it brings that import `net/http` are
  a stated list that a test holds. The manage binary grows.
- If the new image does not start, the cluster has no agent and is shown
  disconnected; Talos and Kubernetes are untouched. minosd cannot roll back
  without an agent: the console shows the update `failed`, and while the
  cluster is disconnected, the owner's command that puts the
  previous image back (`minosctl manage on` with the image the agent ran,
  with an explicit `--kube-context`). `kubectl rollout undo` with the
  cluster's context does the same.
- An agent of an earlier version says no image and is offered nothing: it
  is updated once by the owner's `minosctl manage on`, which also writes the
  new rule.

Later: [ADR-0110](0110-agent-images-from-the-hubs-version.md): the hub's
manage image is that of its own release, resolved and its signature
checked by the hub, unless `agent-manage-image` overrides it.

Later: 2026-12-07, [ADR-0120](0120-two-agent-pods.md): the Deployment is no longer Recreate. It runs two pods on one Lease with a rolling update (`maxUnavailable: 0`, `maxSurge: 1`), and each agent says the image of its own pod, not of the Deployment, so an update is `done` only when a pod of the new image reports. The process that took an update no longer waits connected: once its report is sent it gives the Lease up for good, and another pod serves. A new pod counts as available after 30 seconds (`minReadySeconds`); if the new image does not start, the old pods run on and report, and the update ends `notBack`. The agent changes its Deployment only when it names the image the agent's own pod runs (`deploymentChanged` otherwise).
