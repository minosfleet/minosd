#!/usr/bin/env bash
# Runs goreleaser with the release configuration (build/release/goreleaser.yaml).
#
#   build/release/goreleaser.sh snapshot   build every command into dist/: no tag
#                                          needed, nothing signed, nothing published
#   build/release/goreleaser.sh publish    the release workflow only: build the
#                                          tagged commit and upload it to a draft
#                                          GitHub release
#   build/release/goreleaser.sh build      the release workflow's images job only:
#                                          build the tagged commit's archives into
#                                          dist/ as publish does, and publish,
#                                          sign and describe nothing; the hub's
#                                          image carries its minosctl archives
#
# Takes GORELEASER and SYFT from the environment, and COSIGN when publish
# signs (the Makefile sets them). publish also reads what GitHub Actions sets:
# GITHUB_ACTIONS, GITHUB_REF_TYPE, GITHUB_REF_NAME and GITHUB_TOKEN,
# MINOSD_RELEASE_SIGN, which the workflow sets to "true" only while the
# repository is public, and MINOSD_CLIENTS_LIST, the sums of the minosctl
# archives the hub's image carries, which attach.sh holds.
set -euo pipefail

mode=${1:?usage: $0 snapshot|build|publish}
: "${GORELEASER:?}" "${SYFT:?}"

fail() { echo "release: $*" >&2; exit 1; }

cd "$(git rev-parse --show-toplevel)"
config=build/release/goreleaser.yaml

# The SBOM step runs sbom.sh with syft; signing runs cosign by name.
SYFT="$(cd "$(dirname "$SYFT")" && pwd)/$(basename "$SYFT")"
export SYFT MINOSD_RELEASE_SBOM="$PWD/build/release/sbom.sh"

# The hub embeds the web interface from web/dist (the tag webui in the
# configuration); the make targets build it first.
[ -f web/dist/index.html ] || fail "web/dist is not built; the hub embeds the interface: run make web-build first"

# Nothing from the caller's Go settings may change what is built.
unset GOFLAGS GOEXPERIMENT GOAMD64 GOARM64
# Set below only when this run signs.
unset MINOSD_RELEASE_SIGNED

# attach.sh is published as a release file (goreleaser.yaml, extra_files);
# only publish writes it, from the list of minosctl sums the hub's image
# carries. Removed first in every mode, so that no run takes an old one.
extra=tmp/_release-extra
rm -rf "$extra"

case $mode in
snapshot)
  # goreleaser reads the commit, its time and the tag only when it can also
  # read the address of a remote; otherwise a snapshot goes on with a
  # placeholder commit, which makes two builds differ. A checkout without a
  # remote is given the project's address for this run only, through the
  # environment; nothing is written to its git configuration.
  if [ -z "$(git remote)" ]; then
    echo "release: this checkout has no git remote; goreleaser is given https://github.com/minosfleet/minosd.git for this run"
    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=remote.origin.url \
      GIT_CONFIG_VALUE_0=https://github.com/minosfleet/minosd.git
  fi
  # A tree with uncommitted changes is not the commit: its snapshot version
  # ends in -dirty (see snapshot.version_template), as the image's does.
  dirty=false
  [ -z "$(git status --porcelain)" ] || dirty=true
  "$GORELEASER" release --config "$config" --snapshot --clean --skip=sign
  # A snapshot ignores errors in reading git; refuse a build that did not
  # see this commit, or that names a dirty tree after a clean commit.
  head=$(git rev-parse HEAD)
  grep -q "\"commit\":\"$head\"" dist/metadata.json ||
    fail "goreleaser did not build commit $head (see \"getting and validating git state\" above); dist/ is not a build of this commit"
  if [ "$dirty" = true ]; then
    grep -q '"version":"[^"]*-dirty"' dist/metadata.json ||
      fail "the tree has uncommitted changes, and the snapshot version does not end in -dirty"
    echo "release: the tree has uncommitted changes; this snapshot is marked -dirty and is not a build of $head"
  else
    ! grep -q '"version":"[^"]*-dirty"' dist/metadata.json ||
      fail "the tree is clean, and the snapshot version ends in -dirty"
  fi
  # Every SBOM must list what its binary records, with the namespace and
  # time sbom.sh writes, and every binary must come from this commit.
  created=$(TZ=UTC0 git show -s --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ HEAD)
  go run -tags devtool ./build/release/sbomcheck -dist dist \
    -commit "$head" -created "$created" -dirty="$dirty" ||
    fail "the SBOMs or the binaries in dist/ are not what this commit builds (see sbomcheck above)"
  ;;
build)
  # The same archives as publish builds a moment later from the same
  # commit: goreleaser's archives do not depend on the run (make
  # release-reproducible), and the release job compares the minosctl
  # archives' sums with those the hub's image carries.
  [ "${GITHUB_ACTIONS:-}" = true ] || fail "build runs only in the release workflow; use snapshot"
  [ "${GITHUB_REF_TYPE:-}" = tag ] || fail "build runs only on a tag push"
  tag=${GITHUB_REF_NAME:-}
  [[ $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$ ]] || fail "tag '$tag' is not a release version (vX.Y.Z or vX.Y.Z-alpha.N, -beta.N, -rc.N)"
  [ "$(git rev-parse HEAD)" = "$(git rev-parse "refs/tags/$tag^{commit}")" ] ||
    fail "HEAD is not the commit of $tag"
  [ -z "$(git status --porcelain)" ] || fail "the tree has changes; a release is built from the commit only"
  exec "$GORELEASER" release --config "$config" --clean --skip=publish,sign,sbom
  ;;
publish)
  [ "${GITHUB_ACTIONS:-}" = true ] || fail "publish runs only in the release workflow"
  [ "${GITHUB_REF_TYPE:-}" = tag ] || fail "publish runs only on a tag push"
  tag=${GITHUB_REF_NAME:-}
  [[ $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$ ]] || fail "tag '$tag' is not a release version (vX.Y.Z or vX.Y.Z-alpha.N, -beta.N, -rc.N)"
  : "${GITHUB_TOKEN:?publish needs GITHUB_TOKEN}" "${GITHUB_REPOSITORY:?}"
  # The release notes list what the images job published; without it the
  # draft would name no digest.
  for v in MINOSD_IMAGES_REGISTRY MINOSD_IMAGE_HUB MINOSD_IMAGE_AGENT MINOSD_IMAGE_MANAGE MINOSD_CHART_DIGEST; do
    [ -n "${!v:-}" ] || fail "$v is not set: the images job published nothing this release can name"
  done
  [ "$(git rev-parse HEAD)" = "$(git rev-parse "refs/tags/$tag^{commit}")" ] ||
    fail "HEAD is not the commit of $tag"
  git merge-base --is-ancestor HEAD refs/remotes/origin/main ||
    fail "$tag is not on main"
  [ -z "$(git status --porcelain)" ] || fail "the tree has changes; a release is built from the commit only"
  # The attach line's script, with the sums of the minosctl archives the
  # hub's image carries (the images job's list); the release job then
  # checks that this release publishes those archives.
  [ -n "${MINOSD_CLIENTS_LIST:-}" ] || fail "MINOSD_CLIENTS_LIST is not set: attach.sh needs the sums of the minosctl archives the hub's image carries"
  mkdir -p "$extra"
  printf '%s\n' "$MINOSD_CLIENTS_LIST" >"$extra/clients.txt"
  go run -tags devtool ./build/release/attachscript -version "$tag" -list "$extra/clients.txt" -o "$extra/attach.sh" ||
    fail "attach.sh cannot be written"
  rm -f "$extra/clients.txt"
  [ -s "$extra/attach.sh" ] || fail "attach.sh was not written"
  skip=()
  case ${MINOSD_RELEASE_SIGN:-} in
  true | false) ;;
  *) fail "MINOSD_RELEASE_SIGN is '${MINOSD_RELEASE_SIGN:-}', not true or false" ;;
  esac
  if [ "$MINOSD_RELEASE_SIGN" = true ]; then
    # Keyless signing takes this run's OIDC token: only GitHub's own
    # runners sign, as for the images.
    [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ] ||
      fail "the repository is public and this runner is '${RUNNER_ENVIRONMENT:-unknown}': a release is signed on a GitHub-hosted runner only"
    : "${COSIGN:?signing needs COSIGN}"
    PATH="$(cd "$(dirname "$COSIGN")" && pwd):$PATH"
    # The release notes give the cosign and attestation steps only then.
    export MINOSD_RELEASE_SIGNED=1
    echo "release: the repository is public; checksums and SBOMs are signed with keyless cosign"
  else
    skip=(--skip=sign)
    echo "release: the repository is not public; nothing is signed"
  fi
  exec "$GORELEASER" release --config "$config" --clean ${skip[@]+"${skip[@]}"}
  ;;
*)
  fail "unknown mode '$mode'; use snapshot, build or publish"
  ;;
esac
