#!/usr/bin/env bash
# ci.sh: the end-to-end stand test on a Talos cluster in Docker that is made
# for one run and destroyed after it (make stand-ci).
#
#   build/stand/ci.sh            create, check health, make the test, destroy
#   build/stand/ci.sh sweep      destroy what a run of STAND_CI_RUN left
#
# The cluster is named minosd-ci-$STAND_CI_RUN (a random id when unset) and
# nothing else: the script refuses a name of another form, and refuses to
# start when a container or a network of that name already exists. Its
# talosconfig, kubeconfig and the state of talosctl live in a directory of
# their own under TMPDIR, made for the run and removed with the cluster; HOME
# and KUBECONFIG point there too while talosctl runs, so that nothing is
# merged into a configuration of the machine's user. The cluster's ports are
# published on 127.0.0.1 only.
#
# The cluster is destroyed whatever happens after it was asked for: on
# success, on failure, and on SIGINT, SIGTERM or SIGHUP. On a signal the test
# is told to stop first and gets STAND_CI_GRACE seconds (default 120) to
# remove what it put on the cluster and on this machine; then it is killed
# and the cluster destroyed. Destroying is "talosctl cluster destroy", then a
# sweep of the containers labelled with the cluster's name or named as its
# nodes, and of its network; the script fails when any of them is still
# there afterwards, or cannot be listed. A SIGKILL cannot be caught: "ci.sh
# sweep" with the same STAND_CI_RUN removes what is left. Clusters of other
# names are never touched.
#
# Linux only: the test's registry and hub listen on the address this machine
# has in the cluster's network, which only a Linux host of Docker has. CI
# runs it on a machine of GitHub's, made for the run and thrown away after it.
#
# Takes from the environment (the Makefile sets them): STAND_CI_LINE (the
# Talos line, 1.13 or 1.14), TALOSCTL (talosctl of that line), KUBECTL,
# STAND_CI_IMAGE (the line's Talos image, by digest), MAKE; optional:
# STAND_CI_TARGET (the test: stand-e2e, or stand-faults, stand-midrun,
# stand-wipe, stand-e2e-dns, stand-e2e-apply, stand-e2e-kube, longer runs of it),
# STAND_CI_RUN, STAND_CI_CIDR (default 10.251.0.0/24; only 10.251.0.0/16 to
# 10.254.0.0/16), STAND_CI_PLANT (passed to the test as
# STAND_PLANT), STAND_CI_LOG (a file that gets a copy of the output),
# STAND_CI_GRACE.
set -euo pipefail

say() { echo "stand-ci: $*"; }
die() { echo "stand-ci: $*" >&2; exit 1; }

mode=${1:-run}
case $mode in run | sweep) ;; *) die "usage: $0 [sweep]" ;; esac

run=${STAND_CI_RUN:-}
if [ -z "$run" ]; then
	[ "$mode" = run ] || die "sweep needs STAND_CI_RUN, the id of the run to sweep"
	run=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
fi
# A name of this form only: it is what the sweep relies on.
[[ $run =~ ^[a-z0-9][a-z0-9-]{0,39}$ ]] || die "refused: the run id '$run' is not of the form <lower-case letters, digits, dashes>, at most 40"
name=minosd-ci-$run

[ "$(uname -s)" = Linux ] || die "refused: this runs only on Linux (a CI runner)"
command -v docker > /dev/null || die "docker is not on the PATH"

if [ -n "${STAND_CI_LOG:-}" ]; then
	mkdir -p "$(dirname "$STAND_CI_LOG")"
	exec > >(tee -a "$STAND_CI_LOG") 2>&1
fi

# list_of sets ids (the containers of cluster $1: labelled with its name, or
# named exactly as talosctl names its nodes, so that no other run's cluster
# matches) and nets (its network). It fails when Docker cannot be asked:
# "nothing found" must never stand in for "could not look".
ids='' nets=''
list_of() {
	local n=$1 a b c
	a=$(docker ps -aq --filter "label=talos.cluster.name=$n") || return 1
	b=$(docker ps -aq --filter "name=^/?$n-(controlplane|worker)-[0-9]+\$") || return 1
	c=$(docker network ls -q --filter "name=^$n\$") || return 1
	ids=$(printf '%s\n%s\n' "$a" "$b" | sed '/^$/d' | sort -u)
	nets=$c
}

# sweep_of removes the containers and the network of cluster $1 and fails
# when anything of it is left or cannot be listed.
sweep_of() {
	local n=$1
	list_of "$n" || { echo "stand-ci: THE CONTAINERS OF $n CANNOT BE LISTED" >&2; return 1; }
	if [ -n "$ids" ]; then
		say "removing the containers of $n: $(echo "$ids" | tr '\n' ' ')"
		# shellcheck disable=SC2086 # one id per word
		docker rm --force --volumes $ids > /dev/null || true
	fi
	if [ -n "$nets" ]; then
		say "removing the network $n"
		docker network rm "$n" > /dev/null || true
	fi
	list_of "$n" || { echo "stand-ci: THE CONTAINERS OF $n CANNOT BE LISTED" >&2; return 1; }
	[ -z "$ids" ] || { echo "stand-ci: THE CONTAINERS OF $n ARE STILL THERE" >&2; return 1; }
	[ -z "$nets" ] || { echo "stand-ci: THE NETWORK $n IS STILL THERE" >&2; return 1; }
	say "nothing of $n is left in Docker"
}

if [ "$mode" = sweep ]; then
	sweep_of "$name"
	exit
fi

: "${TALOSCTL:?set TALOSCTL to talosctl of the line}" "${KUBECTL:?set KUBECTL to the kubectl binary}"
: "${STAND_CI_IMAGE:?set STAND_CI_IMAGE to the Talos image, by digest}" "${MAKE:=make}"
line=${STAND_CI_LINE:-1.14}
case $line in 1.13 | 1.14) ;; *) die "refused: STAND_CI_LINE must be 1.13 or 1.14, not '$line'" ;; esac
# The image is the line's: a cluster of another line would pass for this one.
case $STAND_CI_IMAGE in *":v$line."*@sha256:*) ;; *) die "refused: STAND_CI_IMAGE is not an image of Talos $line by digest: '$STAND_CI_IMAGE'" ;; esac
target=${STAND_CI_TARGET:-stand-e2e}
# The test's own bound (E2E_MINUTES of the target) and a quarter of an hour,
# in which the test, the hub and the agent are built too.
create=() with=()
case $target in
stand-e2e) bound=75m ;;
stand-e2e-dns) bound=90m ;;
stand-wipe) bound=95m ;;
stand-faults | stand-midrun) bound=125m ;;
stand-e2e-apply)
	# A container's network is Docker's: no request can cut it off.
	bound=125m with=(E2E_NO_LINK=1)
	;;
stand-e2e-kube)
	# The cluster begins on a lower patch of the version it is upgraded to.
	bound=150m
	case $line in 1.13) from=1.36.2 to=v1.36.7 ;; *) from=1.37.1 to=v1.37.3 ;; esac
	create=(--kubernetes-version "$from") with=(E2E_KUBE_TO="$to" E2E_NO_LINK=1)
	;;
*) die "refused: STAND_CI_TARGET names no test this script runs: '$target'" ;;
esac
grace=${STAND_CI_GRACE:-120}
[[ $grace =~ ^[0-9]{1,4}$ ]] || die "refused: STAND_CI_GRACE must be seconds, not '$grace'"
cidr=${STAND_CI_CIDR:-10.251.0.0/24}
# A range kept for these clusters, away from the networks of other stands.
if ! [[ $cidr =~ ^10\.(25[1-4])\.(0|[1-9][0-9]?|1[0-9][0-9]|2[0-4][0-9]|25[0-5])\.0/24$ ]]; then
	die "refused: STAND_CI_CIDR must be a network 10.251-254.<0-255>.0/24, not '$cidr'"
fi
prefix=${cidr%.0/24}
cp_ip=$prefix.2

# Refuse a name that is taken: a cluster of that name is not this run's.
list_of "$name" || die "Docker cannot be asked for the containers of $name; nothing was created"
[ -z "$ids" ] || die "refused: containers of a cluster named $name already exist; nothing was created or removed (\"ci.sh sweep\" with STAND_CI_RUN=$run removes them when they are a run's leftovers)"
[ -z "$nets" ] || die "refused: a Docker network named $name already exists; nothing was created or removed"

# The nodes' disk is this machine's: a kubelet that finds less than 15 % of it
# free (its default for images) takes no pods, and the cluster never becomes
# healthy. The five above that are for what the run itself writes.
root=$(docker info --format '{{.DockerRootDir}}') || die "Docker did not say where it keeps its data; nothing was created"
used=$(df -P "$root") || die "the disk under $root cannot be read; nothing was created"
used=$(awk 'NR == 2 { sub("%", "", $5); print $5 }' <<< "$used")
[[ $used =~ ^[0-9]+$ ]] || die "the disk under $root cannot be read; nothing was created"
[ "$used" -le 80 ] || die "refused: the disk under $root is $used % full, and the cluster's nodes take no pods from 85 %; nothing was created"
say "the disk under $root is $used % full"

work=$(mktemp -d "${TMPDIR:-/tmp}/minosd-stand-ci.XXXXXX")
chmod 0700 "$work"
dir=$work/$name # the stand directory: its basename is the cluster's name
mkdir -m 0700 "$dir" "$work/home"
child=
group=
created=0
healthy=0
start=$(date +%s)

# bg runs a command as a child and waits for it, so that a signal is taken
# at once rather than after the command ends.
bg() {
	"$@" &
	child=$!
	wait "$child"
	child=
}

# why prints what a cluster that did not become healthy runs, before it is
# destroyed: "no ready pods" alone names no cause. Each question is bounded,
# and one that gets no answer does not hold up the cleanup. No Secret and no
# configuration is read.
why() {
	local k=("$KUBECTL" --kubeconfig "$dir/kubeconfig" --context "admin@$name" --request-timeout=20s)
	say "$name did not become healthy; what it runs:"
	[ -s "$dir/kubeconfig" ] || timeout 1m "$TALOSCTL" --talosconfig "$dir/talosconfig" --context "$name" \
		-n "$cp_ip" -e "$cp_ip" kubeconfig "$dir" > /dev/null || { say "no kubeconfig could be had"; return 0; }
	timeout 1m "${k[@]}" get nodes,pods --all-namespaces -o wide || true
	timeout 1m "${k[@]}" get events --all-namespaces --sort-by=.lastTimestamp | tail -n 60 || true
	timeout 1m "${k[@]}" -n kube-system describe pods -l k8s-app=kube-dns || true
	timeout 1m "${k[@]}" -n kube-system logs -l k8s-app=kube-dns --tail=40 --prefix || true
	timeout 1m "${k[@]}" -n kube-system logs -l k8s-app=flannel --all-containers --tail=40 --prefix || true
}

cleanup() {
	local rc=$1 n=0
	trap '' INT TERM HUP
	if [ -n "$group" ] && kill -0 -- "-$group" 2> /dev/null; then
		say "telling the test to stop; it has $grace s to clean up"
		kill -TERM -- "-$group" 2> /dev/null || true
	elif [ -n "$child" ]; then
		kill -TERM "$child" 2> /dev/null || true
	fi
	# make may end before the test binary it started has cleaned up: wait for
	# the whole group, within the grace.
	if [ -n "$group" ]; then
		while kill -0 -- "-$group" 2> /dev/null && [ "$n" -lt "$grace" ]; do sleep 1; n=$((n + 1)); done
		if kill -0 -- "-$group" 2> /dev/null; then
			say "the test did not end within $grace s; killing it"
			kill -KILL -- "-$group" 2> /dev/null || true
		fi
	fi
	[ -z "$child" ] || wait "$child" 2> /dev/null || true
	if [ "$created" = 1 ]; then
		# What the run wrote, before it is removed: a disk that fills in the
		# middle of a test is seen here.
		df -h "$root" || true
		# A run told to stop has no time for it. A question that fails must not
		# keep the cluster from being destroyed.
		[ "$healthy" = 1 ] || [ "$rc" -gt 128 ] || why || true
		say "destroying the cluster $name"
		HOME=$work/home KUBECONFIG=$work/home/kubeconfig timeout 5m \
			"$TALOSCTL" cluster destroy --name "$name" --state "$work/state" --force || say "talosctl cluster destroy failed; sweeping"
		sweep_of "$name" || rc=1
	fi
	rm -rf "$work"
	say "ended with $rc after $(($(date +%s) - start)) s"
	exit "$rc"
}
trap 'cleanup $?' EXIT
trap 'say "interrupted"; exit 130' INT
trap 'say "terminated"; exit 143' TERM HUP

# From here on the cluster may exist in part: the trap destroys it.
created=1
say "creating the cluster $name ($cidr, one control plane, one worker, $STAND_CI_IMAGE)"
t0=$(date +%s)
bg env HOME="$work/home" KUBECONFIG="$work/home/kubeconfig" timeout 15m \
	"$TALOSCTL" cluster create docker --name "$name" --state "$work/state" \
	--talosconfig-destination "$dir/talosconfig" --image "$STAND_CI_IMAGE" \
	--subnet "$cidr" --workers 1 --host-ip 127.0.0.1 "${create[@]}"
say "created in $(($(date +%s) - t0)) s; published ports of the control plane: $(docker port "$name-controlplane-1" | tr '\n' ' ')"

tc=("$TALOSCTL" --talosconfig "$dir/talosconfig" --context "$name")
bg timeout 2m "${tc[@]}" -n "$cp_ip" -e "$cp_ip" kubeconfig "$dir" > /dev/null
[ -s "$dir/kubeconfig" ] || die "no kubeconfig was written for $name"
kc=("$KUBECTL" --kubeconfig "$dir/kubeconfig" --context "admin@$name")
t0=$(date +%s)
bg timeout 11m "${tc[@]}" -n "$cp_ip" health --wait-timeout 10m
bg timeout 6m "${kc[@]}" wait --for=condition=Ready nodes --all --timeout=5m
healthy=1
say "healthy in $(($(date +%s) - t0)) s"

say "running make $target on $name, Talos $line"
# Its own session, so that the whole test can be signalled; bounded above
# the test's own time.
setsid timeout --kill-after=2m "$bound" "$MAKE" "$target" STAND_E2E="$line" "STAND_${line/./}=$dir" "TALOSCTL_${line/./}=$TALOSCTL" KUBECTL="$KUBECTL" \
	STAND_PLANT="${STAND_CI_PLANT:-}" "${with[@]}" &
child=$!
group=$child
rc=0
wait "$child" || rc=$?
child=
say "make $target exited $rc"
exit "$rc"
