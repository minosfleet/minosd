# The end-to-end stand test in CI

`make stand-ci` runs `make stand-e2e` (see [attach.md](../attach.md)) on a
Talos cluster that is made for the run and destroyed after it. The workflow
`stand` runs it when started by hand (`workflow_dispatch`), before a merge
that needs it; it does not run on pull requests or on pushes.

## What a run does

1. Refuses unless the machine is Linux, the cluster's name is
   `minosd-ci-<id>` (lower-case letters, digits and dashes), and no
   container or network of that name exists.
2. Creates the cluster with `talosctl cluster create docker` of the
   Makefile's talosctl 1.14, from the Talos image pinned by digest: one
   control plane and one worker, in the Docker network `minosd-ci-<id>`
   (`STAND_CI_CIDR`, by default `10.251.0.0/24`). The talosconfig, the
   kubeconfig and the state of talosctl go to a directory of mode 0700 made
   for the run under `TMPDIR`; `HOME` and `KUBECONFIG` point there while
   talosctl runs, so nothing is merged into the configuration of the
   machine's user.
3. Waits for `talosctl health` and for every node to be Ready.
4. Runs `make stand-e2e STAND_E2E=1.14` with that directory as the stand.
5. Destroys the cluster: `talosctl cluster destroy`, then a sweep of the
   containers labelled with the cluster's name or named after it and of its
   network. The run fails when any of them is still there. The directory
   with the cluster's files is removed.

Step 5 runs after a success, a failure, and on SIGINT, SIGTERM or SIGHUP.
On a signal the test is told to stop first, and is given 120 s
(`STAND_CI_GRACE`) to remove what it put on the cluster and on the machine
(its registry container and its hub); then it is killed. A run killed
outright (SIGKILL) leaves the cluster; `make stand-ci-sweep
STAND_CI_RUN=<id>` removes it, and so does the next run when it was a CI
run (`minosd-ci-gh<run>-<attempt>`) whose driver container (below) is gone.
No other cluster is touched. What the test itself can leave, such as its
registry container when it was killed, is listed in
[attach.md](../attach.md); the next run refuses to start while that
container is there.

The cluster's ports are published on 127.0.0.1 only. Every Docker query of
the script fails the run when Docker cannot answer: "nothing found" never
stands in for "could not look". The network must lie in
10.251.0.0/16 to 10.254.0.0/16.

The output is copied to `tmp/stand-ci/stand-ci.log`. It is the only file the
workflow keeps: the test prints no configuration, token or key, and the
directories that held the cluster's and the hub's files are gone by then.

## Why the test runs on the host's network in CI

The project's runner runs each job in a container that has the host's
Docker socket. The cluster's nodes are then sibling containers on a network
of the host, and the test needs two things the job's container does not
have:

- an address in the cluster's network on which the nodes reach the test's
  registry and hub (the test takes the address of the interface whose
  network holds the nodes);
- the registry, which the test starts with `--network host`, listening on
  that same address.

On a Linux host of Docker both hold for a process on the host's network:
the host has the network's gateway address on the network's bridge. So in
CI, `make stand-ci-driver` runs `build/stand/ci.sh` in a sibling container
on the host's network, made from the job's own image, as the job's user,
with the Docker socket and the job's work folder (the same path on the host
and in both containers) and nothing else of the host. Host networking gives
that container nothing the Docker socket does not already give the job.

Talos's own CI runs its Docker end-to-end test directly on its runner
machines, with the cluster destroyed by a shell trap; this is the same
shape with one more container in between.

The driver container has the runner's limits (24 CPUs, 32 GB). If the job
fails, times out or is cancelled, its `always` step
(`make stand-ci-sweep-driver`) stops that container with 240 s of grace,
during which `ci.sh` gives the test 120 s and destroys the cluster, and
then sweeps. GitHub ends what still runs of a cancelled job five minutes
after the cancel. Should the step be ended before the stop is done, Docker
carries the stop on without its client (seen on Docker 29.1.3, where such
a stop ended with the container's own exit, not a kill), and the next run
removes a cluster left behind.

## Limits

- Linux only. Docker Desktop gives the host no address in a container
  network, so the test could not be reached; the script refuses other
  systems.
- One run at a time on a machine: the test refuses to start while the
  registry container of another run (`minosd-registry-*`) exists, and two
  clusters cannot share `STAND_CI_CIDR`. The workflow runs one at a time.
- Talos 1.14 only; the 1.13 line and the upgrade paths run on stands of
  virtual machines.
- Talos in Docker runs no installer and cannot be upgraded or reset: the
  paths that need that stay on virtual machines.
