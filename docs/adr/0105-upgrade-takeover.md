# 0105. Upgrade requests: a later session of the agent takes a run over

Date: 2026-12-04

Status: accepted. Builds on [ADR-0100](0100-upgrade-requests.md).

## Context

The hub takes the reports of an upgrade request only from the session of
the agent it was given in. A run outlives a session in ordinary ways: the
agent's pod is restarted, or the agent's own machine is rebooted by the
run itself (it goes last for that reason). Without a takeover such a run
ends `agentLost` ten minutes later, with a node possibly left cordoned.

The review of the hub's side found four more faults: a request the hub
ended while the agent still ran it no longer held the cluster, so another
request could be given beside the run; a machine that joined the view
during a run of every machine made a true end impossible; a machine's
reason was held to no list; and a running report that named no machine
emptied the request's machines.

## Decision

- **Takeover.** A request that runs or is paused when its session ends is
  given, in the poll of the cluster's next session that said the manage
  mode and `upgrade_requests`, once nothing was heard of it for two report
  periods (two minutes; the agent reports at least every minute), with the
  last step the hub took of each machine (`last`), whether its pause was
  resumed (`resumed`) and the flag `takeover`, true also when `last` is
  empty. The two minutes are a rule on what the store holds, so they hold
  across hub processes on one database; until then the new session is
  given nothing. Its
  session moves to the new one; reports of the earlier one are refused
  from then on. The new session's polls are given the takeover until it
  reports. The bound of a quiet agent counts again from the move, once
  for each session that reported, so a chain of sessions that never
  report cannot keep a request open. A request not yet taken (`sent`)
  still ends `agentLost` in another session, as before. While the request
  is open nothing else is given.
- **A paused request taken over** that nobody resumed stays paused. Until
  a caller resumes it, a report of the new session is refused with stop
  when any machine, control planes included, leaves the state the hub
  kept for it (a pending machine found at the version, or skipped by the
  run's end, changes nothing). The agent's engine, on such a takeover,
  pauses before it changes any machine, and counts a worker done in
  `last` as the first worker, also when it is its own machine. A paused
  report taken again clears `resumed`, so that a late copy of a report
  from before the pause cannot leave the request resumed.
- **A request the hub ended holds the cluster.** One the agent had begun
  (a report of it was taken) and the hub ended without the agent's own end
  holds the cluster until that end, or for its drain timeout and ten
  minutes past the hub's end. No apply request, agent update or other
  upgrade request is given meanwhile, and the store does not delete it
  then.
- **A request of every machine is frozen when it is first given** to the
  machines of the view, by the addresses the agent names them by, and is
  offered as a request of those machines. A machine that joins later is
  `notChosen`; the end is judged over that list. While the view names no
  machine yet the request waits (and ends `notTaken` after thirty
  minutes); a view of more than 256 machines, or with a machine named by
  no address, ends it at once `failed` with the reason `refused` (nothing
  was done): an empty list would read as every machine, and a machine left
  out would not be upgraded.
- **A machine's reason** is a word of the agent's closed list; a test
  holds the hub's copy equal to the agent's, and fails when the agent's
  list is not in the tree. A report that names no machine, its end
  included, keeps the machines; an end "refused before any machine"
  (`pathRefused`, `signatureRefused`, `refused`) is judged over the kept
  machines too, so a run that changed a machine never ends so.

## Consequences

- The earlier agent process must stop changing machines when it loses its
  Lease or its session, and the engine begins no machine before a report
  of its own session was taken (its Proceed): the two minutes of quiet
  are not a lock, only the time such a process has to see that it lost.

- The agent's engine must take `last` and `resumed`, report the takeover
  promptly, and never run the same request twice in one session (each
  poll gives the takeover again until a report is taken).
- A machine reported `rebooting` or `checking` is passed on with the
  start the hub kept; a start the hub did not keep (the agent's clock far
  off) leaves it without one, and the engine refuses such a takeover.
- The API does not change: a frozen request still reads as a request of
  every machine. An upgrade request created while a run holds the cluster
  waits, and ends `notTaken` if the hold outlasts thirty minutes.
- Still no agent of this release says `upgrade_requests`.

Later: 2026-12-04, the manage agent of this release says `upgrade_requests` and stops changing machines 90 s after its last taken report, or at once when its session or Lease is lost ([ADR-0107](0107-upgrade-wiring.md)).

Later: 2026-12-06, [ADR-0109](0109-upgrade-reports-revision-and-node-uid.md): reports are numbered per session, and a report whose number is not higher than one taken changes nothing.
