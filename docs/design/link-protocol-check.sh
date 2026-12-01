#!/bin/bash
# Runs TLC on the protocol model of the agent link, inside a Java container.
# Called by "make model-check" and "make model-check-mutants", which set
# TLA_JAR (the checked tla2tools.jar) and JAVA_IMAGE (an image pinned by
# digest).  Nothing is installed on the host and the container has no
# network.
#
#   link-protocol-check.sh configs    every configuration in
#                                     link-protocol-configs.tsv
#   link-protocol-check.sh mutants    every broken variant in
#                                     link-protocol-mutants/mutants.tsv
#
# A run passes when TLC exits with the status its table expects: 0 for a
# configuration that must hold, 10 (a false assumption), 12 (a safety
# property violated) or 13 (a liveness property violated) for a broken
# variant or for a configuration that shows a stated limit.  A variant must
# also fail for the reason its row names.
#
# The check refuses to pass on nothing: a table that is missing, empty or
# cut short, a row of the wrong shape, no run at all, a configuration file
# that no row lists, a configuration that names nothing to check, a
# property or a rule of REQUIRED that no variant covers, and a patch no row
# uses, all fail.
#
#   TLC_HEAP     Java heap of one run (default 3g)
#   TLC_WORKERS  TLC worker threads of one run (default auto)
#   TLC_JOBS     runs at a time (default 1)
#   TLC_TMPFS    keep TLC's state files in memory, in a tmpfs of this size
#                (for example 6g); by default they go to tmp/_tla and are
#                deleted after each run
set -u

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
work=$root/tmp/_tla
: "${TLA_JAR:?set by the Makefile}" "${JAVA_IMAGE:?set by the Makefile}"
heap=${TLC_HEAP:-3g}
workers=${TLC_WORKERS:-auto}
jobs=${TLC_JOBS:-1}
tmpfs=${TLC_TMPFS:-}

# What the broken variants must cover between them: every property, and
# every rule of the protocol that the model can turn red.  The names are
# those of README-link-protocol.md.  A rule that is not here is listed
# there under "Guards the model cannot turn red".
REQUIRED="
S1 S2 S3 S4 S5 S6 S7 S8 S9 S10 S11 S12 S13 S14 S15 S16
L1 L2 L3 L4
TypeOK Headroom not-durable
N1
H0
H1.1 H1.2 H1.3 H1.4 H1.6
H2.0 H2.1 H2.2 H2.3 H2.4 H2.5 H2.6 H2.7 H2.8
H3.0 H3.1 H3.2 H3.3 H3.4 H3.5 H3.6 H3.7 H3.8
H4.0 H4.1 H4.2
H5.1 H5.2 H5.3 H5.4
A1 A2 A3 A4 A5 A6 A7 A8
"

die() { echo "FAIL  $*"; exit 1; }

case "$jobs" in ''|*[!0-9]*|0) die "TLC_JOBS must be a positive number" ;; esac
command -v docker >/dev/null || die "docker is not on the PATH"
[ -f "$root/$TLA_JAR" ] || die "$TLA_JAR is missing: run the make target"

# rows FILE FIELDS: print the data rows of the table FILE.  The table must
# exist, end with a newline, and hold at least one row; every row must have
# FIELDS fields, none of them empty.
rows() {
  [ -f "$1" ] || die "the table ${1#"$root"/} is missing"
  [ -s "$1" ] || die "the table ${1#"$root"/} is empty"
  [ "$(tail -c 1 "$1" | od -An -c | tr -d ' ')" = '\n' ] \
    || die "the table ${1#"$root"/} does not end with a newline: its last row would be skipped"
  awk -F'|' -v want="$2" -v file="${1#"$root"/}" '
    /^#/ || /^$/ { next }
    {
      n++
      if (NF != want) { printf "FAIL  %s, row %d: %d fields, expected %d\n", file, NR, NF, want; bad = 1 }
      for (i = 1; i <= NF; i++) if ($i == "") { printf "FAIL  %s, row %d: field %d is empty\n", file, NR, i; bad = 1 }
      if (seen[$1]++) { printf "FAIL  %s, row %d: the name %s is used twice\n", file, NR, $1; bad = 1 }
      print "ROW|" $0
    }
    END {
      if (n == 0) { printf "FAIL  the table %s has no rows\n", file; bad = 1 }
      exit bad
    }' "$1"
}

started=$work/.containers
mkdir -p "$work" || exit 1
: > "$started" || exit 1
cleanup() {
  while read -r c; do docker rm -f "$c" >/dev/null 2>&1; done < "$started"
}
trap 'cleanup; exit 130' INT TERM

# tlc DIR CFG: run TLC on DIR/MClink_protocol.tla with DIR/CFG; the output
# goes to DIR/tlc.out.  The container is named minosd-tlc-<run>-<unique>.
# No checkpoints: the state files are deleted after the run, and a
# checkpoint of a long run is a second copy of its queue that can fill the
# place they are kept in.
tlc() {
  local name states
  name=minosd-tlc-$(basename "$1")-$$-$RANDOM
  echo "$name" >> "$started"
  if [ -n "$tmpfs" ]; then
    states=/states/s
    set -- "$1" "$2" --tmpfs "/states:rw,size=$tmpfs,mode=1777"
  else
    states=/work/states
  fi
  docker run --rm --name "$name" --network none --user "$(id -u):$(id -g)" "${@:3}" \
    -v "$(dirname "$root/$TLA_JAR")":/tools:ro -v "$1":/work -w /work \
    "$JAVA_IMAGE" \
    java -XX:+UseParallelGC "-Xmx$heap" -cp "/tools/$(basename "$TLA_JAR")" tlc2.TLC \
    -deadlock -workers "$workers" -metadir "$states" -checkpoint 0 \
    -lncheck "$lncheck" \
    -config "$2" MClink_protocol.tla > "$1/tlc.out" 2>&1
  local rc=$?
  rm -rf "$1/states"
  return "$rc"
}

# prepare NAME: a fresh directory with the specification in it.
prepare() {
  rm -rf "${work:?}/$1"
  mkdir -p "$work/$1" || return 1
  cp "$here/link_protocol.tla" "$here/MClink_protocol.tla" "$work/$1/" || return 1
}

summary() {
  grep -E '^[0-9]+ states generated|^The depth of|^Finished in|is violated|were violated|^Error: Assumption' "$1/tlc.out" \
    | sed 's/^/    /'
}

# verdict DIR EXPECTED GOT MESSAGE: writes DIR/verdict.  MESSAGE is the line
# TLC must print for a run that is expected to fail, or "-".
verdict() {
  {
    if [ "$3" != "$2" ]; then
      echo "FAIL  $(basename "$1"): TLC exit $3, expected $2"
      echo "      the whole output, with the counter-example if TLC found one:"
      sed 's/^/      | /' "$1/tlc.out"
    elif [ "$4" != "-" ] && ! grep -qE "$4" "$1/tlc.out"; then
      echo "FAIL  $(basename "$1"): TLC exit $3 as expected, but not for the expected reason ($4)"
      sed 's/^/      | /' "$1/tlc.out"
    else
      echo "ok    $(basename "$1"): TLC exit $3, as expected"
      summary "$1"
    fi
  } > "$1/verdict"
}

# One configuration of the table.
run_config() {
  local name=$1 cfg=$2 expect=$3
  prepare "$name" || { mkdir -p "$work/$name"; echo "FAIL  $name: cannot prepare $work/$name" > "$work/$name/verdict"; return; }
  if ! cp "$here/$cfg" "$work/$name/"; then
    echo "FAIL  $name: the configuration $cfg is missing" > "$work/$name/verdict"; return
  fi
  tlc "$work/$name" "$cfg"
  verdict "$work/$name" "$expect" "$?" "-"
}

# One broken variant of the table.
run_mutant() {
  local name=$1 patch=$2 cfg=$3 check=$4 expect=$5 override=$6
  local dir=mutant-$name d=$work/mutant-$name constant one rest reason
  prepare "$dir" || { mkdir -p "$d"; echo "FAIL  $name: cannot prepare $d" > "$d/verdict"; return; }
  if [ "$patch" != "-" ]; then
    if ! patch -s -p1 -F 0 -d "$d" < "$here/link-protocol-mutants/$patch.patch"; then
      echo "FAIL  $name: $patch.patch does not apply to link_protocol.tla" > "$d/verdict"; return
    fi
    if cmp -s "$here/link_protocol.tla" "$d/link_protocol.tla"; then
      echo "FAIL  $name: $patch.patch changes nothing" > "$d/verdict"; return
    fi
  elif [ "$override" = "-" ]; then
    echo "FAIL  $name: neither a patch nor a changed constant" > "$d/verdict"; return
  fi
  if [ ! -f "$here/$cfg" ]; then
    echo "FAIL  $name: the configuration $cfg is missing" > "$d/verdict"; return
  fi
  # The configuration of the model, with one property left to check.
  grep -vE '^(INVARIANTS?|PROPERTY|PROPERTIES) ' "$here/$cfg" > "$d/mutant.cfg"
  echo "$check" >> "$d/mutant.cfg"
  if [ "$override" != "-" ]; then
    # One or more "Constant = value", separated by ";".
    rest=$override
    while [ -n "$rest" ]; do
      one=${rest%%;*}
      case $rest in *";"*) rest=${rest#*;} ;; *) rest= ;; esac
      constant=${one%%=*}
      if ! grep -qE "^  $constant(=|<-) " "$d/mutant.cfg"; then
        echo "FAIL  $name: $cfg has no constant ${constant% }" > "$d/verdict"; return
      fi
      sed -i.bak -E "s/^  $constant(=|<-) .*/  $one/" "$d/mutant.cfg" || {
        echo "FAIL  $name: cannot change ${constant% } in $cfg" > "$d/verdict"; return; }
    done
  fi
  one=${check#* }
  case "$expect:$check" in
    0:*) reason="-" ;;
    10:*) reason="^Error: Assumption .* is false" ;;
    12:INVARIANT*) reason="^Error: Invariant $one is violated" ;;
    13:PROPERTY*) reason="^Error: (Temporal properties were violated|Action property $one is violated)" ;;
    *) echo "FAIL  $name: exit $expect does not go with \"$check\"" > "$d/verdict"; return ;;
  esac
  tlc "$d" mutant.cfg
  verdict "$d" "$expect" "$?" "$reason"
}

# launch DIR COMMAND...: one run; its verdict is printed as soon as it is
# there.  With several runs at a time it waits for a free place first.
launch() {
  local dir=$1
  shift
  if [ "$jobs" -eq 1 ]; then
    "$@"
    [ -f "$work/$dir/verdict" ] && cat "$work/$dir/verdict"
  else
    while [ "$(jobs -pr | wc -l)" -ge "$jobs" ]; do sleep 0.2; done
    { "$@"; [ -f "$work/$dir/verdict" ] && cat "$work/$dir/verdict"; } &
  fi
}

failed=0
count=0
names=
# When TLC looks for a violated liveness property: a configuration that
# must hold is checked once, when all its states are known; a broken
# variant as the states come in, so that it fails early.
lncheck=default

case "${1:-}" in
configs)
  lncheck=final
  table=$(rows "$here/link-protocol-configs.tsv" 4) || { echo "$table" | grep -v '^ROW|'; exit 1; }
  # Every configuration file has a row: one that no row lists is never run.
  for c in "$here"/MClink_protocol.*.cfg; do
    [ -e "$c" ] || break
    c=$(basename "$c")
    if ! echo "$table" | cut -d'|' -f3 | grep -qxF "$c"; then
      echo "FAIL  $c is listed by no row of link-protocol-configs.tsv"
      failed=1
    fi
  done
  # Every configuration names what it checks: TLC ends with status 0 on a
  # configuration that checks nothing.  An invariant always; a temporal
  # property too when the specification is one with fairness.
  for c in $(echo "$table" | cut -d'|' -f3); do
    [ -f "$here/$c" ] || continue
    if ! grep -qE '^INVARIANTS? +[A-Za-z]' "$here/$c"; then
      echo "FAIL  $c checks no invariant: it has no INVARIANTS line"
      failed=1
    fi
    if ! grep -qE '^SPECIFICATION +Spec *$' "$here/$c" \
       && ! grep -qE '^(PROPERTY|PROPERTIES) +[A-Za-z]' "$here/$c"; then
      echo "FAIL  $c checks no temporal property: it has no PROPERTIES line"
      failed=1
    fi
  done
  [ "$failed" -eq 0 ] || exit 1
  while IFS='|' read -r _ name cfg expect what; do
    echo "run   $name: $what"
    launch "$name" run_config "$name" "$cfg" "$expect"
    names="$names $name"
    count=$((count + 1))
  done <<EOF
$table
EOF
  ;;
mutants)
  mutants=$here/link-protocol-mutants
  table=$(rows "$mutants/mutants.tsv" 8) || { echo "$table" | grep -v '^ROW|'; exit 1; }
  # Every required property and rule has a variant, and every patch a row.
  covered=$(echo "$table" | cut -d'|' -f8)
  for id in $REQUIRED; do
    if ! echo "$covered" | tr ' ' '\n' | grep -qxF "$id"; then
      echo "FAIL  no broken variant covers $id"
      failed=1
    fi
  done
  for p in "$mutants"/*.patch; do
    [ -e "$p" ] || break
    p=$(basename "$p" .patch)
    if ! echo "$table" | cut -d'|' -f3 | grep -qxF "$p"; then
      echo "FAIL  $p.patch is used by no row of mutants.tsv"
      failed=1
    fi
  done
  [ "$failed" -eq 0 ] || exit 1
  while IFS='|' read -r _ name patch cfg check expect override covers what; do
    echo "run   $name ($check on $cfg): $what"
    launch "mutant-$name" run_mutant "$name" "$patch" "$cfg" "$check" "$expect" "$override"
    names="$names mutant-$name"
    count=$((count + 1))
  done <<EOF
$table
EOF
  ;;
*)
  echo "usage: $0 configs|mutants" >&2
  exit 2
  ;;
esac

wait

[ "$count" -gt 0 ] || die "nothing was run"
for name in $names; do
  if [ ! -f "$work/$name/verdict" ]; then
    echo "FAIL  $name: the run left no verdict"
    failed=1
    continue
  fi
  if ! grep -q '^ok    ' "$work/$name/verdict"; then
    echo "FAIL  $name: see its output above"
    failed=1
  fi
done
echo "$count runs, $([ "$failed" -eq 0 ] && echo "all as expected" || echo "NOT all as expected")"

exit "$failed"
