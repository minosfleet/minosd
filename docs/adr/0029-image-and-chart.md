# 0029. The image is built with ko; the chart runs one restricted pod

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0021](0021-releases.md) left the image tool to a trial: ko, or
`docker buildx` with a Dockerfile as in the project whose working method
minosd follows. [ADR-0016](0016-roles-and-scaling-seams.md) asks for a Helm
chart to Pod Security "restricted", with probes, graceful termination, a
budget above one replica, a NetworkPolicy and secrets as files only.

The trial, on 2026-11-22, built the hub at one commit for `linux/amd64` and
`linux/arm64`, each tool from two separate checkouts with empty caches,
on the same base image (distroless static, pinned by digest):

| | ko v0.19.1 | buildx 0.38.1, BuildKit v0.34.2 |
|---|---|---|
| Two builds give one digest | yes (three builds, one with an empty Go build cache) | yes without a provenance attestation; with `--provenance=mode=min` the two digests differ |
| Time of one build from empty caches, this machine | about 50 s | about 2.5 to 3 min |
| Needs | the Go toolchain | a Docker daemon, a BuildKit container, a Go builder image (about 1 GB) and a Dockerfile |
| Pinned inputs besides the source | the base image | the base image, the builder image, BuildKit |
| Version and commit in the binary | from the commit; Go's own VCS stamp kept | the build context has no `.git`, so the VCS stamp is lost |

## Decision

- **ko builds the image** (`make image-build`): the static binary on
  distroless static as 65532, no shell, labels with the source revision,
  the creation time and the version from the commit. Nothing is pushed by
  the make targets.
- **`make image-reproducible`** builds twice in the same checkout, the
  second time with an empty Go build cache, and fails when the digests
  differ. It was seen red with the build time as the image's date. It is a
  narrower test than the trial, which also used a second checkout.
- **The chart** (`deploy/helm/minosd`) runs one Deployment with
  `--role=all`, "restricted" with nothing in the values to loosen it, the
  OIDC client secret and TLS key only from existing Secrets mounted as
  files, a schema that refuses unknown keys, and the `Recreate` strategy.
  With SQLite it refuses more than one pod; the values for separate roles
  and replicas are there for the shared store.

## Consequences

- No Docker is needed to build or check the image, and the build runs the
  same on macOS and Linux.
- ko has fewer maintainers and releases than BuildKit: two releases in
  2026, a CNCF sandbox project. If it stops being maintained, the buildx
  recipe of the trial is the replacement, without a provenance attestation
  or with one that is not part of the compared digest.
- The SBOM and the signature of the image come with the release, as in
  ADR-0021; `make image-build` makes no SBOM.
- A node drain stops the hub until its new pod is ready, while the store is
  SQLite.

Later: the release publishes the hub's image and both agent images, with SBOMs and signatures, and the chart, in [ADR-0089](0089-published-images-and-chart.md).
