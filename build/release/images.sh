#!/usr/bin/env bash
# The images and the Helm chart of a release (see docs/release.md).
#
#   build/release/images.sh snapshot           build nothing new: take the three
#                                              images the make targets built into
#                                              tmp/_image, write an SBOM of each
#                                              image for each platform, and
#                                              package the chart with its
#                                              default pinned to the hub's image;
#                                              nothing is pushed or signed
#   build/release/images.sh rehearse REGISTRY  the same, then push the images
#                                              and the chart to a registry that
#                                              speaks plain HTTP on localhost,
#                                              and read back what it holds
#   build/release/images.sh publish            the release workflow only: the
#                                              same, then push to ghcr.io under
#                                              the repository's owner, and sign
#                                              when MINOSD_RELEASE_SIGN is true
#
# What is published is what make image-build, agent-image-build and
# agent-manage-image-build checked. Before anything is pushed, a release tag
# that already exists must name the same digest (a re-run), or the release
# stops: a published tag is never moved. Each image is then built again by
# ko with the flags of the checked build and pushed under a staging tag,
# staging-<commit>; only when all three have the checked digests do they get
# the release tag (docker buildx imagetools create, onto the digest), and
# then the chart is pushed. Each signature carries the artifact's name and
# version as annotations.
#
# Takes HELM, SYFT, MAKE, MINOSD_VERSION and, to push, COSIGN from the
# environment (the Makefile sets them), and IMAGE_CLIENTS, the directory of
# minosctl archives the hub's image carries (required to publish), and needs docker buildx to push. publish also reads what
# GitHub Actions sets: GITHUB_ACTIONS, GITHUB_REF_TYPE, GITHUB_REF_NAME,
# GITHUB_REPOSITORY, GITHUB_REPOSITORY_OWNER, GITHUB_ACTOR, GITHUB_OUTPUT and
# GITHUB_TOKEN. The token is passed to the registry logins on standard input
# and is never written to a file of the tree, an argument or a log line;
# the logins live in a directory that is removed when the script exits.
set -euo pipefail

mode=${1:?usage: $0 snapshot | rehearse REGISTRY | publish}
: "${HELM:?}" "${SYFT:?}" "${MAKE:?}" "${MINOSD_VERSION:?}"

fail() { echo "release-images: $*" >&2; exit 1; }
say() { echo "release-images: $*"; }

cd "$(git rev-parse --show-toplevel)"

work=tmp/_image
out=tmp/_release-images
chart_src=deploy/helm/minosd
# The images by the names the chart, minosctl and the documentation use;
# build/release/refs-check.sh holds them to the same names.
names=(minosd minosd-agent minosd-agent-manage)
layout() {
  case $1 in
  minosd) echo oci ;;
  minosd-agent) echo agent-oci ;;
  minosd-agent-manage) echo agent-manage-oci ;;
  esac
}
push_target() {
  case $1 in
  minosd) echo image-push ;;
  minosd-agent) echo agent-image-push ;;
  minosd-agent-manage) echo agent-manage-image-push ;;
  esac
}

version=$MINOSD_VERSION
plain_http=()
case $mode in
snapshot)
  registry=ghcr.io/minosfleet
  ;;
rehearse)
  registry=${2:?usage: $0 rehearse REGISTRY}
  [[ $registry =~ ^(localhost|127\.0\.0\.1):[0-9]+$ ]] || fail "rehearse pushes only to a registry on localhost, not to '$registry'"
  plain_http=(--plain-http)
  ;;
publish)
  [ "${GITHUB_ACTIONS:-}" = true ] || fail "publish runs only in the release workflow"
  # The hub's image of a release carries the release's minosctl, which the
  # attach line fetches from the hub (make release-clients writes it).
  [ -n "${IMAGE_CLIENTS:-}" ] || fail "publish needs IMAGE_CLIENTS: the hub's image of a release carries its minosctl (make release-clients)"
  [ "${GITHUB_REF_TYPE:-}" = tag ] || fail "publish runs only on a tag push"
  tag=${GITHUB_REF_NAME:-}
  [[ $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$ ]] || fail "tag '$tag' is not a release version (vX.Y.Z or vX.Y.Z-alpha.N, -beta.N, -rc.N): its hub would have no agent images"
  [ "$(git rev-parse HEAD)" = "$(git rev-parse "refs/tags/$tag^{commit}")" ] || fail "HEAD is not the commit of $tag"
  git merge-base --is-ancestor HEAD refs/remotes/origin/main || fail "$tag is not on main"
  [ -z "$(git status --porcelain)" ] || fail "the tree has changes; a release is built from the commit only"
  [ "$version" = "$tag" ] || fail "the images were built as version '$version', not as the tag $tag"
  : "${GITHUB_TOKEN:?publish needs GITHUB_TOKEN}" "${GITHUB_REPOSITORY_OWNER:?}" "${GITHUB_REPOSITORY:?}" "${GITHUB_ACTOR:?}" "${GITHUB_OUTPUT:?}"
  owner=$(printf '%s' "$GITHUB_REPOSITORY_OWNER" | tr '[:upper:]' '[:lower:]')
  [[ $owner =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$ ]] || fail "the repository owner '$owner' is not a registry namespace"
  registry=ghcr.io/$owner
  ;;
*)
  fail "unknown mode '$mode'; use snapshot, rehearse or publish"
  ;;
esac

# The chart's version is SemVer without the v. A build that is not on a
# version tag (git describe gives a bare commit) is versioned 0.0.0-snapshot.
chart_version=${version#v}
semver='^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'
if ! [[ $chart_version =~ $semver ]]; then
  [ "$mode" != publish ] || fail "version '$version' is not SemVer"
  chart_version=0.0.0-snapshot.$version
  [[ $chart_version =~ $semver ]] || fail "cannot make a chart version of '$version'"
fi

rm -rf "$out" && mkdir -p "$out"

# The digests the checked builds gave.
digest() { cat "$work/$(layout "$1").digest"; }
for n in "${names[@]}"; do
  l=$work/$(layout "$n")
  [ -f "$l/index.json" ] && [ -s "$l.digest" ] || fail "$l is not built: run make $(push_target "$n" | sed 's/-push$/-build/')"
  [[ $(digest "$n") =~ ^sha256:[0-9a-f]{64}$ ]] || fail "$l.digest does not hold a digest"
done
ref() { echo "$registry/$1:$version@$(digest "$1")"; }

# An SBOM of each image for each platform, from what is in the image.
for n in "${names[@]}"; do
  for arch in amd64 arm64; do
    sbom=$out/${n}_${chart_version}_linux_${arch}.image.sbom.json
    SYFT_CHECK_FOR_APP_UPDATE=false "$SYFT" scan "oci-dir:$work/$(layout "$n")" \
      --platform "linux/$arch" -o "spdx-json=$sbom" -q ||
      fail "syft could not read the image $n for linux/$arch"
    grep -q '"name": *"github.com/minosfleet/minosd"' "$sbom" ||
      fail "the SBOM of $n for linux/$arch does not list the module github.com/minosfleet/minosd: it is not an SBOM of this image"
  done
done

# The chart. The tree's Chart.yaml holds a placeholder (or this version);
# the version and appVersion come from the tag, and the default names the
# hub's image of this release by digest. The agent images are not set: the
# hub resolves those of its own version and checks their signatures. Each line that is set must be there
# exactly once, as it is written in values.yaml, or the release stops.
for f in version appVersion; do
  v=$(sed -n "s/^$f: *\"\{0,1\}\([^\"]*\)\"\{0,1\}$/\1/p" "$chart_src/Chart.yaml")
  case $f:$v in
  version:0.0.0-dev | appVersion:0.0.0-dev | "version:$chart_version" | "appVersion:$version") ;;
  *) fail "$chart_src/Chart.yaml has $f '$v'; the release sets it from the tag: leave 0.0.0-dev or write $([ $f = version ] && echo "$chart_version" || echo "$version")" ;;
  esac
done
cp -R "$chart_src" "$out/chart"
values=$out/chart/values.yaml
# set_line FROM TO [FILE]: replace the one line FROM of FILE (values.yaml).
set_line() {
  local from=$1 to=$2 file=${3:-$values} count
  count=$(grep -c -x -F -- "$from" "$file" || true)
  [ "$count" = 1 ] || fail "$(basename "$file") has the line '$from' $count times, not once; the release cannot set it"
  awk -v from="$from" -v to="$to" '$0 == from { print to; next } { print }' "$file" > "$file.new"
  mv "$file.new" "$file"
}
set_line '  repository: ghcr.io/minosfleet/minosd' "  repository: $registry/minosd"
set_line '  digest: ""' "  digest: \"$(digest "minosd")\""
# Artifact Hub's pre-release mark: a SemVer pre-release has a hyphen.
prerelease=false; [[ $chart_version != *-* ]] || prerelease=true
set_line '  artifacthub.io/prerelease: "true"' "  artifacthub.io/prerelease: \"$prerelease\"" "$out/chart/Chart.yaml"
# helm writes each file's modification time into the archive: the
# commit's time, not the time of this build.
epoch=$(git log -1 --format=%ct)
find "$out/chart" -exec touch -h -d "@$epoch" {} +
"$HELM" package "$out/chart" --version "$chart_version" --app-version "$version" -d "$out" >/dev/null
chart=$out/minosd-$chart_version.tgz
[ -f "$chart" ] || fail "helm package wrote no $chart"
rm -rf "$out/chart"

# Read the package back: its version, and what it renders.
shown=$("$HELM" show chart "$chart")
grep -q -x "version: $chart_version" <<<"$shown" || fail "the packaged chart's version is not $chart_version"
grep -q -x "appVersion: $version" <<<"$shown" || fail "the packaged chart's appVersion is not $version"
grep -q -x "  artifacthub.io/prerelease: \"$prerelease\"" <<<"$shown" ||
  fail "the packaged chart's artifacthub.io/prerelease is not \"$prerelease\""
# The escape of the source tree's chart is refused by the chart of a
# release: it never runs an image by tag.
if escaped=$("$HELM" template minosd "$chart" -f "$chart_src/ci/minimal-values.yaml" \
    --set image.digest= --set image.allowTagOnly=true 2>&1); then
  fail "the packaged chart renders with image.allowTagOnly and no digest; a release's chart must refuse it"
fi
grep -q 'minosd: image.allowTagOnly is true and image.digest is empty, but this is the chart' <<<"$escaped" ||
  fail "the packaged chart refuses image.allowTagOnly, but not for being a release's chart: $escaped"
rendered=$("$HELM" template minosd "$chart" -f "$chart_src/ci/minimal-values.yaml")
grep -q -x -F "          image: \"$registry/minosd@$(digest "minosd")\"" <<<"$rendered" ||
  fail "the packaged chart does not run the hub's image $registry/minosd@$(digest "minosd")"
# The agent images are not the chart's: the hub hands out those of its own
# release, whose signatures it checks. The packaged chart names none.
for env in MINOSD_AGENT_IMAGE MINOSD_AGENT_MANAGE_IMAGE MINOSD_AGENT_REGISTRY; do
  ! grep -q -F -- "- name: $env" <<<"$rendered" ||
    fail "the packaged chart gives the hub $env: the agent images are the hub's own release's, and the chart names none"
done

{
  for n in "${names[@]}"; do echo "$(ref "$n")"; done
  echo "$registry/charts/minosd:$chart_version ($(basename "$chart"))"
} > "$out/images.txt"
say "the images and the chart of $version, for $registry:"
sed 's/^/  /' "$out/images.txt"

[ "$mode" != snapshot ] || { say "snapshot: nothing pushed, nothing signed"; exit 0; }

: "${COSIGN:?$mode needs COSIGN}"
command -v docker >/dev/null && docker buildx version >/dev/null 2>&1 ||
  fail "$mode needs docker buildx, which puts the release tags on the pushed images"
sign=false
if [ "$mode" = publish ]; then
  case ${MINOSD_RELEASE_SIGN:-} in
  true) sign=true ;;
  false) ;;
  *) fail "MINOSD_RELEASE_SIGN is '${MINOSD_RELEASE_SIGN:-}', not true or false" ;;
  esac
  # Keyless signing takes this run's OIDC token; a runner that also runs
  # other work could have it taken. Only GitHub's own runners sign.
  [ "$sign" = false ] || [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ] ||
    fail "the repository is public and this runner is '${RUNNER_ENVIRONMENT:-unknown}': a release is signed on a GitHub-hosted runner only"
fi

# From here on, a registry is written. The logins go to a directory of their
# own, removed on exit, so that no credential stays on the runner.
auth=$(mktemp -d)
trap 'rm -rf "$auth"' EXIT
export DOCKER_CONFIG=$auth/docker
mkdir -p "$DOCKER_CONFIG"
helm_auth=(--registry-config "$auth/helm-registry.json")
if [ "$mode" = publish ]; then
  : "${KO:?publish needs KO}"
  # ko, buildx and cosign read the docker configuration; helm keeps its own.
  printf '%s' "$GITHUB_TOKEN" | "$KO" login ghcr.io --username "$GITHUB_ACTOR" --password-stdin >/dev/null
  printf '%s' "$GITHUB_TOKEN" | "$HELM" registry login ghcr.io --username "$GITHUB_ACTOR" --password-stdin "${helm_auth[@]}" >/dev/null 2>&1 ||
    fail "helm could not sign in to ghcr.io"
fi

# Signatures, each naming what it signs: cosign binds a signature to a
# digest, not to a repository name, so every signature carries the
# artifact's name and version, and the documented verification asks for
# them. The rehearsal signs with a key made for the run and never uploads
# to the transparency log; publish signs keyless.
if [ "$mode" = rehearse ]; then
  (cd "$auth" && COSIGN_PASSWORD= "$COSIGN" generate-key-pair >/dev/null 2>&1) || fail "cosign could not make a key for the rehearsal"
  key=(--key "$auth/cosign.key" --tlog-upload=false --use-signing-config=false --allow-http-registry)
  check=(--key "$auth/cosign.pub" --insecure-ignore-tlog=true --allow-http-registry)
  export COSIGN_PASSWORD=
  sign=true
else
  key=()
fi

# tag_digest REF: the digest the registry serves under REF, or nothing when
# the registry says there is none. Anything else it says stops the release.
tag_digest() {
  # The digest of a manifest is the sha256 of its bytes as the registry
  # serves them; --raw prints those bytes.
  if docker buildx imagetools inspect "$1" --raw >"$auth/raw" 2>"$auth/inspect.err"; then
    echo "sha256:$(sha256sum <"$auth/raw" | cut -d' ' -f1)"
  elif grep -q -i 'not found' "$auth/inspect.err"; then
    echo ""
  else
    fail "cannot read $1 from the registry: $(head -c 400 "$auth/inspect.err")"
  fi
}

# 1. Before anything is pushed: a release tag that exists names the same
# image, or the release stops. A published tag is never moved.
pending=()
for n in "${names[@]}"; do
  have=$(tag_digest "$registry/$n:$version")
  if [ -z "$have" ]; then
    pending+=("$n")
  elif [ "$have" = "$(digest "$n")" ]; then
    say "$registry/$n:$version is already this build; it is not pushed again"
  else
    fail "$registry/$n:$version exists as $have, and this build is $(digest "$n"): a published tag is not moved"
  fi
done
# A chart version that exists is reused only when it is, byte for byte, the
# chart this run packaged (the packaging is fixed by the commit).
chart_have=""
pulled=$auth/pulled
mkdir -p "$pulled"
if pull_out=$("$HELM" pull "oci://$registry/charts/minosd" --version "$chart_version" -d "$pulled" "${helm_auth[@]}" ${plain_http[@]+"${plain_http[@]}"} 2>&1); then
  chart_have=$(sed -n 's/^Digest: \(sha256:[0-9a-f]\{64\}\)$/\1/p' <<<"$pull_out")
  [ -n "$chart_have" ] || fail "helm pulled the chart $chart_version and printed no digest: $pull_out"
  cmp -s "$pulled/minosd-$chart_version.tgz" "$chart" ||
    fail "the chart $chart_version is already published ($chart_have) and is not the chart this build packages: a published chart is not replaced"
  say "the chart $chart_version is already published ($chart_have) and is this build's; it is not pushed again"
elif ! grep -q -i 'not found' <<<"$pull_out"; then
  fail "cannot read the chart $chart_version from the registry: $(head -c 400 <<<"$pull_out")"
fi

# 2. Each image goes under a staging tag first, built again with the flags
# of the checked build; it must have the checked digest.
staging=staging-$(git rev-parse --short=12 HEAD)
for n in ${pending[@]+"${pending[@]}"}; do
  "$MAKE" --no-print-directory "$(push_target "$n")" IMAGE_PUSH_REPO="$registry/$n" IMAGE_PUSH_TAG="$staging" ||
    fail "ko could not push $n to $registry/$n:$staging"
  pushed=$(cat "$work/$(layout "$n")-push.digest")
  [ "$pushed" = "$(digest "$n")" ] ||
    fail "$registry/$n:$staging was pushed as $pushed, and the build that was checked is $(digest "$n"): the two builds differ; nothing is tagged $version"
  say "staged $registry/$n:$staging@$pushed, the checked build"
done

# 3. The images are signed by digest, and their SBOMs attached, before any
# release tag names them: a release tag never names an unsigned image.
if [ "$sign" = true ]; then
  for n in "${names[@]}"; do
    "$COSIGN" sign --yes ${key[@]+"${key[@]}"} -a "image=$n" -a "version=$version" "$registry/$n@$(digest "$n")"
    for arch in amd64 arm64; do
      "$COSIGN" attest --yes ${key[@]+"${key[@]}"} --type spdxjson \
        --predicate "$out/${n}_${chart_version}_linux_${arch}.image.sbom.json" "$registry/$n@$(digest "$n")"
    done
  done
  say "signed the three images by digest, each with its name and version, and attached their SBOMs"
fi

# 4. Only now the release tags, onto the staged digests, read back.
for n in ${pending[@]+"${pending[@]}"}; do
  docker buildx imagetools create --tag "$registry/$n:$version" "$registry/$n@$(digest "$n")" >/dev/null 2>"$auth/create.err" ||
    fail "could not tag $registry/$n:$version: $(head -c 400 "$auth/create.err")"
  served=$(tag_digest "$registry/$n:$version")
  [ "$served" = "$(digest "$n")" ] ||
    fail "$registry/$n:$version serves $served after tagging, not $(digest "$n"); its manifest begins: $(head -c 300 "$auth/raw")"
  say "tagged $(ref "$n")"
done

# 5. The chart, which names the hub's digest, then its signature.
if [ -n "$chart_have" ]; then
  chart_digest=$chart_have
else
  push_out=$("$HELM" push "$chart" "oci://$registry/charts" "${helm_auth[@]}" ${plain_http[@]+"${plain_http[@]}"} 2>&1) ||
    fail "helm could not push the chart: $push_out"
  chart_digest=$(sed -n 's/^Digest: \(sha256:[0-9a-f]\{64\}\)$/\1/p' <<<"$push_out")
  [[ $chart_digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "helm push printed no digest: $push_out"
  say "pushed $registry/charts/minosd:$chart_version@$chart_digest"
fi
if [ "$sign" = true ]; then
  "$COSIGN" sign --yes ${key[@]+"${key[@]}"} -a image=charts/minosd -a "version=$version" "$registry/charts/minosd@$chart_digest"
  say "signed the chart by digest, with its name and version"
fi

{
  for n in "${names[@]}"; do echo "$n $version $(digest "$n")"; done
  echo "charts/minosd $chart_version $chart_digest"
} > "$out/published.txt"
if [ "$mode" = publish ]; then
  {
    echo "registry=$registry"
    for n in "${names[@]}"; do echo "$n=$(digest "$n")"; done
    echo "chart=$chart_digest"
    echo "chart-version=$chart_version"
  } >> "$GITHUB_OUTPUT"
  [ "$sign" = true ] || say "the repository is not public; the images and the chart are not signed, and their SBOMs are not attached"
  exit 0
fi

# The rehearsal reads back what was signed, as the documentation tells an
# owner to: each signature with its name, and none under another name.
for n in "${names[@]}" charts/minosd; do
  d=$( [ "$n" = charts/minosd ] && echo "$chart_digest" || digest "$n")
  "$COSIGN" verify "${check[@]}" -a "image=$n" -a "version=$version" "$registry/$n@$d" >/dev/null 2>&1 ||
    fail "the signature of $n does not verify with image=$n"
  ! "$COSIGN" verify "${check[@]}" -a image=minosd-other -a "version=$version" "$registry/$n@$d" >/dev/null 2>&1 ||
    fail "the signature of $n verifies under another name: the annotations bind nothing"
done
for n in "${names[@]}"; do
  "$COSIGN" verify-attestation "${check[@]}" --type spdxjson "$registry/$n@$(digest "$n")" >/dev/null 2>&1 ||
    fail "the SBOM attestations of $n do not verify"
done
say "rehearse: staged, compared, signed, tagged, read back and verified with each name; nothing went to a public log"
