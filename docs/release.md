# Releases

This page describes how a release is built
and what it holds. The decisions behind it are
[ADR-0021](adr/0021-releases.md) and [ADR-0028](adr/0028-release-build.md).

## What a release holds

| File | What it is |
|---|---|
| `minosd_<version>_<os>_<arch>.tar.gz` | the hub, for `linux_amd64`, `linux_arm64` and `darwin_arm64` |
| `minosctl_<version>_<os>_<arch>.tar.gz` | the command-line client, for the same three |
| `minosd-agent_<version>_linux_<arch>.tar.gz` | the agent, for `amd64` and `arm64`: the observe mode, built without the apply engine |
| `minosd-agent-manage_<version>_linux_<arch>.tar.gz` | the agent of the manage mode, for `amd64` and `arm64`: the same command built with the tag `manage` |
| `<archive>.sbom.json` | the SPDX SBOM of each archive, made by syft from the Go module information in the binary |
| `checksums.txt` | the sha256 of every archive and every SBOM |
| `checksums.txt.sigstore.json` | a keyless cosign bundle over `checksums.txt`, once the repository is public |

Each archive holds the binary, `LICENSE` and `README.md`. The binaries are
built with Go's own toolchain (the version `go.mod` names), without cgo,
with `-trimpath`, stripped, and with the version of the tag as the only
value set at link time; `minosd --version` and `minosctl version` print it.
`minosd` also carries the web interface: the production build of `web/`,
embedded with the build tag `webui`.
A provenance attestation of every file in `checksums.txt` is stored by
GitHub once the repository is public.

## What a release publishes

Besides the files above, the workflow pushes three images and the chart
to ghcr.io, under the owner of the repository (`minosfleet`):

| Artifact | Reference | What it is |
|---|---|---|
| the hub | `ghcr.io/minosfleet/minosd:vX.Y.Z` | `cmd/minosd` with the web interface, as `make image-build` builds it |
| the observe agent | `ghcr.io/minosfleet/minosd-agent:vX.Y.Z` | `cmd/minosd-agent`, as `make agent-image-build` builds it: no code that changes a machine |
| the manage agent | `ghcr.io/minosfleet/minosd-agent-manage:vX.Y.Z` | the same command with the tag `manage`, as `make agent-manage-image-build` builds it |
| the chart | `oci://ghcr.io/minosfleet/charts/minosd`, version `X.Y.Z` | `deploy/helm/minosd` with `version: X.Y.Z` and `appVersion: vX.Y.Z` |

Each image is an index for `linux/amd64` and `linux/arm64`. The chart's
default names the hub's image of the same release by digest
(`image.digest`); it names no agent image. The hub hands out the agent
images of its own version, resolving the tag and checking the signature
itself ([the hub](hub.md#the-agents-images)). A chart that names an image
of another release, or any agent image, is not what the release
packages.

How they are made (`build/release/images.sh`, `make release-images-publish`):

1. The three images are built as `make image-build`,
   `agent-image-build` and `agent-manage-image-build` build them, with
   their checks: the hub carries the interface just built, each agent image
   holds one static binary per platform, runs as the user 65532 and has no
   shell.
2. syft writes an SPDX SBOM of each image for each platform
   (`<image>_X.Y.Z_linux_<arch>.image.sbom.json`), which must list the
   module `github.com/minosfleet/minosd`.
3. The chart is packaged with the version and appVersion of the tag and
   with its default set to the hub's digest (the hub binds the agent
   images by their signatures). `deploy/helm/minosd/Chart.yaml`
   in the tree holds `0.0.0-dev`; any other version there that is not the
   tag's stops the release. Its `artifacthub.io/prerelease` annotation is
   set to `"true"` when the version has a hyphen (`1.0.0-alpha.1`) and to
   `"false"` otherwise. The package is read back: its version, its
   appVersion, that annotation, and the hub's image it renders must be
   the one just built, and it must render no agent image, or the release
   stops.
4. Before anything is pushed, the registry is read: a release tag
   `vX.Y.Z` or a chart version `X.Y.Z` that already exists must be this
   build (a re-run), and is then left as it is; one that names other
   content stops the release. A published tag is never moved.
5. ko builds each image again, with the same flags, and pushes it under a
   staging tag, `staging-<commit>`. The release stops when a pushed digest
   differs from the digest of the build that was checked.
6. Only when all three staged images are the checked builds does
   `docker buildx imagetools create` put the tag `vX.Y.Z` on each digest,
   and each tag is read back. So `vX.Y.Z` only ever names a checked build.
7. helm pushes the chart; its digest is taken from helm's output.
8. While the repository is public: cosign signs each image and the chart
   by digest (keyless), with the annotations `image=<name>` and
   `version=vX.Y.Z` (cosign binds a signature to a digest, not to a
   repository name, and one workflow identity signs all four), attaches
   each image's two SBOMs to it as signed `spdxjson` attestations, and
   GitHub stores a provenance attestation of each image and of the chart in
   its attestation store (not in the registry), which `gh attestation
   verify` reads. The job refuses to sign anywhere but on a GitHub-hosted
   runner.

These run in a job of their own, the only one that may write packages. It
runs first; the job that builds the archives then writes the four digests
into the draft's notes. The staging tags stay in the registry.

## Built from the commit only

Nothing in a release depends on the time or the machine of the build:

- the version comes from the tag, and the snapshot version from the commit;
- the binaries, and every entry of an archive, carry the commit's time; the
  entries are owned by `root:root` with fixed modes;
- syft writes a random document namespace and the time of the run into an
  SBOM; `build/release/sbom.sh` replaces them with a namespace that names the
  archive and its sha256, and with the commit's time.

A tree with uncommitted changes is not the commit: its snapshot version
ends in `-dirty`, as the image's does, and the binaries record the change
in their Go build information.

After every snapshot build, `build/release/sbomcheck` reads the binary in
each archive and fails unless the archive's SBOM lists as Go packages
exactly what the binary records (the standard library, the main module and
every linked module, each at its version), carries the namespace and the
time `sbom.sh` writes, and unless the binary was built from `HEAD` and is
marked as changed exactly when the tree is.

`make release-reproducible` builds everything twice, the second time with
an empty Go build cache, and fails when the two `checksums.txt` differ. CI
runs it on every pull request that changes the code or the interface. It was seen to fail
with the time of the build put into the version, with the SBOMs as syft
writes them, and on a checkout without a git remote, where goreleaser
falls back to a placeholder commit.

## Building one locally

```sh
make release-snapshot
```

builds every command for every platform into `dist/`, with the archives,
the SBOMs and `checksums.txt`. It needs no tag, signs nothing and publishes
nothing. The version is `0.0.0-snapshot.<commit>` before the first tag, and
`<last tag>-snapshot.<commit>` after it, with `-dirty` at the end when the
tree has uncommitted changes. goreleaser and syft are downloaded
into `.tools/` on the first run and checked against pinned checksums.

## Making a release

A release starts when a tag `vX.Y.Z` (or `vX.Y.Z-alpha.N`, `-beta.N` or
`-rc.N`, which is marked as a pre-release) is pushed; any other tag is
refused before anything is built. The workflow `.github/workflows/release.yml` runs
on that and on nothing else. It:

1. refuses, before anything is built, a tag that is not a version; then a
   tag that is not on `main`, and a tree that differs from the tagged commit;
2. builds, checks, pushes and (while public) signs the images and the
   chart, as [above](#what-a-release-publishes);
3. builds the archives as above and uploads them to a **draft** GitHub
   release whose notes list the four digests and the verification steps;
4. while the repository is public: signs `checksums.txt` with keyless cosign
   and stores a provenance attestation of every file it lists.

Then, by hand:

5. after the first release that creates them, make the four packages
   (`minosd`, `minosd-agent`, `minosd-agent-manage`, `charts/minosd`)
   public in the organisation's package settings, and check that an
   anonymous pull works (`docker logout ghcr.io; docker pull
   ghcr.io/minosfleet/minosd-agent:vX.Y.Z`); a package a workflow creates
   is not necessarily public;
6. publish the draft only after both jobs are green, with release notes
   written by hand; the workflow writes only the digests and the
   verification steps.

The jobs run where the jobs of `ci.yml` run: on the project's one-job
self-hosted runner while the repository variable `MINOSD_HEAVY_RUNNER` is
`button`, on a hosted runner otherwise. Only a pushed tag starts them. Once
the repository is public the images job refuses the self-hosted runner.

## Verifying a release

Every signature names the release workflow at the tag, and the signatures
of the images and the chart name what they sign. The chart is what binds
the image names to digests: verify it, install the file you verified, and
trust the agent digests that chart names. A tag is read once, by `helm
pull`; every later step uses the digest. With cosign 3:

```sh
set -e
id='https://github.com/minosfleet/minosd/.github/workflows/release.yml@refs/tags/vX.Y.Z'
issuer=https://token.actions.githubusercontent.com
att=(--repo minosfleet/minosd --signer-workflow minosfleet/minosd/.github/workflows/release.yml --source-ref refs/tags/vX.Y.Z)

# the files of the GitHub release
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "$id" --certificate-oidc-issuer "$issuer"
sha256sum --ignore-missing -c checksums.txt
gh attestation verify minosd_X.Y.Z_linux_amd64.tar.gz "${att[@]}"

# the chart: pull it once, then verify the digest helm printed
chart=sha256:<the chart's digest in the release notes>
pulled=$(helm pull oci://ghcr.io/minosfleet/charts/minosd --version X.Y.Z 2>&1)
grep -qx "Digest: $chart" <<<"$pulled"   # stops unless helm pulled that chart
cosign verify "ghcr.io/minosfleet/charts/minosd@$chart" \
  -a image=charts/minosd -a version=vX.Y.Z \
  --certificate-identity "$id" --certificate-oidc-issuer "$issuer"
gh attestation verify "oci://ghcr.io/minosfleet/charts/minosd@$chart" "${att[@]}"

# the hub's digest the verified chart names (the agent images' digests:
# the tags of this release, which the hub checks itself)
helm show values ./minosd-X.Y.Z.tgz | grep -E 'digest:'

# each image by that digest
for i in minosd@sha256:<hub> minosd-agent@sha256:<agent> minosd-agent-manage@sha256:<manage>; do
  cosign verify "ghcr.io/minosfleet/$i" -a "image=${i%@*}" -a version=vX.Y.Z \
    --certificate-identity "$id" --certificate-oidc-issuer "$issuer"
  cosign verify-attestation --type spdxjson "ghcr.io/minosfleet/$i" \
    --certificate-identity "$id" --certificate-oidc-issuer "$issuer" > /dev/null
  gh attestation verify "oci://ghcr.io/minosfleet/$i" "${att[@]}"
done

# install the file that was verified, not the tag again
helm install minosd ./minosd-X.Y.Z.tgz -n minosd -f values.yaml
```

The release notes give the same steps with the digests filled in. A
signature that verifies with another `image=` than the artifact's name, or
a chart whose digest is not the one in the notes, is not this release.

## Limits

- **Signing and attestations wait for a public repository.** Keyless cosign
  writes the identity of the workflow, which names the repository, into the
  public transparency log, and GitHub's attestations of a private
  repository need a paid plan. Until the repository is public a release has
  checksums and SBOMs and no signature; the workflow decides this from
  `github.event.repository.private` at the time of the tag.
- **The images and the chart are in the registry before the draft is
  published.** The job that pushes them runs when the tag is built; a
  draft that is never published still leaves its images and chart there,
  public once the packages are public.
- **Unsigned while private.** While the repository is private the images
  and the chart are pushed without a signature, without attached SBOMs and
  without provenance; the SBOMs are written and checked in the job and go
  nowhere else.
- **The publishing path itself runs only on a tag.** `make
  release-images-rehearse` runs `images.sh` against a registry that lives
  for the run, signing with a key made for the run that never reaches a
  public log, and verifying each signature with its name; then a re-run,
  which must move nothing, and two runs that must stop (another chart
  under the version, a moved release tag). The sign-in to ghcr.io, the
  push there, keyless signing and the attestations are first exercised by
  a real tag.
- **The packages' visibility on ghcr.io is GitHub's setting.** A package a
  workflow creates is linked to its repository; whether anyone can pull it
  is set on GitHub (step 5 of [making a release](#making-a-release)).
- **A refused push stays under its staging tag.** When a staged digest
  differs from the checked build, that image stays in the registry as
  `staging-<commit>`, never as `vX.Y.Z`; delete it by hand.
- **docker buildx is the runner's.** The release tags are put on with
  `docker buildx imagetools create`, the buildx that comes with Docker on
  the runner (GitHub's Ubuntu image; Docker's package on the project's
  runner), not a pinned download.
- **The chart's digest is helm's.** helm prints the digest of what it
  pushed; that digest is signed. `helm package` writes each file's
  modification time into the archive, and `images.sh` sets them to the
  commit's time first, but no check compares two packagings of the chart;
  only the images are compared between builds.
- **The release build runs Node**: `minosd` embeds the web interface, which
  `make web-build` builds first with `npm ci --ignore-scripts` from
  `web/package-lock.json`. `make release-reproducible` builds the interface
  again from nothing before each of its two builds, so it is part of what
  is compared. A `minosd` that does not carry the interface just built
  (built without the tag `webui`, or from another build of it) fails the
  release, through `build/interface-check.sh` after each build.
- **Node in the release job is pinned by version only.** The workflow pins
  `actions/setup-node` by its commit and asks it for an exact Node release
  (the same as CI), but holds no checksum of Node: what the action installs
  (from the runner's tool cache or downloaded) is trusted as it is. The
  README of the action at the pinned commit documents no check of a
  checksum or a signature of what it downloads. goreleaser, syft and
  cosign, by contrast, are checked against checksums in the repository.
- **The SBOMs do not list the interface's packages.** syft reads the Go
  module information of a binary, and the JavaScript packages built into
  the interface (React and the rest of `web/package-lock.json`, see
  [dependencies](dependencies.md)) are not in it.
- **The comparison is narrower than an independent rebuild**: both builds
  run in one checkout on one machine. Once, by hand (2026-11-22), a build
  of one tree on macOS (arm64) and one on Linux (x86_64), in different
  directories, gave the same `checksums.txt`; no check repeats that. The
  release itself is built on a GitHub runner, and nothing compares that
  build with another one.
- **goreleaser needs a git remote to read the commit.** Without one a
  snapshot carries a placeholder commit, and two builds differ;
  `goreleaser.sh` then gives it the project's address for that run, and
  refuses a build whose commit is not `HEAD`.
- **The SBOMs list what the binary records**: the Go modules linked into
  it, the standard library and the binary itself. They name almost no
  licences (`NOASSERTION`): syft looks a module's licence up only when it is
  told to search the Go module cache or the network, and the release build
  does not tell it to. The licences are in
  [the dependency record](dependencies.md).
- **The release workflow does not run the checks.** It builds the tagged
  commit and does not run `make check`, `make release-reproducible` or the
  SBOM check, and does not look at the commit's CI result: a tag is meant
  for a commit of `main` whose CI passed, and the release stays a draft
  until a person publishes it.
- **No Windows build and no `darwin/amd64` build.**
