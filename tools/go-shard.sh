#!/bin/sh
# Splits the Go tests of "make check-go" into shards that CI runs as
# parallel jobs (make check-go-shard SHARD=I/N).
#
#   tools/go-shard.sh I/N [TARGET...]   the units of shard I of N, one per
#                                       line: a package as ./path, or a make
#                                       target as make:TARGET
#   tools/go-shard.sh measure [LOG...]  weights from the logs of shard runs:
#                                       the lines "ok <package> <seconds>s"
#                                       of the race run only (between
#                                       "check-go-shard I/N:" and
#                                       "check-go-shard: the race run
#                                       ended"; the targets run some of the
#                                       same packages again), and the lines
#                                       "check-go-shard: make:<target> took
#                                       <seconds>s"; in the form of
#                                       tools/go-shard-weights.txt; a
#                                       unit seen in several logs gets the
#                                       mean of its times
#
# The units are every package of "go list ./..." (run under the race
# detector) and the TARGETs given (the tests the race run cannot hold). A
# package named in tools/go-shard-split.txt (GO_SHARD_SPLIT) is k units,
# ./pkg#i/k, each a part of its tests. Each
# unit has a weight in seconds, measured on a hosted runner and committed in
# tools/go-shard-weights.txt. The assignment is greedy: heaviest unit first,
# ties by name, each to the shard with the least weight so far, ties to the
# lower shard number. A unit the list does not know weighs one second, so it
# goes to the lightest shard and several new ones spread out. The same
# packages, weights and N always give the same shards.
#
# GO_SHARD_WEIGHTS names another weights file and GO_SHARD_PACKAGES another
# package list (one ./path per line), for the test of this script
# (tools/go-shard-test.sh).
set -eu
cd "$(dirname "$0")/.."

usage() {
  echo "usage: tools/go-shard.sh I/N [TARGET...] | measure [LOG...]" >&2
  exit 2
}
[ $# -ge 1 ] || usage

if [ "$1" = measure ]; then
  shift
  # A timestamp of the Actions log may lead each line.
  cat "$@" | sed -E 's/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[^ ]*Z //' | awk -v mod="$(go list -m)/" '
    $1 == "check-go-shard" && $2 ~ /^[0-9]+\/[0-9]+:$/ { race = 1; next }
    $0 ~ /^check-go-shard: the race run ended/ { race = 0; next }
    !race && ($1 == "ok" || $1 == "?") { next }
    $1 == "ok" && $3 ~ /^[0-9.]+s$/ {
      p = $2; sub("^" mod, "./", p); if (p == mod) p = "."
      t = $3; sub("s$", "", t); w[p] += t; c[p]++; next }
    $1 == "?" { p = $2; sub("^" mod, "./", p); if (!(p in c)) { w[p] = 0; c[p] = 1 }; next }
    $1 == "check-go-shard:" && ($2 ~ /^make:/ || $2 ~ /#[0-9]+\/[0-9]+$/) && $3 == "took" {
      t = $4; sub("s$", "", t); w[$2] += t; c[$2]++ }
    END { for (u in w) printf "%s %d\n", u, w[u] / c[u] + 0.5 }' | sort -k2,2nr -k1,1
  exit 0
fi

spec=$1
shift
case "$spec" in
  */*) shard=${spec%/*} n=${spec#*/} ;;
  *) usage ;;
esac
case "$shard$n" in
  *[!0-9]* | '') usage ;;
esac
[ "$n" -ge 1 ] && [ "$shard" -ge 1 ] && [ "$shard" -le "$n" ] || usage

weights=${GO_SHARD_WEIGHTS:-tools/go-shard-weights.txt}
[ -r "$weights" ] || { echo "go-shard: cannot read $weights" >&2; exit 1; }
split=${GO_SHARD_SPLIT:-tools/go-shard-split.txt}
[ -r "$split" ] || { echo "go-shard: cannot read $split" >&2; exit 1; }

if [ -n "${GO_SHARD_PACKAGES:-}" ]; then
  pkgs=$(cat "$GO_SHARD_PACKAGES")
else
  mod=$(go list -m)
  pkgs=$(go list ./... | sed "s#^$mod\$#.#; s#^$mod/#./#")
fi
[ -n "$pkgs" ] || { echo "go-shard: no packages" >&2; exit 1; }

{
  printf '%s\n' "$pkgs"
  for t in "$@"; do echo "make:$t"; done
} | awk -v shard="$shard" -v n="$n" -v wfile="$weights" -v sfile="$split" '
  BEGIN {
    while ((getline line < wfile) > 0) {
      if (line ~ /^[ \t]*(#|$)/) continue
      split(line, f, /[ \t]+/); known[f[1]] = f[2] + 0
    }
    while ((getline line < sfile) > 0) {
      if (line ~ /^[ \t]*(#|$)/) continue
      split(line, f, /[ \t]+/); if (f[2] + 0 >= 2) parts[f[1]] = f[2] + 0
    }
  }
  # A package of the split list is k units, pkg#i/k; a part weighs what
  # was measured for it, or else its share of the package.
  NF { u = $1; if (u in seen) next; seen[u] = 1
       if (u in parts) {
         k = parts[u]
         for (i = 1; i <= k; i++) {
           p = u "#" i "/" k
           w[p] = (p in known) ? known[p] : ((u in known) ? known[u] / k : 1); units[++m] = p
         }
         next
       }
       w[u] = (u in known) ? known[u] : 1; units[++m] = u }
  END {
    # Heaviest first, ties by name: an insertion sort, the lists are short.
    for (i = 2; i <= m; i++) {
      x = units[i]; j = i - 1
      while (j >= 1 && (w[units[j]] < w[x] || (w[units[j]] == w[x] && units[j] > x))) {
        units[j + 1] = units[j]; j--
      }
      units[j + 1] = x
    }
    for (s = 1; s <= n; s++) load[s] = 0
    for (i = 1; i <= m; i++) {
      best = 1
      for (s = 2; s <= n; s++) if (load[s] < load[best]) best = s
      load[best] += w[units[i]]
      if (best == shard) print units[i]
    }
  }'
