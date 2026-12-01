# 0089. A release publishes the three images and the chart, each checked before it is pushed and pinned by digest

Date: 2026-12-01

Status: accepted.

## Context

[ADR-0021](0021-releases.md) and [ADR-0029](0029-image-and-chart.md) left
the image's publication and signature to the release, and
[ADR-0028](0028-release-build.md) built only the archives. The
installation guide named `ghcr.io/minosfleet/minosd`, and nothing
published it. The agent's two images run in other people's clusters: what
an owner pulls must be the build that was checked, and the chart must not
let a hub hand out an image of another release.

## Decision

- On a version tag a second job of the release workflow publishes
  `ghcr.io/<owner>/minosd`, `minosd-agent` and `minosd-agent-manage`
  (linux/amd64 and linux/arm64, tag `vX.Y.Z`) and the chart
  `oci://ghcr.io/<owner>/charts/minosd` (version `X.Y.Z`,
  appVersion `vX.Y.Z`). It is the only job with `packages: write`, and it
  refuses what the first job refuses (a tag that is not a version, not on
  `main`, or a tree that is not the tag).
- The images are built and checked as `make image-build`,
  `agent-image-build` and `agent-manage-image-build` do. Each is pushed by
  building it again with ko and the same flags; the job stops when the
  pushed digest is not the checked build's. No new tool pushes an OCI
  layout.
- The chart is packaged with its defaults set to the three digests
  (`image.digest`, `hub.agentImage`, `hub.agentManageImage`) and read back
  with `helm template` before it is pushed. The chart in the tree keeps
  `0.0.0-dev` and no image; another version there that is not the tag's
  stops the release.
- syft writes an SBOM of each image per platform. While the repository is
  public, keyless cosign signs each image and the chart by digest and
  attaches the SBOMs as `spdxjson` attestations, and
  `actions/attest-build-provenance` stores provenance in the registry;
  while it is private nothing is signed, as for the archives.
- `make release-refs-check` (in `make check`) holds the names in the
  chart, the builds, the release script, minosctl, the console and the
  documentation to the three images and the chart.

## Consequences

- An install from the chart of a release runs the hub and hands out
  agent images of that release by digest, without a value set by hand;
  attach links still need the TLS settings of the hub.
- The images are public when the tag is built, before the draft release
  is published.
- `make release-images-rehearse` pushes everything to a registry that
  lives for the run; the sign-in to ghcr.io, the signing and the
  attestations are exercised only by a real tag.
