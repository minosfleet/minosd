#!/usr/bin/env bash
# make quickstart-test: docs/quickstart.md, run as it is written, on a clean
# Ubuntu 24.04 with systemd (build/quickstart/Dockerfile), in a privileged
# container with its own Docker inside.
#
#   build/quickstart/test.sh
#
# The page installs the release it names, so this tests the page against
# that release, not the tree (make vm-test holds the tree's unit). In one
# shell, in the page's order, the test runs every block marked
# "make quickstart-test runs the next block", after the values block with
# its own: a name that resolves nowhere (the page's path without a public
# name), the container's own address, a password made for the run. Between
# the blocks it does what the page leaves to a person:
#   - after "Start the hub": signs in through Dex's form with curl, and
#     checks that the hub names that person admin of the fleet;
#   - after "A test cluster": makes a cluster and an attach link through the
#     API, checks the link's pin against the certificate, runs minosctl
#     attach with them, and waits until the cluster is connected with both
#     machines;
#   - after "Remove it": checks the hub, Dex and the test cluster are gone.
# Needs Docker, --privileged and outbound HTTPS. Not part of make check.
# Everything it creates is named minosd-quickstart-test-* and removed at the
# end.
set -euo pipefail

cd "$(dirname "$0")/../.."
export DOCKER_HOST=${DOCKER_HOST:-unix://$HOME/.docker/run/docker.sock}
[ -S "${DOCKER_HOST#unix://}" ] || export DOCKER_HOST=unix:///var/run/docker.sock

say() { echo "quickstart-test: $*"; }
fail() { echo "quickstart-test: FAIL: $*" >&2; exit 1; }

name=minosd-quickstart-test-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/minosd-quickstart-test.XXXXXX")
cleanup() {
  docker rm -f -v "$name" >/dev/null 2>&1 || true
  docker volume rm -f "$name-docker" "$name-containerd" >/dev/null 2>&1 || true
  docker rmi -f "$name:image" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# The page's blocks, each in a file named by its order and the step it is
# in: 01-values.sh, 02-packages.sh, ...
awk -v dir="$work" '
  /^## / { step = tolower($0); sub(/^## ([0-9]+\. )?/, "", step); gsub(/[^a-z]+/, "-", step); sub(/-$/, "", step) }
  /<!-- make quickstart-test (runs|sets) the next block -->/ { m = 1; next }
  m == 1 && /^```sh$/ { m = 2; n++; f = sprintf("%s/%02d-%s.sh", dir, n, step); next }
  m == 2 && /^```$/ { m = 0; close(f); next }
  m == 2 { print > f }' docs/quickstart.md
ls "$work"/*.sh >/dev/null 2>&1 || fail "no marked block in docs/quickstart.md"
block() {
  local f
  f=$(ls "$work"/[0-9][0-9]-"$1".sh 2>/dev/null) || fail "docs/quickstart.md has no marked block under the step '$1'"
  cat "$f"
}
want=(your-values packages the-hub-and-minosctl the-certificate dex caddy start-the-hub a-test-cluster-optional remove-it)
for s in "${want[@]}"; do block "$s" >/dev/null; done
[ "$(ls "$work"/[0-9][0-9]-*.sh | wc -l)" -eq ${#want[@]} ] || fail "docs/quickstart.md has marked blocks this test does not know: $(ls "$work" | tr '\n' ' ')"

# One script, in the page's order, with the test's steps between.
{
  echo 'set -euo pipefail'
  echo '. /root/qs/helpers.sh'
  echo 'read() { password=$QS_PASSWORD; }  # the page asks for a password here'
  block your-values
  echo 'name=minosd.quickstart.test email=admin@minosd.test'
  echo 'ip=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1)'
  echo 'case $(uname -m) in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac'
  for s in packages the-hub-and-minosctl the-certificate dex caddy start-the-hub; do
    echo "qs_step '$s'"; block "$s"
  done
  echo 'qs_signin'
  echo "qs_step 'a test cluster'"; block a-test-cluster-optional
  echo 'qs_attach'
  echo "qs_step 'remove it'"; block remove-it
  echo 'qs_gone'
  echo 'echo "quickstart-test: the page ran to its end"'
} > "$work/run.sh"
cp build/quickstart/helpers.sh "$work/helpers.sh"
say "the blocks of docs/quickstart.md, with the test's steps between:"
sed 's/^/    /' "$work/run.sh"

say "building the machine"
docker build -q -t "$name:image" build/quickstart >/dev/null
# Docker 29 keeps images in containerd's store: both on volumes, since an
# overlay mount on the container's own overlay root is refused.
docker volume create "$name-docker" >/dev/null
docker volume create "$name-containerd" >/dev/null
docker run -d --name "$name" --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /run/lock -v "$name-docker:/var/lib/docker" -v "$name-containerd:/var/lib/containerd" "$name:image" >/dev/null
for _ in $(seq 60); do
  state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
  case "$state" in running | degraded) break ;; esac
  sleep 1
done
case "$state" in running | degraded) ;; *) fail "systemd in the container did not start: '$state'" ;; esac
docker exec "$name" mkdir -p /root/qs
docker cp "$work/run.sh" "$name:/root/qs/run.sh"
docker cp "$work/helpers.sh" "$name:/root/qs/helpers.sh"

password=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
say "running the page"
start=$(date +%s)
if ! docker exec -e QS_PASSWORD="$password" "$name" bash /root/qs/run.sh; then
  docker exec "$name" bash -c 'systemctl --no-pager status minosd caddy docker | tail -n 40; journalctl -u minosd --no-pager -o cat | tail -n 30; docker logs dex 2>&1 | tail -n 20' || true
  fail "the page failed (above)"
fi
say "ok in $(($(date +%s) - start)) s"
