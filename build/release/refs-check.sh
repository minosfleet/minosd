#!/usr/bin/env bash
# The names of the published images and of the chart agree everywhere they
# are written: the chart's defaults, the Makefile's image builds, the
# release script, minosctl, the console and the documentation. A release
# pushes under these names (build/release/images.sh), and an owner who
# copies a command from the documentation must get the image it says.
#
#   build/release/refs-check.sh
#
# It fails on:
#   - a reference under ghcr.io/minosfleet/ to anything but the three images
#     and the chart (a misspelt or an old name);
#   - an observe flag or setting (--agent-image, agentImage,
#     MINOSD_AGENT_IMAGE) that names the manage image, or a manage one that
#     names another image than the manage image;
#   - a name missing where the release depends on it: the chart's default
#     repository, the image builds, the release script, the documentation of
#     installing and of releases.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

registry=ghcr.io/minosfleet
images=(minosd minosd-agent minosd-agent-manage)
chart=charts/minosd
bad=0
fail() { echo "refs-check: $*" >&2; bad=1; }

# Every tracked text file a release publishes or builds from, where a
# reference can be written: without generated code, installed packages and
# tests. Tests hold wrong names on purpose (a parser's refusals), and no
# test reaches an owner.
files=()
while IFS= read -r f; do files+=("$f"); done < <(
  git ls-files -- '*.md' '*.go' '*.ts' '*.tsx' '*.tsp' '*.yaml' '*.yml' '*.json' '*.sh' '*.tpl' Makefile |
    grep -v -E '^(web/src/api/gen/|api/openapi|internal/api/(server|client)/|internal/intent/validate/schemas/)' |
    grep -v -E '(_test\.go|\.test\.tsx?|\.spec\.ts)$|^web/e2e/' || true)

# 1. Only the three images and the chart under the project's registry.
while IFS= read -r hit; do
  name=$(sed -n "s|.*${registry//./\\.}/\([a-z0-9._/-]*[a-z0-9]\).*|\1|p" <<<"${hit#*:*:}")
  case $name in
  minosd | minosd-agent | minosd-agent-manage | charts | "$chart") ;;
  *) fail "${hit%%:*}: $registry/$name is not a published image or chart (${images[*]}, $chart)" ;;
  esac
done < <(grep -n -o -E "${registry//./\\.}/[A-Za-z0-9._/-]+" "${files[@]}" /dev/null || true)

# 2. A setting of one mode names that mode's image.
while IFS= read -r hit; do
  fail "${hit%%:*}:$(cut -d: -f2 <<<"$hit"): an observe setting names the manage image: ${hit#*:*:}"
done < <(grep -n -E "(--agent-image[ =]|agentImage[\"']?:[ ]*[\"']?|MINOSD_AGENT_IMAGE=)${registry//./\\.}/minosd-agent-manage\b" "${files[@]}" /dev/null || true)
while IFS= read -r hit; do
  fail "${hit%%:*}:$(cut -d: -f2 <<<"$hit"): a manage setting names another image than minosd-agent-manage: ${hit#*:*:}"
done < <(grep -n -E "(--agent-manage-image[ =]|agentManageImage[\"']?:[ ]*[\"']?|MINOSD_AGENT_MANAGE_IMAGE=)${registry//./\\.}/minosd(-agent)?([:@ \"']|$)" "${files[@]}" /dev/null || true)

# 3. The names where the release depends on them.
need() { # need FILE FIXED-STRING WHY
  grep -q -F -- "$2" "$1" || fail "$1 does not hold '$2': $3"
}
need deploy/helm/minosd/values.yaml "  repository: $registry/minosd" "the chart's default image, which the release pins by digest"
need build/release/images.sh "names=(${images[*]})" "the images the release pushes"
need Makefile "KO_DOCKER_REPO=minosd " "the hub's image build"
need Makefile "ko-build-agent,agent-manage-oci,build/image/manage/.ko.yaml,minosd-agent-manage," "the manage image build"
need Makefile 'KO_DOCKER_REPO=$(or $(3),minosd-agent)' "the agent's image build"
need Makefile "agent-images-check: agent-image-build agent-manage-image-build" "every pull request builds and checks both agent images"
need Makefile "check-hub: agent-images-check" "every pull request builds and checks both agent images"
for doc in docs/install.md docs/release.md; do
  for n in "${images[@]}"; do need "$doc" "$registry/$n" "the documentation names every published image"; done
  need "$doc" "oci://$registry/charts" "the documentation names the published chart"
done

if [ "$bad" -ne 0 ]; then exit 1; fi
echo "refs-check: the images ${images[*]} and the chart $chart under $registry agree in ${#files[@]} files"
