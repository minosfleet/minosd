# Faults on a real stand

`make stand-faults` is the end-to-end stand test (`make stand-e2e`,
`internal/attach/stande2e_test.go`) with three faults injected between the
first view of the cluster and the detach. The faults come from outside the
processes, with the tools an operator has: `kubectl` against the cluster
and signals to the hub's process. Nothing is installed in the cluster
beyond what attach installs, and no code in the hub or the agent knows it
is under test. The code is `internal/attach/stande2e_faults_test.go`.

Faults inside the processes (a store that fails, a connection that stalls
under TLS, a Kubernetes or Talos API that answers with errors, clocks that
skew) are tested in the packages that own those interfaces, without a
stand.

## The faults

| Fault | How it is injected | What must hold afterwards | Bound |
|---|---|---|---|
| The agent's pod dies | `kubectl delete pod --grace-period=0 --force` when the agent's next report is due (its period after the last one the hub took) | a new pod holds the Lease; a report later than the moment the new pod was seen holding it reaches the hub (an earlier one may be the old pod's); the agent did not enrol again and the join token is as the first enrolment left it | the Lease's 30 s plus 4 minutes |
| The hub is down | SIGTERM to the hub; started again after 6 minutes (past the agent's longest backoff of 5 minutes) on the same store, CA and addresses | while it is down, `talosctl health` and `kubectl get nodes` answer with the owner's files, as it goes down and again 90 seconds before it comes back; on start the hub shows the view it had, or a newer one; the same agent pod, not restarted, reports again by itself | the longest backoff plus one period plus a minute (7 minutes) from the hub's readiness |
| The hub goes silent | SIGSTOP to the hub for 150 seconds, then SIGCONT: the connections stay open and nothing answers on them | the same agent pod, not restarted, sends a report that reaches the hub later than one report period after SIGCONT: requests that waited in the kernel are answered within milliseconds of SIGCONT and prove nothing about the agent | 20 minutes from SIGCONT (see below) |

At every read of the cluster while the hub runs, the view never goes
back: the time of the observation and the time the agent was last seen
never decrease, and the time of the first enrolment does not move.

After each fault (not at every read):

- the hub's log holds one enrolment for the whole run, and the join token
  is as the first enrolment left it;
- the cluster is shown `connected` once the report the fault waits for
  arrived.

After the three faults the view is held against what `talosctl` and
`kubectl` read from the cluster again, and the run goes on to the detach
and the comparison with the snapshot taken before attach, exactly as
`make stand-e2e`: the difference must be what Talos itself leaves.

The pure functions behind these checks (the comparison of two views and
the count of enrolments in the hub's log) have their own cases in
`TestFaultChecks` (`go test -tags stand -run TestFaultChecks
./internal/attach/`), each seen failing against a broken function. The
waits and bounds of the faults themselves have not been seen failing on a
stand.

## Limits

- A frozen hub is not a cut network: the kernel of the hub's machine still
  acknowledges what the agent sends, and when the hub is let go it answers
  the requests that waited. A cut where packets are dropped needs a rule in
  the firewall of the machine that runs the stand, which this test does not
  add.
- The bound of the silent hub is the one the code has today: an HTTP/2
  connection that goes silent can be kept by the agent until the operating
  system gives it up. A slower recovery than after an outage is logged as
  a finding without failing the run.
- Deleting the pod with no grace period is not a crash: the kubelet
  still sends SIGTERM, and the old pod gave the Lease up before it ended
  (the new pod held it 2 seconds after the delete). The wait for a stale
  Lease is not exercised here.
- "In the middle of a report" is aimed at, not proven: the pod is deleted
  when its next report is due, and the test cannot see inside the pod
  whether a chunk was in flight.
- The faults run on one Talos line per run (the lines named in
  `STAND_E2E`), on a stand of virtual machines; a stand in Docker Desktop
  cannot pull the agent's image. A stand in Docker on a Linux host can
  ([stand-ci.md](stand-ci.md)), but the faults have not been run on one.
