# 0028. The release build: from the commit only, a draft on a tag

Date: 2026-11-22

## Context

[0021](0021-releases.md) chose goreleaser, SBOMs and keyless signing, and
allowed "reproducible" only for what CI rebuilds and compares. Found while
building it: syft writes a random namespace and the run's time into every
SBOM, and goreleaser's open edition cannot sign on a condition.

## Decision

- `minosd` and `minosctl` for `linux/amd64`, `linux/arm64` and
  `darwin/arm64`; `minosd-agent` for Linux only; one `tar.gz` each.
- Everything comes from the commit: no cgo, `-trimpath`, the tag as the
  only link-time value, the commit's time on binaries and archive entries,
  fixed owners and modes; the SBOM's namespace and time are derived from
  the archive and the commit.
- `checksums.txt` lists every archive and SBOM and is what is signed.
- A snapshot of a dirty tree ends in `-dirty`.
- Every SBOM is checked against its binary's build information.
- The tools are downloaded by the Makefile against pinned checksums.
- `make release-reproducible` builds twice, the second from an empty build
  cache, and compares the checksums.
- The release workflow runs only on a pushed `v*` tag on `main` and makes a
  draft; pushing the tag and publishing are a person's decisions.
- Signing and attestations run only while the repository is public.

## Consequences

- A release made while the repository was private is never signed.
- The compared builds share one checkout.

Later (2026-12-01): CI runs on pull requests only, the check when code or
the interface changes. Later (2026-12-02): a cache-filling workflow on
`main` warms the first build; the second still starts empty.
