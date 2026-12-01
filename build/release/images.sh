#!/usr/bin/env bash
# The images and the Helm chart of a release (see docs/release.md).
#
#   build/release/images.sh snapshot           build nothing new: take the three
#                                              images the make targets built into
#                                              tmp/_image, write an SBOM of each
#                                              image for each platform, and
#                                              package the chart with its
#                                              defaults pinned to those images;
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
# The images are pushed by building them again with ko, with the flags of
# the build that was checked; the push fails unless the digest is the one
# that build gave. So what is pushed is what make image-build,
# agent-image-build and agent-manage-image-build checked.
#
# Takes HELM, SYFT, MAKE and MINOSD_VERSION from the environment, and COSIGN
# when publish signs (the Makefile sets them). publish also reads what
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
  [ "${GITHUB_REF_TYPE:-}" = tag ] || fail "publish runs only on a tag push"
  tag=${GITHUB_REF_NAME:-}
  [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || fail "tag '$tag' is not a release version (vX.Y.Z or vX.Y.Z-suffix)"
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
# the version and appVersion come from the tag, and the defaults name the
# images of this release by digest. Each line that is set must be there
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
set_line() {
  local from=$1 to=$2 count
  count=$(grep -c -x -F -- "$from" "$values" || true)
  [ "$count" = 1 ] || fail "values.yaml has the line '$from' $count times, not once; the release cannot pin the chart's images"
  awk -v from="$from" -v to="$to" '$0 == from { print to; next } { print }' "$values" > "$values.new"
  mv "$values.new" "$values"
}
set_line '  repository: ghcr.io/minosfleet/minosd' "  repository: $registry/minosd"
set_line '  digest: ""' "  digest: \"$(digest "minosd")\""
set_line '  agentImage: ""' "  agentImage: \"$(ref minosd-agent)\""
set_line '  agentManageImage: ""' "  agentManageImage: \"$(ref minosd-agent-manage)\""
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
rendered=$("$HELM" template minosd "$chart" -f "$chart_src/ci/minimal-values.yaml")
grep -q -x -F "          image: \"$registry/minosd@$(digest "minosd")\"" <<<"$rendered" ||
  fail "the packaged chart does not run the hub's image $registry/minosd@$(digest "minosd")"
for pair in MINOSD_AGENT_IMAGE:minosd-agent MINOSD_AGENT_MANAGE_IMAGE:minosd-agent-manage; do
  env=${pair%%:*} n=${pair#*:}
  grep -A1 -x -F "            - name: $env" <<<"$rendered" | grep -q -x -F "              value: \"$(ref "$n")\"" ||
    fail "the packaged chart does not give the hub $env=$(ref "$n")"
done

{
  for n in "${names[@]}"; do echo "$(ref "$n")"; done
  echo "$registry/charts/minosd:$chart_version ($(basename "$chart"))"
} > "$out/images.txt"
say "the images and the chart of $version, for $registry:"
sed 's/^/  /' "$out/images.txt"

[ "$mode" != snapshot ] || { say "snapshot: nothing pushed, nothing signed"; exit 0; }

# From here on, a registry is written. The logins go to a directory of their
# own, removed on exit, so that no credential stays on the runner.
auth=$(mktemp -d)
trap 'rm -rf "$auth"' EXIT
export DOCKER_CONFIG=$auth/docker
mkdir -p "$DOCKER_CONFIG"
helm_auth=(--registry-config "$auth/helm-registry.json")
if [ "$mode" = publish ]; then
  : "${KO:?publish needs KO}"
  # ko and cosign read the docker configuration; helm keeps its own.
  printf '%s' "$GITHUB_TOKEN" | "$KO" login ghcr.io --username "$GITHUB_ACTOR" --password-stdin >/dev/null
  printf '%s' "$GITHUB_TOKEN" | "$HELM" registry login ghcr.io --username "$GITHUB_ACTOR" --password-stdin "${helm_auth[@]}" >/dev/null 2>&1 ||
    fail "helm could not sign in to ghcr.io"
fi

for n in "${names[@]}"; do
  "$MAKE" --no-print-directory "$(push_target "$n")" IMAGE_PUSH_REPO="$registry/$n" IMAGE_PUSH_TAG="$version" ||
    fail "ko could not push $n to $registry/$n"
  pushed=$(cat "$work/$(layout "$n")-push.digest")
  [ "$pushed" = "$(digest "$n")" ] ||
    fail "$registry/$n:$version was pushed as $pushed, and the build that was checked is $(digest "$n"): the two builds differ, and nothing may sign the pushed one"
  say "pushed $(ref "$n")"
done

push_out=$("$HELM" push "$chart" "oci://$registry/charts" "${helm_auth[@]}" ${plain_http[@]+"${plain_http[@]}"} 2>&1) ||
  fail "helm could not push the chart: $push_out"
chart_digest=$(sed -n 's/^Digest: \(sha256:[0-9a-f]\{64\}\)$/\1/p' <<<"$push_out")
[[ $chart_digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "helm push printed no digest: $push_out"
say "pushed $registry/charts/minosd:$chart_version@$chart_digest"
echo "$registry/charts/minosd:$chart_version@$chart_digest" > "$out/chart.ref"

if [ "$mode" = rehearse ]; then
  # Read back what the registry holds under each tag: the digest of the
  # manifest it serves must be the one that was built and pushed.
  served() {
    curl -fsS -H 'Accept: application/vnd.oci.image.index.v1+json' -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
      "http://$registry/v2/$1/manifests/$2" | sha256sum | cut -d' ' -f1
  }
  for n in "${names[@]}"; do
    [ "sha256:$(served "$n" "$version")" = "$(digest "$n")" ] || fail "the registry serves another $n:$version than $(digest "$n")"
  done
  [ "sha256:$(served charts/minosd "$chart_version")" = "$chart_digest" ] || fail "the registry serves another chart than $chart_digest"
  say "rehearse: the registry serves each image and the chart under its tag with the digest that was built; nothing signed"
  exit 0
fi

{
  echo "registry=$registry"
  for n in "${names[@]}"; do echo "$n=$(digest "$n")"; done
  echo "chart=$chart_digest"
} >> "$GITHUB_OUTPUT"

if [ "${MINOSD_RELEASE_SIGN:-}" != true ]; then
  say "the repository is not public; the images and the chart are not signed, and their SBOMs are not attached"
  exit 0
fi
: "${COSIGN:?signing needs COSIGN}"
# Keyless: cosign takes the workflow's OIDC token, and the certificate names
# this workflow at this tag. Everything is signed by digest.
for n in "${names[@]}"; do
  "$COSIGN" sign --yes "$registry/$n@$(digest "$n")"
  for arch in amd64 arm64; do
    "$COSIGN" attest --yes --type spdxjson \
      --predicate "$out/${n}_${chart_version}_linux_${arch}.image.sbom.json" "$registry/$n@$(digest "$n")"
  done
done
"$COSIGN" sign --yes "$registry/charts/minosd@$chart_digest"
say "signed the three images and the chart, and attached the SBOMs of the images"
