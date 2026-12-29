# 0096. The agent of a manage cluster changes its own image to the hub's manage image, only to a signed release of a higher version, on a right the owner's switch grants

Date: 2026-12-03

## Context

For a manage cluster the owner asked to update the agent from the console.
The agent holds `os:admin`, so its code keeps the cluster's secrets there: a hub
free to choose could move it back or to its own code. Release images are signed keyless as
Sigstore bundles with signed `image` and `version` annotations.

## Decision

- The manage agent checks the signature itself, offline, with `sigstore-go`
  and a Sigstore trusted root pinned in the build. It takes an update only
  when the signer is this repository's release workflow at a release tag,
  the statement signs the offered digest as `minosd-agent-manage`, and its
  version is higher than its own; otherwise it refuses with one word.
- The hub relays the bundle; without one it refuses (409 `noSignature`).
- The manage Role gains `get` and `patch` on the Deployment `minosd-agent`.
- The agent applies under the field manager `minosctl`, only the image
  changed, after a server dry run that must differ in the image alone.
- The API request names no image: only the hub's manage image.
  `POST/GET /clusters/{id}/agent-updates` one open per cluster, operator
  role, audited; no apply runs meanwhile.

## Consequences

- A compromised hub can offer only a newer image the release workflow
  signed as the manage agent.
- The embedded root fails closed on a new Sigstore key.
- A failed start is undone with `minosctl manage on`.

Later: [0110](0110-agent-images-from-the-hubs-version.md): the hub's manage
image is that of its own release unless overridden.

Later: 2026-12-07, [0120](0120-two-agent-pods.md): two pods with a rolling
update; an update is `done` when a pod of the new image reports, and a
failed start leaves the old pods running (`notBack`).

Later: 2026-12-29, on Talos 1.15 the update writes the agent's documents,
not a Deployment ([0263](0263-the-agents-update-on-talos-1-15.md)).
