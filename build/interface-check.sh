#!/usr/bin/env bash
# Fails when a hub binary does not carry the web interface built in web/dist,
# for example because it was built without the tag webui and holds the page
# that says the interface is not built in.
#
#   build/interface-check.sh <dist> <binary>...      each binary
#   build/interface-check.sh <dist> --oci <layout>   each minosd binary in the
#                                                    image layers of an OCI
#                                                    layout written by ko
#
# <dist> is the production build the binary should carry (web/dist). A
# binary passes when it holds the reference of index.html to its entry
# script, whose name has a hash of the build in it, and not the marker of
# the placeholder page (web/notbuilt/index.html). Go stores embedded files
# uncompressed, so both are found in the binary as they are on disk.
set -euo pipefail

fail() { echo "interface-check: $*" >&2; exit 1; }

dist=${1:?usage: $0 <dist> <binary>... | $0 <dist> --oci <layout>}
shift
marker=minosd-interface-not-built

[ -f "$dist/index.html" ] || fail "$dist/index.html is missing: build the interface first (make web-build)"
entry=$(grep -o 'src="/assets/index-[A-Za-z0-9_-]*\.js"' "$dist/index.html" | head -n 1 || true)
[ -n "$entry" ] || fail "$dist/index.html names no entry script under /assets/; this check no longer reads the build"
! grep -q "$marker" "$dist/index.html" || fail "$dist/index.html is the placeholder page"

check() {
  local what=$1 bin=$2
  if grep -qaF "$marker" "$bin"; then
    fail "$what holds the page that says the interface is not built in (built without -tags webui?)"
  fi
  grep -qaF "$entry" "$bin" ||
    fail "$what does not hold the interface of $dist (no $entry): built before the interface, or from another build"
  echo "interface-check: $what carries the interface of $dist ($entry)"
}

if [ "${1:-}" = --oci ]; then
  layout=${2:?usage: $0 <dist> --oci <layout>}
  [ -d "$layout/blobs/sha256" ] || fail "$layout is not an OCI layout"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  found=0
  for blob in "$layout"/blobs/sha256/*; do
    # Layers are gzip tar archives; the manifests and configs are not, and
    # tar refuses them.
    path=$(tar -tzf "$blob" 2>/dev/null | grep -E '^(\./|/)?ko-app/minosd$' | head -n 1 || true)
    [ -n "$path" ] || continue
    tar -xzOf "$blob" "$path" 2>/dev/null >"$tmp/minosd" || fail "cannot read $path from layer $(basename "$blob")"
    check "the image layer $(basename "$blob")" "$tmp/minosd"
    found=$((found + 1))
  done
  # ko writes one layer with the binary per platform (linux/amd64 and
  # linux/arm64, build/image/.ko.yaml).
  [ "$found" -eq 2 ] || fail "$found layers of $layout hold /ko-app/minosd, expected one per platform (2)"
  echo "interface-check: $found image layers with the hub binary checked"
  exit 0
fi

[ $# -gt 0 ] || fail "no binary given"
for bin in "$@"; do
  [ -f "$bin" ] || fail "$bin is not a file"
  check "$bin" "$bin"
done
