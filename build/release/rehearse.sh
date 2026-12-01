#!/usr/bin/env bash
# make release-images-rehearse: the publishing path of build/release/images.sh
# against a registry that lives for the run, four times:
#
#   1. a first release: everything is pushed, signed and read back;
#   2. the same again (a re-run of the workflow): every image is "already
#      this build" and the chart is reused, nothing moves;
#   3. the chart's version replaced in the registry by another chart: the
#      run must stop, because a published chart is not replaced;
#   4. one release tag pointed at another digest: the run must stop,
#      because a published tag is not moved.
#
# Runs 3 and 4 are expected to fail; the rehearsal fails when they do not,
# or when they fail for another reason than the one they test.
#
#   build/release/rehearse.sh REGISTRY
#
# Takes what images.sh takes (HELM, SYFT, KO, COSIGN, MAKE, MINOSD_VERSION).
set -euo pipefail
registry=${1:?usage: $0 REGISTRY}
cd "$(git rev-parse --show-toplevel)"

fail() { echo "release-images-rehearse: $*" >&2; exit 1; }
say() { echo "release-images-rehearse: $*"; }
logs=$(mktemp -d)
trap 'rm -rf "$logs"' EXIT

run() { # run NAME: images.sh rehearse, its output in $logs/NAME
  local rc=0
  build/release/images.sh rehearse "$registry" >"$logs/$1" 2>&1 || rc=$?
  sed "s/^/  [$1] /" "$logs/$1"
  return $rc
}
expect_refusal() { # expect_refusal NAME TEXT
  if run "$1"; then fail "run $1 passed; it had to stop with: $2"; fi
  grep -q -F -- "$2" "$logs/$1" || fail "run $1 stopped, but not with: $2"
  say "run $1 stopped as it must: $2"
}

say "run 1: a first release"
run first || fail "the first release failed"

say "run 2: the same release again"
run again || fail "the re-run failed"
[ "$(grep -c 'is already this build; it is not pushed again' "$logs/again")" = 3 ] ||
  fail "the re-run did not find all three images already published"
grep -q "is this build's; it is not pushed again" "$logs/again" ||
  fail "the re-run did not reuse the chart"

version=$(awk '$1 == "charts/minosd" { print $2 }' tmp/_release-images/published.txt)
[ -n "$version" ] || fail "no chart version in tmp/_release-images/published.txt"
tag=$(awk '$1 == "minosd" { print $2 }' tmp/_release-images/published.txt)
hub=$(awk '$1 == "minosd" { print $3 }' tmp/_release-images/published.txt)

say "run 3: another chart under version $version"
other=$logs/other-chart
mkdir -p "$other"
"$HELM" package deploy/helm/minosd --version "$version" -d "$other" >/dev/null
"$HELM" push "$other/minosd-$version.tgz" "oci://$registry/charts" --plain-http >/dev/null 2>&1 ||
  fail "could not push another chart for run 3"
expect_refusal chart "is not the chart this build packages: a published chart is not replaced"

say "run 4: minosd-agent:$tag pointed at the hub's image"
docker buildx imagetools create --tag "$registry/minosd-agent:$tag" "$registry/minosd@$hub" >/dev/null 2>&1 ||
  fail "could not move the tag for run 4"
expect_refusal moved "a published tag is not moved"

say "the release path, its re-run and both refusals behave as they must"
