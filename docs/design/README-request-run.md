# The agent's request run: model and harness

`request_run.tla` models how the agent runs one request (a Talos or
Kubernetes upgrade, or an apply): one machine at a time, by the session that
holds the Lease, reported to the hub, taken over by the next session from
the last report the hub took, paused between steps in the step mode, called
off by the owner. `internal/agent/upgrade/harness_test.go` checks the same
rules on the engine's code, over seeded scenarios on its fakes.

## What the model abstracts

A machine's step is: report the cordon, wait until the hub took that
report, cordon; report the disruptive call (a reboot; for Kubernetes and
applies, a try), wait until the hub took that report, read the gates of the
other control planes and make the call in one step, check that the machine
came back on the target, give the node back. Reports are messages that
reach the hub in order, but for a bounded number that arrive after a newer
one. The fence ends at any moment; the Lease lapses only after its holder's
fence ended (the agent's renew deadline is shorter than the Lease). The
hub's acknowledgement timer has generations.

The gates and the call are one step: a remote read cannot be made atomic
with a reboot, and the model states that limit instead of hiding it.

## Rules

| | Rule |
|---|---|
| R1 | No session acts after its fence ended; two fences are never up at once. |
| R2 | A machine takes at most one disruptive call. |
| R3 | The hub's checkpoint of a machine never goes back. |
| R4 | A control plane is called only while every other is up and healthy, as read after the hub took its report. |
| R5 | Once the request is final, the run's cordon is on no node unless the checkpoint says it is kept. |
| R6 | The request is done only when every machine is done. |
| R7 | While paused, nothing is in flight and nothing is cordoned but what is said kept. |
| R8 | The timer cuts the fence only for its current generation. |

## Bounds

Two control planes (each is cordoned, drained and rebooted as a worker
is, and the gate of one reads the other), two sessions, at most two reports
in flight. Each fault class is checked in its own configuration (none, one
unhealthy control plane, one lost answer, one refused call, one late
report, and the step mode without faults): with all of them at once, or a
worker added, the state space did not finish (over 33 million distinct
states with the queue still growing). A fault that needs two classes at
once is outside what the model shows.

## Checks

`make model-check-run` runs TLC (pinned jar, a Java container without a
network) on every row of `request-run-configs.tsv`, which must hold, and on
every broken variant of `request-run-mutants/`, each of which must break
the rule its row names. The variants include four faults the engine must not have (the gates read
before the wait for the hub, a call made again after a lost answer, a
report taken whatever its revision, a stale timer callback) and a cordon
made before the hub took the report that says so.

The harness (`TestTheEngineUnderRandomFaults`) holds R1-R3 and R5-R7 on the
code; R4 and R8 have their own tests. `MINOSD_HARNESS_SEED` replays a seed.

## What they hold

- A node is cordoned only after the hub took the report that says so, as
  a reboot is: otherwise a session whose fence ended in between leaves the
  next one a machine still pending, whose cordon it reads as the owner's
  and never names, and the request can end done with the node cordoned.
- A machine taken over while cordoning and ended before this run's own
  cordon, and a machine asked to reboot that did not end done (a Talos
  upgrade), keep their node cordoned: the agent's log says both, with the
  command, and the console says the second.
- A machine taken over in a step whose node IP was not read is asked for it
  again before anything is written: until the end of the wait for its boot,
  or as long as any read is retried when nothing rebooted it. Another
  machine's answer ends it failed, unreachable; its node stays cordoned,
  which the log says with the command. No answer ends it failed too, its
  node treated as any machine's that stopped there.

The model is frozen: a change to the run's lifecycle is checked by the
harness and by named tests, not by new rounds of the model.
