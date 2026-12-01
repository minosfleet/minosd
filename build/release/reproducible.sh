#!/usr/bin/env bash
# Builds the snapshot release twice and fails when the two differ
# (make release-reproducible).
#
#   build/release/reproducible.sh <work directory>
#
# The second build starts from an empty Go build cache, so that nothing of
# the first is reused. Before each, the web interface is built again from
# nothing with WEB_BUILD (the Makefile passes "make web-build"), so that the
# interface embedded in minosd is compared too. Compared: checksums.txt,
# which lists every archive and every SBOM. Both builds are left in the work
# directory; dist/ holds the second one afterwards.
set -euo pipefail

work=${1:?usage: $0 <work directory>}
: "${WEB_BUILD:?WEB_BUILD must name the command that builds web/dist (make release-reproducible sets it)}"

fail() { echo "release-reproducible: $*" >&2; exit 1; }

cd "$(git rev-parse --show-toplevel)"
rm -rf "$work" && mkdir -p "$work"
work=$(cd "$work" && pwd)

for n in 1 2; do
  if [ "$n" = 2 ]; then
    mkdir -p "$work/gocache"
    export GOCACHE="$work/gocache"
  fi
  echo "release-reproducible: build $n"
  rm -rf web/dist
  $WEB_BUILD || fail "the interface of build $n failed"
  cp web/dist/index.html "$work/index-$n.html"
  build/release/goreleaser.sh snapshot || fail "build $n failed"
  cp -R dist "$work/build-$n"
done

a=$work/build-1/checksums.txt
b=$work/build-2/checksums.txt
[ -s "$a" ] || fail "build 1 wrote no checksums.txt"
# Every archive has its SBOM, and the checksums list both.
archives=$(grep -c '\.tar\.gz$' "$a" || true)
sboms=$(grep -c '\.tar\.gz\.sbom\.json$' "$a" || true)
[ "$archives" -gt 0 ] && [ "$archives" = "$sboms" ] && [ "$(wc -l <"$a" | tr -d ' ')" = $((archives * 2)) ] ||
  fail "build 1 lists $archives archives and $sboms SBOMs in checksums.txt, expected one SBOM per archive and nothing else"
# The interface names its files by a hash of their content: two builds of it
# that differ show here first.
if ! diff -u "$work/index-1.html" "$work/index-2.html"; then
  fail "two builds of the interface of $(git rev-parse --short HEAD) differ"
fi
if ! diff -u "$a" "$b"; then
  fail "two builds of $(git rev-parse --short HEAD) differ (both are in $work)"
fi
echo "release-reproducible: two builds of $(git rev-parse --short HEAD) give the same $archives archives and $sboms SBOMs:"
cat "$a"
