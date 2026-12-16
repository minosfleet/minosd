#!/usr/bin/env bash
# The minosctl archives the hub's image carries, for the attach line
# (docs/release.md).
#
#   build/release/clients.sh collect DIST OUT [VERSION]
#       take from goreleaser's DIST the archive of minosctl of DIST's
#       version for each platform minosctl is built for, and their lines of
#       DIST/checksums.txt, into OUT (emptied first); with VERSION, refuse a
#       DIST of another version. Prints the version, with its v.
#   build/release/clients.sh compare DIST LIST [SCRIPT]
#       the release job: every line of LIST (what the hub's image carries,
#       as collect wrote OUT/checksums.txt) is a line of DIST/checksums.txt,
#       and LIST names one archive per platform: the hub hands out the
#       archives this release publishes, byte for byte. With SCRIPT, the
#       release's attach.sh: DIST/checksums.txt lists it as it is, and it
#       holds the sum of each of those archives.
set -euo pipefail

fail() { echo "release-clients: $*" >&2; exit 1; }

# As build/release/goreleaser.yaml builds minosctl.
platforms=(linux_amd64 linux_arm64 darwin_arm64)

version_of() {
  local v
  v=$(grep -o '"version":"[^"]*"' "$1/metadata.json" | head -n 1 | cut -d'"' -f4)
  [ -n "$v" ] || fail "$1/metadata.json names no version"
  echo "$v"
}

# line DIST NAME: the one line of DIST/checksums.txt for NAME.
line() {
  local l n
  l=$(awk -v n="$2" 'length($1) == 64 && $2 == n && NF == 2' "$1/checksums.txt")
  n=$(printf '%s' "$l" | grep -c . || true)
  [ "$n" = 1 ] || fail "$1/checksums.txt has $n lines for $2, want 1"
  echo "$l"
}

mode=${1:?usage: $0 collect DIST OUT [VERSION] | compare DIST LIST}
case $mode in
collect)
  dist=${2:?usage: $0 collect DIST OUT [VERSION]}
  out=${3:?usage: $0 collect DIST OUT [VERSION]}
  version=$(version_of "$dist")
  if [ -n "${4:-}" ] && [ "v$version" != "$4" ]; then
    fail "$dist holds version v$version, not $4"
  fi
  rm -rf "$out"
  mkdir -p "$out"
  : >"$out/checksums.txt"
  for p in "${platforms[@]}"; do
    name=minosctl_${version}_${p}.tar.gz
    l=$(line "$dist" "$name")
    cp "$dist/$name" "$out/$name"
    sum=$( (sha256sum "$out/$name" 2>/dev/null || shasum -a 256 "$out/$name") | cut -d' ' -f1)
    [ "$sum  $name" = "$l" ] || fail "$dist/$name is not what $dist/checksums.txt lists"
    echo "$l" >>"$out/checksums.txt"
  done
  echo "v$version"
  ;;
compare)
  dist=${2:?usage: $0 compare DIST LIST [SCRIPT]}
  list=${3?usage: $0 compare DIST LIST [SCRIPT]}
  script=${4:-}
  version=$(version_of "$dist")
  want=""
  for p in "${platforms[@]}"; do
    want+=$(line "$dist" "minosctl_${version}_${p}.tar.gz")$'\n'
  done
  # A job output loses its last newline; neither side's last ones count.
  while [[ $list == *$'\n' ]]; do list=${list%$'\n'}; done
  while [[ $want == *$'\n' ]]; do want=${want%$'\n'}; done
  [ "$list" = "$want" ] || fail "the hub's image carries other minosctl archives than this release publishes:
image:
$list
release:
$want"
  echo "release-clients: the hub's image carries the minosctl archives of v$version that this release publishes"
  if [ -n "$script" ]; then
    sum=$( (sha256sum "$script" 2>/dev/null || shasum -a 256 "$script") | cut -d' ' -f1)
    [ "$(line "$dist" attach.sh)" = "$sum  attach.sh" ] || fail "$dist/checksums.txt does not list $script as it is"
    for p in "${platforms[@]}"; do
      s=$(line "$dist" "minosctl_${version}_${p}.tar.gz" | cut -d' ' -f1)
      grep -qx "$p $s" "$script" || fail "$script does not hold the sum of minosctl for $p that this release publishes"
    done
    echo "release-clients: attach.sh is listed and holds the sums of those archives"
  fi
  ;;
*)
  fail "unknown mode '$mode'; use collect or compare"
  ;;
esac
