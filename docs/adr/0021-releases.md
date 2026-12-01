# 0021. Releases: goreleaser, cosign, SBOM, attestations once public

Date: 2026-11-21

Status: accepted.

## Context

Releases must be signed and reproducible, with an SBOM and provenance, and
each must upgrade in place from the previous one. minosd ships standalone
binaries (`minosd`, `minosctl`), images and a Helm chart. Facts as of
November 2026:
- goreleaser's open-source edition covers builds, archives, checksums, SBOM
  through syft and cosign signing; its paid tier is not needed. By default
  it does not build with `-trimpath` and stamps the build time, so
  reproducibility has to be configured.
- `slsa-github-generator` is no longer actively maintained and points to
  GitHub's artifact attestations.
- On GitHub's Free plan artifact attestations are not available for private
  repositories.
- Keyless cosign writes the repository identity into a public transparency
  log.

## Decision

- **goreleaser OSS v2.20.0** for binaries, archives, checksums and SBOM.
- **The image** is built with ko or with `docker buildx`; a trial that
  builds twice and compares digests decides which.
- **Keyless cosign** signs the image, the chart and the checksums, by
  digest, once the repository is public.
- **GitHub artifact attestations** for provenance, once the repository is
  public.
- "Reproducible" is claimed only for what a CI job rebuilds and compares.

## Consequences

- Until the repository is public, releases are not signed and carry no
  attestations.
- `slsa-github-generator` is not used.
- Nothing is released yet.

Later: how the binaries, archives, checksums and SBOMs are built so that
two builds match, and the workflow that turns a tag into a draft release,
are in [ADR-0028](0028-release-build.md).

Later: the images and the chart of a release are published as [ADR-0089](0089-published-images-and-chart.md) says.
