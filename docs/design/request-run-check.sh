#!/bin/bash
# Runs TLC on the model of the agent's request run (request_run.tla,
# README-request-run.md) inside a Java container without a network, as
# link-protocol-check.sh does for the link. Called by "make
# model-check-run", which sets TLA_JAR and JAVA_IMAGE.
#
#   request-run-check.sh configs   every row of request-run-configs.tsv
#                                  must end with TLC exit 0
#   request-run-check.sh mutants   every row of request-run-mutants/mutants.tsv
#                                  must end with TLC exit 12 (an invariant
#                                  violated), for the invariant its row names
#
# REQUEST_RUN_ROWS (make ROWS=a,b), names separated by commas, keeps only
# those rows, and skips the checks that every file and invariant has a row.
#
# It refuses to pass on nothing: an empty table, a configuration file no row
# lists, a patch no row uses, an invariant of the model no mutant breaks,
# or a patch that does not apply or changes nothing all fail.
#
#   TLC_HEAP     Java heap of one run (default 3g)
#   TLC_WORKERS  TLC worker threads (default auto)
set -u

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
work=$root/tmp/_tla_run
: "${TLA_JAR:?set by the Makefile}" "${JAVA_IMAGE:?set by the Makefile}"
heap=${TLC_HEAP:-3g}
workers=${TLC_WORKERS:-auto}
started=$(mktemp)
cleanup() {
  while read -r n; do docker rm -f "$n" >/dev/null 2>&1; done < "$started"
  rm -f "$started"
}
trap 'cleanup; exit 130' INT TERM

# rows FILE: the table's rows without comments and blank lines.
rows() {
  grep -v '^#' "$1" | grep -v '^[[:space:]]*$' |
    if [ -n "${REQUEST_RUN_ROWS:-}" ]; then grep -E "^($(echo "$REQUEST_RUN_ROWS" | tr ',' '|'))\|"; else cat; fi
}

# tlc DIR CFG: run TLC on DIR/MCrequest_run.tla with DIR/CFG.
tlc() {
  local name
  name=minosd-tlc-run-$(basename "$1")-$$-$RANDOM
  echo "$name" >> "$started"
  docker run --rm --name "$name" --network none --user "$(id -u):$(id -g)" \
    -v "$(dirname "$root/$TLA_JAR")":/tools:ro -v "$1":/work -w /work \
    "$JAVA_IMAGE" \
    java -XX:+UseParallelGC "-Xmx$heap" -cp "/tools/$(basename "$TLA_JAR")" tlc2.TLC \
    -deadlock -workers "$workers" -metadir /work/states -checkpoint 0 \
    -config "$2" MCrequest_run.tla > "$1/tlc.out" 2>&1
  local rc=$?
  rm -rf "$1/states"
  return "$rc"
}

prepare() {
  rm -rf "${work:?}/$1"
  mkdir -p "$work/$1" || return 1
  cp "$here/request_run.tla" "$here/MCrequest_run.tla" "$here"/MCrequest_run.*.cfg "$work/$1/"
}

# summary DIR: the states TLC found, from its output.
summary() { grep -E 'states generated|distinct states found|depth of the complete' "$1/tlc.out" | tr '\n' ' '; }

fail=0
case "${1:-}" in
configs)
  table=$(rows "$here/request-run-configs.tsv")
  if [ -z "$table" ] && [ -n "${REQUEST_RUN_ROWS:-}" ]; then echo "skip  no row of request-run-configs.tsv is in ROWS"; exit 0; fi
  [ -n "$table" ] || { echo "FAIL  request-run-configs.tsv has no row"; exit 1; }
  [ -n "${REQUEST_RUN_ROWS:-}" ] || for c in "$here"/MCrequest_run.*.cfg; do
    echo "$table" | cut -d'|' -f2 | grep -qxF "$(basename "$c")" || { echo "FAIL  $(basename "$c") is listed by no row"; fail=1; }
  done
  while IFS='|' read -r name cfg what; do
    prepare "$name" || exit 1
    start=$(date +%s)
    tlc "$work/$name" "$cfg"; rc=$?
    if [ "$rc" -eq 0 ] && grep -q 'No error has been found' "$work/$name/tlc.out"; then
      echo "ok    $name ($(( $(date +%s) - start )) s): $(summary "$work/$name")"
    else
      echo "FAIL  $name: TLC exit $rc"; tail -40 "$work/$name/tlc.out"; fail=1
    fi
  done <<< "$table"
  ;;
mutants)
  table=$(rows "$here/request-run-mutants/mutants.tsv")
  if [ -z "$table" ] && [ -n "${REQUEST_RUN_ROWS:-}" ]; then echo "skip  no row of mutants.tsv is in ROWS"; exit 0; fi
  [ -n "$table" ] || { echo "FAIL  mutants.tsv has no row"; exit 1; }
  [ -n "${REQUEST_RUN_ROWS:-}" ] || for p in "$here"/request-run-mutants/*.patch; do
    echo "$table" | cut -d'|' -f1 | grep -qxF "$(basename "$p" .patch)" || { echo "FAIL  $(basename "$p") is used by no row"; fail=1; }
  done
  [ -n "${REQUEST_RUN_ROWS:-}" ] || for inv in $(grep -oE '^R[0-9]+ ==' "$here/request_run.tla" | cut -d' ' -f1); do
    echo "$table" | cut -d'|' -f3 | grep -qxF "$inv" || { echo "FAIL  no mutant breaks $inv"; fail=1; }
  done
  while IFS='|' read -r name cfg inv what; do
    d=$work/m-$name
    prepare "m-$name" || exit 1
    if ! patch -s -p1 -F 0 -d "$d" < "$here/request-run-mutants/$name.patch"; then
      echo "FAIL  $name: the patch does not apply"; fail=1; continue
    fi
    if cmp -s "$here/request_run.tla" "$d/request_run.tla"; then
      echo "FAIL  $name: the patch changes nothing"; fail=1; continue
    fi
    sed -i.bak "s/^INVARIANTS .*/INVARIANTS $inv/" "$d/$cfg" && rm -f "$d/$cfg.bak"
    tlc "$d" "$cfg"; rc=$?
    if [ "$rc" -eq 12 ] && grep -q "Invariant $inv is violated" "$d/tlc.out"; then
      echo "ok    $name: $inv violated, as it must be ($(grep -c '^State [0-9]*:' "$d/tlc.out") states in the trace)"
    else
      echo "FAIL  $name: TLC exit $rc, $inv not shown violated: $what"; tail -20 "$d/tlc.out"; fail=1
    fi
  done <<< "$table"
  ;;
*) echo "usage: $0 configs|mutants"; exit 2 ;;
esac
cleanup
exit "$fail"
