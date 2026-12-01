#!/bin/bash
# Proves that link-protocol-check.sh and the tla-jar target can fail: each
# case breaks one thing in a copy of this directory and requires the check
# to refuse it.  TLC is not run: a stub stands in for docker.  Called by
# "make model-check-selftest".
#
# The stub finds the run by the directory mounted at /work.  In the mode
# "expected" it ends every run the way its table expects and prints the
# line TLC would print; in the mode "fixed" every run ends with STUB_RC and
# prints STUB_SAYS.
set -u

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT

mkdir -p "$tmp/bin" || exit 1
cat > "$tmp/bin/docker" <<'STUB'
#!/bin/bash
# A stand-in for docker.  It records how it was called and plays TLC.
echo "$*" >> "$STUB_LOG"
[ "$1" = run ] || exit 0
work=
prev=
for a in "$@"; do
  if [ "$prev" = -v ]; then case $a in *:/work) work=${a%:/work} ;; esac; fi
  prev=$a
done
[ -n "$work" ] || { echo "stub: no /work"; exit 99; }
if [ "$STUB_MODE" = fixed ]; then
  echo "$STUB_SAYS"
  exit "$STUB_RC"
fi
name=$(basename "$work")
design=$STUB_DESIGN
case $name in
  mutant-*)
    row=$(grep "^${name#mutant-}|" "$design/link-protocol-mutants/mutants.tsv")
    check=$(echo "$row" | cut -d'|' -f4); rc=$(echo "$row" | cut -d'|' -f5)
    case "$rc:$check" in
      10:*) echo "Error: Assumption line 1 is false." ;;
      12:*) echo "Error: Invariant ${check#* } is violated." ;;
      13:*) echo "Error: Temporal properties were violated." ;;
    esac
    exit "$rc" ;;
  *)
    exit "$(grep "^$name|" "$design/link-protocol-configs.tsv" | cut -d'|' -f3)" ;;
esac
STUB
chmod +x "$tmp/bin/docker" || exit 1

failed=0
cases=0

# fresh: a new copy of the design directory, with something for a jar.
fresh() {
  rm -rf "$tmp/repo"
  mkdir -p "$tmp/repo/docs" "$tmp/repo/.tools/x" || exit 1
  cp -R "$here" "$tmp/repo/docs/design" || exit 1
  : > "$tmp/repo/.tools/x/tla2tools.jar"
  : > "$tmp/log"
  d=$tmp/repo/docs/design
}

# check ARGS...: run the copy's script with the stub on the PATH.
check() {
  (cd "$tmp/repo" && PATH=${STUB_PATH:-$tmp/bin:$PATH} STUB_LOG=$tmp/log STUB_DESIGN=$d \
     STUB_MODE=${STUB_MODE:-expected} STUB_RC=${STUB_RC:-0} STUB_SAYS=${STUB_SAYS:-} \
     TLA_JAR=.tools/x/tla2tools.jar JAVA_IMAGE=image TLC_JOBS=${TLC_JOBS:-4} \
     docs/design/link-protocol-check.sh "$@") > "$tmp/out" 2>&1
  got=$?
}

# expect WHAT EXIT PATTERN: the last check must have ended with EXIT and
# printed a line that matches PATTERN.
expect() {
  cases=$((cases + 1))
  if [ "$got" -ne "$2" ]; then
    echo "FAIL  $1: the check exited $got, expected $2"; sed 's/^/      | /' "$tmp/out" | head -20
    failed=1
  elif ! grep -qE "$3" "$tmp/out"; then
    echo "FAIL  $1: the check did not say \"$3\""; sed 's/^/      | /' "$tmp/out" | head -20
    failed=1
  else
    echo "ok    $1"
  fi
}

# drop FILE PATTERN: remove the lines that match.
drop() { grep -vE "$2" "$1" > "$1.new"; mv "$1.new" "$1"; }

configs=link-protocol-configs.tsv
mutants=link-protocol-mutants/mutants.tsv

fresh; check configs
expect "the configurations pass when every run ends as its table says" 0 'runs, all as expected'
fresh; check mutants
expect "the broken variants pass when every run fails as its table says" 0 'runs, all as expected'
fresh; TLC_JOBS=1 check mutants
expect "the same with one run at a time" 0 'runs, all as expected'

fresh; check mutants
names=$(grep -c -- '--name minosd-tlc-' "$tmp/log"); runs=$(grep -c '^run ' "$tmp/log")
unique=$(grep -o -- '--name [^ ]*' "$tmp/log" | sort -u | wc -l | tr -d ' ')
cases=$((cases + 1))
if [ "$runs" -gt 0 ] && [ "$names" -eq "$runs" ] && [ "$unique" -eq "$runs" ]; then
  echo "ok    every container is named minosd-tlc-<run>-<unique> ($runs runs, $unique names)"
else
  echo "FAIL  container names: $runs runs, $names named minosd-tlc-*, $unique different names"; failed=1
fi
cases=$((cases + 1))
if grep '^run ' "$tmp/log" | grep -qv -- '--network none'; then
  echo "FAIL  a container was started with a network"; failed=1
else
  echo "ok    every container is started without a network"
fi

fresh; rm "$d/$configs"; check configs
expect "a missing table of configurations" 1 'FAIL .*link-protocol-configs.tsv is missing'
fresh; rm "$d/$mutants"; check mutants
expect "a missing table of variants" 1 'FAIL .*mutants.tsv is missing'
fresh; : > "$d/$configs"; check configs
expect "an empty table" 1 'FAIL .*is empty'
fresh; printf '# nothing here\n' > "$d/$mutants"; check mutants
expect "a table with no rows" 1 'FAIL .*has no rows'
fresh; printf '%s' "$(cat "$d/$configs")" > "$d/$configs.new"; mv "$d/$configs.new" "$d/$configs"; check configs
expect "a table whose last row has no newline" 1 'FAIL .*does not end with a newline'
fresh; printf '%s' "$(cat "$d/$mutants")" > "$d/$mutants.new"; mv "$d/$mutants.new" "$d/$mutants"; check mutants
expect "the same for the table of variants" 1 'FAIL .*does not end with a newline'
fresh; echo 'short|MClink_protocol.safety.cfg|0' >> "$d/$configs"; check configs
expect "a row with a field missing" 1 'FAIL .*3 fields, expected 4'
fresh; echo 'safety|MClink_protocol.safety.cfg|0|again' >> "$d/$configs"; check configs
expect "a name used twice" 1 'FAIL .*is used twice'
fresh; echo 'gone|MClink_protocol.gone.cfg|0|a configuration that is not there' >> "$d/$configs"; check configs
expect "a configuration that is missing" 1 'FAIL  gone'
fresh; cp "$d/MClink_protocol.safety.cfg" "$d/MClink_protocol.stray.cfg"; check configs
expect "a configuration file that no row lists" 1 'FAIL  MClink_protocol.stray.cfg is listed by no row'
fresh; drop "$d/MClink_protocol.safety.cfg" '^INVARIANTS? '; check configs
expect "a configuration that lost its invariants" 1 'FAIL  MClink_protocol.safety.cfg checks no invariant'
fresh; drop "$d/MClink_protocol.liveness.cfg" '^(PROPERTY|PROPERTIES) '; check configs
expect "a liveness configuration that lost its properties" 1 'FAIL  MClink_protocol.liveness.cfg checks no temporal property'

fresh; drop "$d/$mutants" '\|([^|]* )?S7( [^|]*)?\|[^|]*$'; rm -f "$d"/link-protocol-mutants/H?-binding.patch; check mutants
expect "a property that no variant covers" 1 'FAIL  no broken variant covers S7'
fresh; drop "$d/$mutants" '^H2-last-snap\|'; rm "$d/link-protocol-mutants/H2-last-snap.patch"; check mutants
expect "a rule that no variant covers" 1 'FAIL  no broken variant covers H2\.3'
fresh; drop "$d/$mutants" '^N1-no-duplicates\|'
sed -i.bak -E 's/\|S13 H2\.4 N1\|/|S13 H2.4|/' "$d/$mutants"; check mutants
expect "the duplicating network that no variant covers" 1 'FAIL  no broken variant covers N1'
fresh; cp "$d/link-protocol-mutants/H1-busy.patch" "$d/link-protocol-mutants/stray.patch"; check mutants
expect "a patch that no row uses" 1 'FAIL  stray.patch is used by no row'
fresh; rm "$d/link-protocol-mutants/H1-busy.patch"; check mutants
expect "a patch that is missing" 1 'FAIL  H1-busy'
fresh; sed -i.bak -E 's/THEN Out\(db, sess, \[t \|-> "Busy"\], audit\)/THEN Out(db, sess, [t |-> "Busy" ], audit)/' "$d/link_protocol.tla"; check mutants
expect "a patch that no longer applies" 1 'FAIL  H1-busy: H1-busy.patch does not apply'

fresh; STUB_MODE=fixed STUB_RC=12 STUB_SAYS='State 1: <Initial predicate>' check configs
expect "a configuration that TLC fails: the output with the counter-example is printed" 1 '\| State 1: <Initial predicate>'
expect "and the run is named" 1 'FAIL  safety: TLC exit 12, expected 0'
fresh; STUB_MODE=fixed STUB_RC=0 check mutants
expect "a variant that TLC passes" 1 'FAIL  mutant-H1-binding: TLC exit 0, expected 12'
fresh; STUB_MODE=fixed STUB_RC=12 STUB_SAYS='Error: Invariant TypeOK is violated.' check mutants
expect "a variant that fails, but another property than its row names" 1 'FAIL  mutant-H1-binding: .*not for the expected reason'
fresh; STUB_MODE=fixed STUB_RC=1 STUB_SAYS='Error: something else' check configs
expect "a run that ends in an error of TLC" 1 'FAIL  safety: TLC exit 1, expected 0'
# A PATH with nothing on it but what the script needs before it looks for
# docker: /usr/bin would do on one machine and hold docker on the next.
mkdir -p "$tmp/nodocker" && ln -s "$(command -v dirname)" "$tmp/nodocker/dirname" || exit 1
fresh; STUB_PATH=$tmp/nodocker check configs
expect "docker is not there" 1 'FAIL  docker is not on the PATH'
fresh; rm "$tmp/repo/.tools/x/tla2tools.jar"; check configs
expect "the jar is not there" 1 'FAIL .*is missing'
fresh; check
expect "no argument" 2 'usage:'

# The jar: a cached copy with another checksum is deleted and refused, and
# a download that cannot be had fails.
jar=$tmp/jar/tla2tools.jar
mkdir -p "$tmp/jar" && echo "not the jar" > "$jar"
make -s -C "$root" tla-jar TLA_JAR="$jar" MINOSD_DOWNLOAD_CACHE= > "$tmp/out" 2>&1; got=$?
expect "a cached jar with another checksum is refused" 2 'does not have the pinned sha256 and was deleted'
cases=$((cases + 1))
if [ -e "$jar" ]; then echo "FAIL  the refused jar is still there"; failed=1; else echo "ok    and it is deleted"; fi
make -s -C "$root" tla-jar TLA_JAR="$jar" TLA_JAR_URL="file://$tmp/no-such-file" MINOSD_DOWNLOAD_CACHE= > "$tmp/out" 2>&1; got=$?
expect "a jar that cannot be downloaded" 2 'Error|rror'

# The download cache: a copy with the pinned checksum is taken and nothing
# is downloaded (the address leads nowhere); a copy with another checksum
# is not taken, stays in the cache, and the jar is downloaded instead. A
# stand-in file and its own checksum play the pinned jar.
version=$(sed -n 's/^TLA_VERSION *:= *//p' "$here/link-protocol.mk")
cache=$tmp/cache
mkdir -p "$cache/tla2tools-$version" && echo "a stand-in jar" > "$cache/tla2tools-$version/tla2tools.jar"
pin=$( (command -v sha256sum >/dev/null 2>&1 && sha256sum || shasum -a 256) < "$cache/tla2tools-$version/tla2tools.jar" | cut -d' ' -f1)
rm -f "$jar"
make -s -C "$root" tla-jar TLA_JAR="$jar" TLA_JAR_SHA256="$pin" TLA_JAR_URL="file://$tmp/no-such-file" \
  MINOSD_DOWNLOAD_CACHE="$cache" > "$tmp/out" 2>&1; got=$?
expect "a cached copy with the pinned checksum is taken without a download" 0 'taken from the download cache'
cases=$((cases + 1))
if cmp -s "$jar" "$cache/tla2tools-$version/tla2tools.jar"; then echo "ok    and the jar is that copy"; else echo "FAIL  the jar is not the cached copy"; failed=1; fi
rm -f "$jar"
make -s -C "$root" tla-jar TLA_JAR="$jar" TLA_JAR_URL="file://$tmp/no-such-file" \
  MINOSD_DOWNLOAD_CACHE="$cache" > "$tmp/out" 2>&1; got=$?
expect "a cached copy with another checksum is not taken" 2 'download cache .* does not have the pinned sha256; downloading'
cases=$((cases + 1))
if [ ! -e "$jar" ] && [ -f "$cache/tla2tools-$version/tla2tools.jar" ]; then echo "ok    no jar is left, and the cache is untouched"
else echo "FAIL  a jar was left, or the cached copy was removed"; failed=1; fi
real=.tools/tla2tools-$(sed -n 's/^TLA_VERSION *:= *//p' "$here/link-protocol.mk")/tla2tools.jar
if [ -f "$root/$real" ]; then
  make -s -C "$root" tla-jar > "$tmp/out" 2>&1; got=$?
  echo "checked" >> "$tmp/out"
  expect "the cached jar with the pinned checksum is accepted" 0 'checked'
else
  echo "skip  the cached jar with the pinned checksum: it is not downloaded yet"
fi

echo "$cases cases, $([ "$failed" -eq 0 ] && echo "all as expected" || echo "NOT all as expected")"
exit "$failed"
