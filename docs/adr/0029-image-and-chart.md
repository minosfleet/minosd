# 0029. The image is built with ko; the chart runs one restricted pod

Date: 2026-11-22

## Context

[0021](0021-releases.md) left the image tool to a trial;
[0016](0016-roles-and-scaling-seams.md) asks for a restricted chart. The
trial built the hub for two platforms from two clean checkouts on a pinned
distroless base: ko v0.19.1 gave one digest in about 50 s with the Go
toolchain alone; buildx gave one digest only without a provenance
attestation, took 2.5-3 minutes, needed a daemon and a 1 GB builder image,
and lost Go's VCS stamp.

## Decision

- ko builds the image (`make image-build`): the static binary on
  distroless static as 65532, no shell, labels from the commit; the make
  targets push nothing.
- `make image-reproducible` builds twice, the second from an empty build
  cache, and fails on differing digests (seen red with a build-time date).
- The chart (`deploy/helm/minosd`) runs one Deployment with `--role=all`,
  Pod Security "restricted" with nothing to loosen it, secrets only from
  existing Secrets mounted as files, a schema refusing unknown keys, and
  `Recreate`. With SQLite it refuses more than one pod.

## Consequences

- No Docker is needed to build or check the image.
- ko is a CNCF sandbox project with few releases; the buildx recipe is the
  fallback.
- A node drain stops the hub until its new pod is ready, while on SQLite.

Later: the release publishes the images with SBOMs and signatures, and the
chart ([0089](0089-published-images-and-chart.md)).
