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
  mode and `upgrade_requests`, with the last step the hub took of each
  machine (`last`) and whether its pause was resumed (`resumed`). Its
  session moves to the new one; reports of the earlier one are refused
  from then on. The new session's polls are given the takeover until it
  reports. The bound of a quiet agent counts again from the move, once
  for each session that reported, so a chain of sessions that never
  report cannot keep a request open. A request not yet taken (`sent`)
  still ends `agentLost` in another session, as before. While the request
  is open nothing else is given.
- **A paused request taken over** shows `running` until the new session
  reports `paused` again (the agent's run begins with a running report);
  until a caller resumes it, the hub refuses any report that has begun
  more than one worker, so the pause is held by the machines, not only by
  the phase.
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
  machine, names one by no address, or names more than 256, the request
  waits (and ends `notTaken` after thirty minutes): an empty list would
  read as every machine, and a machine left out would not be upgraded.
- **A machine's reason** is a word of the agent's closed list; a test
  holds the hub's copy equal to the agent's. A report of the run that
  names no machine keeps the machines.

## Consequences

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
