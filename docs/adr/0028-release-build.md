# 0028. The release build: from the commit only, a draft on a tag

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0021](0021-releases.md) chose goreleaser for the binaries, archives,
checksums and SBOMs, keyless cosign and GitHub's attestations once the
repository is public, and allowed the word "reproducible" only for what a
CI job rebuilds and compares. Two facts found while building it, on
2026-11-22:

- syft writes a random document namespace and the time of the run into
  every SBOM, so two SBOMs of one archive always differ.
- goreleaser's open-source edition cannot sign on a condition (`if` on a
  signature is in its paid tier); a run can only skip signing as a whole.

## Decision

- **The commands**: `minosd` and `minosctl` for `linux/amd64`,
  `linux/arm64` and `darwin/arm64`; `minosd-agent` for the two Linux
  platforms only, built as soon as its command is in the tree. One
  `tar.gz` per command and platform.
- **Everything comes from the commit**: no cgo, `-trimpath`, the version of
  the tag as the only link-time value, the commit's time on the binaries
  and on every archive entry, fixed owners and modes. The SBOM's namespace
  and creation time are replaced with the archive's name and sha256 and the
  commit's time.
- **`checksums.txt` lists every archive and every SBOM**, and is what is
  signed and attested.
- **A snapshot of a tree with uncommitted changes ends in `-dirty`**, and is
  still built: the reproducibility check is useful on work in progress, and
  the name keeps such a build from passing as the commit.
- **Every SBOM is checked against its binary** after each snapshot build:
  the Go packages it lists are exactly those the binary's build information
  records, and its namespace and time are the ones written for it.
- **The tools** (goreleaser v2.20.0, syft v1.57.0, cosign v3.1.4) are
  downloaded by the Makefile and checked against pinned checksums, in CI
  as locally; no action installs them.
- **`make release-reproducible`** builds twice, the second time with an
  empty Go build cache, and compares `checksums.txt`. CI runs it on every
  pull request and push to `main`.
- **The release workflow runs only on a pushed `v*` tag.** It refuses a
  tag that is not a version or not on `main`, and creates a draft release:
  pushing the tag and publishing the draft are both decisions of a person.
- **Signing and attestations run only while
  `github.event.repository.private` is false**; otherwise goreleaser is
  run with signing skipped.

## Consequences

- A release made while the repository is private has no signature and no
  attestation, and is not signed afterwards.
- The SBOM's creation time is the commit's, not the time the document was
  written.
- The compared builds run in one checkout; a build on another machine is
  not compared.
- The image and the chart are not part of a release yet.

Later (2026-12-01): CI runs on pull requests only, not on a push to `main`;
`make release-reproducible` runs when a change touches the code or the
interface (`tools/ci-changes.sh`). Its first build may take a restored Go
build cache; the second still starts from an empty one.

Later (2026-12-02): a workflow on `main` (`caches.yml`) builds what the
checks build, runs no test, and fills the Go and npm caches under the keys
the pull-request jobs use, so that a pull request's first run restores them
instead of starting cold. The release build's first build may take that
cache; its second still starts from an empty one.
