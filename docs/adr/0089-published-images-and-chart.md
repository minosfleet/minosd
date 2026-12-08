# 0089. A release publishes the three images and the chart, each checked before it is pushed and pinned by digest

Date: 2026-12-01

## Context

[0021](0021-releases.md) and [0029](0029-image-and-chart.md) left image
publication to the release, and [0028](0028-release-build.md) built only the
archives; nothing published the images the install guide named. The agent's
images run in other people's clusters: what an owner pulls must be the build
that was checked, and the chart must not hand out another release's image.

## Decision

- On a version tag a second release job, the only one with
  `packages: write`, publishes `ghcr.io/<owner>/minosd`, `minosd-agent` and
  `minosd-agent-manage` (amd64 and arm64) and the chart
  `oci://ghcr.io/<owner>/charts/minosd`.
- The images are built and checked as the make targets do; the observe image
  cannot carry the apply engine. Each is pushed under a staging tag and
  tagged for the release only when all three digests match the checked
  builds. A published tag is never moved.
- The chart is packaged with its defaults set to the three digests and read
  back with `helm template` before it is pushed.
- syft writes an SBOM per image and platform. On the public repository,
  keyless cosign signs each image and the chart by digest, attaches the
  SBOMs as attestations, and GitHub stores build provenance.

## Consequences

- A chart install runs the hub and hands out agent images of that release by
  digest. The signed chart binds names to digests.
- `make release-images-rehearse` runs the path against a throwaway registry;
  sign-in, keyless signing and attestations run only on a real tag.

Later: [0090](0090-chart-installs-by-digest-only.md): the chart refuses to
render without a hub digest. [0110](0110-agent-images-from-the-hubs-version.md):
the chart names no agent image; the hub resolves those of its version.
