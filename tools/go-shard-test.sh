#!/bin/sh
# The test of tools/go-shard.sh (make go-shard-test):
#   - for every N from 1 to 8, the shards 1..N of the real package list and
#     the Makefile's targets hold every package of "go list ./..." and every
#     target exactly once, and nothing else;
#   - the same input gives the same shards;
#   - a package of tools/go-shard-split.txt is its parts, each once, and
#     each part has a weight;
#   - on a small list the assignment is greedy, heaviest first, and a unit
#     the weights do not know goes to the lightest shard;
#   - the CI workflow's matrix is shards 1..N and every job of it passes the
#     same N.
set -eu
cd "$(dirname "$0")/.."
fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

ok() { echo "  ok   $1"; }
bad() { echo "  FAIL $1"; fail=1; }

# The targets the shards run besides the race run, as the Makefile lists them.
targets=$(make -s --no-print-directory print-go-shard-targets)
[ -n "$targets" ] || { echo "go-shard-test: the Makefile lists no targets"; exit 1; }

mod=$(go list -m)
go list ./... | sed "s#^$mod\$#.#; s#^$mod/#./#" >"$tmp/pkgs"
# A package of the split list is its parts, ./pkg#1/k .. ./pkg#k/k.
{
  awk 'NR == FNR { if ($0 !~ /^[ \t]*(#|$)/ && $2 + 0 >= 2) k[$1] = $2 + 0; next }
       $1 in k { for (i = 1; i <= k[$1]; i++) print $1 "#" i "/" k[$1]; next }
       { print }' tools/go-shard-split.txt "$tmp/pkgs"
  for t in $targets; do echo "make:$t"; done
} | sort >"$tmp/want"
# Every package the split list names exists.
for p in $(awk '!/^[ \t]*(#|$)/ {print $1}' tools/go-shard-split.txt); do
  grep -qx "$p" "$tmp/pkgs" || bad "tools/go-shard-split.txt names $p, which go list does not"
done

# And has a weight, whole or of each part: a part without one weighs a
# second, and its shard is the longest by surprise.
unweighed=$(awk 'FILENAME != "tools/go-shard-split.txt" { w[$1] = 1; next }
     /^[ \t]*(#|$)/ || $1 in w { next }
     { for (i = 1; i <= $2; i++) if (!($1 "#" i "/" $2 in w)) printf "%s#%d/%d ", $1, i, $2 }' tools/go-shard-weights.txt tools/go-shard-split.txt)
if [ -z "$unweighed" ]; then ok "every part of a split package has a weight"; else bad "tools/go-shard-weights.txt has no weight for: $unweighed"; fi

n=1
while [ "$n" -le 8 ]; do
  : >"$tmp/got"
  i=1
  while [ "$i" -le "$n" ]; do
    # shellcheck disable=SC2086
    GO_SHARD_PACKAGES="$tmp/pkgs" tools/go-shard.sh "$i/$n" $targets >>"$tmp/got"
    i=$((i + 1))
  done
  sort "$tmp/got" >"$tmp/got.sorted"
  dup=$(uniq -d "$tmp/got.sorted")
  if [ -n "$dup" ]; then
    bad "N=$n: units in more than one shard: $(echo "$dup" | tr '\n' ' ')"
  elif ! diff "$tmp/want" "$tmp/got.sorted" >"$tmp/diff"; then
    bad "N=$n: the shards are not every unit once:"
    sed 's/^/         /' "$tmp/diff"
  else
    ok "N=$n: every package and target in exactly one shard ($(wc -l <"$tmp/want" | tr -d ' ') units)"
  fi
  n=$((n + 1))
done

# The same input, the same shards.
# shellcheck disable=SC2086
a=$(GO_SHARD_PACKAGES="$tmp/pkgs" tools/go-shard.sh 2/5 $targets)
# shellcheck disable=SC2086
b=$(GO_SHARD_PACKAGES="$tmp/pkgs" tools/go-shard.sh 2/5 $targets)
if [ "$a" = "$b" ]; then ok "the same input gives the same shard"; else bad "two runs gave different shards"; fi

# A small list: a=10, b=6, c=5, d=5 known; x unknown (one second). With
# N=3, heaviest first: a->1 (10), b->2 (6), c->3 (5), d->3 (10), then x->2,
# the lightest (6).
printf '%s\n' './a 10' './b 6' './c 5' './d 5' >"$tmp/w"
printf '%s\n' ./x ./d ./c ./b ./a >"$tmp/p"
s1=$(GO_SHARD_WEIGHTS="$tmp/w" GO_SHARD_PACKAGES="$tmp/p" tools/go-shard.sh 1/3 | tr '\n' ' ')
s2=$(GO_SHARD_WEIGHTS="$tmp/w" GO_SHARD_PACKAGES="$tmp/p" tools/go-shard.sh 2/3 | tr '\n' ' ')
s3=$(GO_SHARD_WEIGHTS="$tmp/w" GO_SHARD_PACKAGES="$tmp/p" tools/go-shard.sh 3/3 | tr '\n' ' ')
if [ "$s1|$s2|$s3" = "./a |./b ./x |./c ./d " ]; then
  ok "greedy, heaviest first; the unknown unit goes to the lightest shard"
else
  bad "greedy assignment: got '$s1|$s2|$s3', want './a |./b ./x |./c ./d '"
fi

# A split package: a=12 in 3 parts weighs 4 a part; with b=5 and N=2,
# heaviest first: b->1 (5), a#1/3->2 (4), a#2/3->2 (8), a#3/3->1 (9).
printf '%s\n' './a 12' './b 5' >"$tmp/w2"
printf '%s\n' './a 3' >"$tmp/s2"
printf '%s\n' ./a ./b >"$tmp/p2"
t1=$(GO_SHARD_WEIGHTS="$tmp/w2" GO_SHARD_SPLIT="$tmp/s2" GO_SHARD_PACKAGES="$tmp/p2" tools/go-shard.sh 1/2 | tr '\n' ' ')
t2=$(GO_SHARD_WEIGHTS="$tmp/w2" GO_SHARD_SPLIT="$tmp/s2" GO_SHARD_PACKAGES="$tmp/p2" tools/go-shard.sh 2/2 | tr '\n' ' ')
if [ "$t1|$t2" = "./b ./a#3/3 |./a#1/3 ./a#2/3 " ]; then
  ok "a split package is its parts, each its share of the weight"
else
  bad "split assignment: got '$t1|$t2', want './b ./a#3/3 |./a#1/3 ./a#2/3 '"
fi

# A bad shard number is refused.
if GO_SHARD_PACKAGES="$tmp/p" tools/go-shard.sh 4/3 >/dev/null 2>&1; then
  bad "shard 4 of 3 was accepted"
else
  ok "shard 4 of 3 is refused"
fi

# The workflow: the matrix is 1..N and each job passes /N.
wf=.github/workflows/ci.yml
list=$(sed -n 's/^ *shard: *\[\([0-9, ]*\)\].*/\1/p' "$wf" | tr -d ' ')
wn=$(sed -n 's/.*\${{ matrix.shard }}\/\([0-9][0-9]*\).*/\1/p' "$wf" | sort -u)
if [ -z "$list" ] || [ -z "$wn" ] || [ "$(echo "$wn" | wc -l)" -ne 1 ]; then
  bad "$wf: no single shard matrix and SHARD=\${{ matrix.shard }}/N found"
else
  want=$(seq 1 "$wn" | paste -sd, -)
  if [ "$list" = "$want" ]; then
    ok "$wf runs shards $list of $wn"
  else
    bad "$wf: the matrix is [$list], the jobs pass /$wn (want [$want])"
  fi
fi

# Stale lines in the weights file are only reported: a removed package
# changes no shard's coverage.
stale=$(awk '!/^[ \t]*(#|$)/ {print $1}' tools/go-shard-weights.txt | grep -v '^make:' | sort | comm -23 - "$tmp/want" || true)
[ -z "$stale" ] || echo "  note weights for packages that no longer exist: $(echo "$stale" | tr '\n' ' ')"

if [ "$fail" -ne 0 ]; then
  echo "go-shard-test: FAILED"
  exit 1
fi
echo "go-shard-test: passed"
