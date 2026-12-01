#!/usr/bin/env bash
# ci-driver.sh: run build/stand/ci.sh from a CI job that itself runs in a
# container with the host's Docker socket (make stand-ci-driver).
#
#   build/stand/ci-driver.sh          run ci.sh in a sibling container and wait
#   build/stand/ci-driver.sh stop     stop that container, letting ci.sh
#                                     destroy its cluster, then sweep
#
# The cluster's nodes are containers of the host's Docker, siblings of the
# job's container. The test's registry and hub must listen on the address the
# host has in the cluster's network, and the registry runs on the host's
# network: neither works from the job's own network namespace. So ci.sh runs
# in a sibling container on the host's network, made from the job
# container's own image, as the job's user, with the Docker socket and the
# job's work folder (at the same path on the host and in both containers,
# which is how the runner is started) and nothing else of the host. The
# toolchain, the checkout and every cache are under that work folder. Host
# networking gives this container nothing the Docker socket does not already
# give the job.
#
# The container is named minosd-ci-driver-$STAND_CI_RUN and gets the
# runner's own limits (24 CPUs, 32 GB). A failed or cancelled job's "always"
# step runs "stop": docker stop gives ci.sh SIGTERM and 240 s before Docker
# kills it; ci.sh gives the test 120 s of that, then destroys the cluster
# (about 10 s); then the sweep of ci.sh removes whatever is left of
# minosd-ci-$STAND_CI_RUN. GitHub ends a cancelled job's remaining steps
# five minutes after the cancel. If the step is ended first, the stop goes
# on without it (Docker 29.1.3 on the project's machine finished a stop
# whose client was gone with the container's own exit, not a kill), and
# the next run removes a cluster whose driver container is gone (ci.sh).
#
# Takes the environment of make stand-ci (STAND_CI_ENV in the Makefile) and
# RUNNER_TEMP from the job.
set -euo pipefail

say() { echo "stand-ci-driver: $*"; }
die() { echo "stand-ci-driver: $*" >&2; exit 1; }

: "${STAND_CI_RUN:?set STAND_CI_RUN to the id of the run}" "${RUNNER_TEMP:?not in a CI job: RUNNER_TEMP is not set}"
[[ $STAND_CI_RUN =~ ^[a-z0-9][a-z0-9-]{0,39}$ ]] || die "refused: STAND_CI_RUN '$STAND_CI_RUN' is not of the form <lower-case letters, digits, dashes>"
case $STAND_CI_RUN in driver*) die "refused: STAND_CI_RUN '$STAND_CI_RUN' begins with \"driver\"" ;; esac
driver=minosd-ci-driver-$STAND_CI_RUN
here=$(cd "$(dirname "$0")" && pwd)

if [ "${1:-}" = stop ]; then
	if [ -n "$(docker ps -aq --filter "name=^$driver\$")" ]; then
		say "stopping $driver (up to 240 s for its cleanup)"
		docker stop -t 240 "$driver" > /dev/null || true
		docker rm --force "$driver" > /dev/null 2>&1 || true
	fi
	exec "$here/ci.sh" sweep
fi

: "${TALOSCTL:?}" "${KUBECTL:?}" "${STAND_CI_IMAGE:?}" "${STAND_CI_LOG:?}"
self=$(cat /etc/hostname)
image=$(docker inspect --format '{{.Config.Image}}' "$self") || die "this job's container ($self) cannot be found in Docker: is this a containerised runner?"
work=$(dirname "$RUNNER_TEMP") # the runner's work folder: _temp, _tool and the checkout
case $PWD in "$work"/*) ;; *) die "refused: the checkout $PWD is not under the work folder $work" ;; esac
[ -z "$(docker ps -aq --filter "name=^$driver\$")" ] || die "refused: a container named $driver already exists"

home=$RUNNER_TEMP/stand-ci-home
mkdir -p "$home" "$RUNNER_TEMP/stand-ci-tmp"
socket_gid=$(stat -c %g /var/run/docker.sock)
say "running build/stand/ci.sh in $driver ($image, host network)"
# Signals reach ci.sh through docker run's proxy and the container's init.
exec docker run --rm --init --name "$driver" --network host --cpus 24 --memory 32g \
	--user "$(id -u):$(id -g)" --group-add "$socket_gid" \
	-v /var/run/docker.sock:/var/run/docker.sock -v "$work:$work" -w "$PWD" \
	-e PATH="$PATH" -e HOME="$home" -e TMPDIR="$RUNNER_TEMP/stand-ci-tmp" \
	-e GOCACHE="$home/go-build" -e GOMODCACHE="$home/go-mod" -e GOTOOLCHAIN=local \
	-e TALOSCTL -e KUBECTL -e STAND_CI_IMAGE -e STAND_CI_RUN -e STAND_CI_CIDR -e STAND_CI_PLANT -e STAND_CI_LOG -e MAKE=make \
	--entrypoint build/stand/ci.sh "$image"
