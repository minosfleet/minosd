#!/usr/bin/env bash
# make vm-test: the hub on one machine, as docs/install.md ("One machine")
# installs it, under systemd in a container.
#
#   build/vm/unit-test.sh [minosd binary for linux]
#
# Without an argument it builds cmd/minosd for linux on the machine's own
# architecture (without the web interface, which this test does not read).
# Given a binary, such as the one of a release archive, it tests that one.
#
# The container runs systemd as PID 1 (build/vm/Dockerfile) and needs
# --privileged, so that systemd can set up the unit's sandbox: namespaces,
# mounts, the seccomp filter. In it the test:
#   1. runs the installation block of docs/install.md as it is written,
#      with deploy/systemd/minosd.service and deploy/systemd/minosd.json;
#   2. waits for /readyz, and checks the state directory: the store and the
#      link CA, owned by minosd, the key 0600;
#   3. checks the running process: no capabilities, no new privileges, a
#      seccomp filter, not restarted;
#   4. holds the unit's sandbox to systemd-analyze security's exposure;
#   5. backs the store up while the hub runs, as the docs say, and checks
#      the copy;
#   6. restarts the hub: the same link CA loads back and /readyz answers;
#   7. stops it: a clean stop within the unit's timeout, and no error in
#      its log.
# Everything it creates is named minosd-vm-test-* and removed at the end.
set -euo pipefail

cd "$(dirname "$0")/../.."
export DOCKER_HOST=${DOCKER_HOST:-unix://$HOME/.docker/run/docker.sock}
[ -S "${DOCKER_HOST#unix://}" ] || export DOCKER_HOST=unix:///var/run/docker.sock

# The highest overall exposure systemd-analyze security may give the unit.
# Measured on the systemd of build/vm/Dockerfile: 1.2 for the unit as it
# is; dropping the system call filter gave 2.8, dropping ProtectClock 1.3.
# Not every option is weighed by the score.
MAX_EXPOSURE=${MAX_EXPOSURE:-1.2}

say() { echo "vm-test: $*"; }
fail() { echo "vm-test: FAIL: $*" >&2; exit 1; }

name=minosd-vm-test-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/minosd-vm-test.XXXXXX")
cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker rmi -f "$name:image" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

vm() { docker exec "$name" bash -c "$1"; }

# The binary.
if [ $# -ge 1 ]; then
  cp "$1" "$work/minosd"
else
  arch=$(docker info --format '{{.Architecture}}')
  case "$arch" in x86_64 | amd64) arch=amd64 ;; aarch64 | arm64) arch=arm64 ;; *) fail "unknown architecture $arch" ;; esac
  say "building cmd/minosd for linux/$arch"
  env -u GOFLAGS CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -o "$work/minosd" ./cmd/minosd
fi

# The installation block of the docs: the shell block after the marker.
awk '/<!-- make vm-test runs the next block -->/ { m = 1; next }
     m == 1 && /^```sh$/ { m = 2; next }
     m == 2 && /^```$/ { exit }
     m == 2 { print }' docs/install.md > "$work/install.sh"
[ -s "$work/install.sh" ] || fail "no installation block found in docs/install.md"
say "the installation block of docs/install.md:"
sed 's/^/    /' "$work/install.sh"
cp deploy/systemd/minosd.service deploy/systemd/minosd.json "$work/"
# The provider is reached only at a sign-in; the file must only exist.
printf 'not-a-real-secret\n' > "$work/oidc-client-secret"

say "building the machine"
docker build -q -t "$name:image" build/vm >/dev/null
docker run -d --name "$name" --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /run/lock "$name:image" >/dev/null
for _ in $(seq 60); do
  state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
  case "$state" in running | degraded) break ;; esac
  sleep 1
done
case "$state" in running | degraded) ;; *) fail "systemd in the container did not start: '$state'" ;; esac
say "$(docker exec "$name" systemctl --version | head -n 1)"
docker exec "$name" mkdir /root/install
docker cp "$work/." "$name:/root/install/"

say "running the installation block"
vm 'cd /root/install && sudo() { "$@"; } && set -e && . ./install.sh'

ready() {
  for _ in $(seq 60); do
    if vm 'curl -fsS -o /dev/null http://127.0.0.1:9090/readyz' 2>/dev/null; then return 0; fi
    sleep 1
  done
  vm 'systemctl status --no-pager minosd; journalctl -u minosd --no-pager -o cat | tail -n 40' || true
  fail "/readyz did not answer within 60 s"
}
ready
say "/readyz answers"

# The state directory.
got=$(vm 'stat -c "%n %U %G %a" /var/lib/minosd /var/lib/minosd/minosd.db /var/lib/minosd/link-ca.crt /var/lib/minosd/link-ca.key')
echo "$got" | sed 's/^/    /'
for want in "/var/lib/minosd minosd minosd 700" "/var/lib/minosd/minosd.db minosd minosd 600" \
  "/var/lib/minosd/link-ca.key minosd minosd 600"; do
  grep -qxF "$want" <<<"$got" || fail "expected '$want'"
done
fingerprint=$(vm 'sha256sum /var/lib/minosd/link-ca.crt')

# The running process.
pid=$(vm 'systemctl show -p MainPID --value minosd')
status=$(vm "grep -E '^(Uid|CapEff|CapPrm|CapBnd|NoNewPrivs|Seccomp):' /proc/$pid/status")
echo "$status" | sed 's/^/    /'
uid=$(vm 'id -u minosd')
grep -qE "^Uid:[[:space:]]+$uid[[:space:]]" <<<"$status" || fail "the hub does not run as minosd"
for want in 'CapEff:\s+0+$' 'CapPrm:\s+0+$' 'CapBnd:\s+0+$' 'NoNewPrivs:\s+1$' 'Seccomp:\s+2$'; do
  grep -qP "^$want" <<<"$status" || fail "the process status has no line matching $want"
done
[ "$(vm 'systemctl show -p NRestarts --value minosd')" = 0 ] || fail "the hub was restarted"

# The sandbox, as systemd scores it.
vm 'systemd-analyze security --no-pager minosd.service' > "$work/security.txt" || true
exposure=$(sed -n 's/.*Overall exposure level for minosd.service: \([0-9.]*\).*/\1/p' "$work/security.txt")
[ -n "$exposure" ] || { cat "$work/security.txt"; fail "systemd-analyze security gave no exposure"; }
say "systemd-analyze security: exposure $exposure (at most $MAX_EXPOSURE)"
awk -v e="$exposure" -v m="$MAX_EXPOSURE" 'BEGIN { exit !(e <= m) }' || {
  grep -E '^✗' "$work/security.txt" | sed 's/^/    /' || true
  fail "the unit's exposure $exposure is above $MAX_EXPOSURE: a protection was dropped"
}

# The backup of the docs, while the hub runs.
vm 'install -d -m 0700 -o minosd -g minosd /var/backups/minosd'
vm 'runuser -u minosd -- sqlite3 /var/lib/minosd/minosd.db ".backup /var/backups/minosd/minosd.db"'
check=$(vm 'sqlite3 -readonly /var/backups/minosd/minosd.db "PRAGMA integrity_check"')
[ "$check" = ok ] || fail "the backup's integrity check said: $check"
tables=$(vm "sqlite3 -readonly /var/backups/minosd/minosd.db \"SELECT count(*) FROM sqlite_master WHERE type = 'table'\"")
[ "$tables" -gt 0 ] || fail "the backup holds no table"
say "the online backup holds $tables tables and passes its integrity check"

# A restart loads the same link CA back.
vm 'systemctl restart minosd'
ready
[ "$(vm 'sha256sum /var/lib/minosd/link-ca.crt')" = "$fingerprint" ] || fail "the link CA changed across a restart"
say "restarted on the same link CA"

# A clean stop.
start=$(date +%s)
vm 'systemctl stop minosd'
took=$(($(date +%s) - start))
result=$(vm 'systemctl show -p Result --value minosd')
[ "$result" = success ] || fail "the stop ended as '$result'"
[ "$took" -lt 60 ] || fail "the stop took ${took}s"
if vm 'journalctl -u minosd --no-pager -o cat' | grep -E '"level":"ERROR"'; then
  fail "the hub logged an error"
fi
say "stopped cleanly in ${took}s"
say "ok"
