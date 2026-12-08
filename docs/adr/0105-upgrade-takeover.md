# 0105. Upgrade requests: a later session of the agent takes a run over

Date: 2026-12-04

## Context

The hub took an upgrade request's reports only from the session it was given
in, and a run outlives sessions in ordinary ways (a pod restart, the agent's
own machine rebooted): it ended `agentLost` with a node maybe cordoned.

## Decision

- Takeover: a running or paused request whose session ended is given in the
  poll of the next manage session that says `upgrade_requests`, after two
  minutes of silence (a rule on the store, so it holds across hub
  processes), with each machine's last taken step (`last`), `resumed` and
  `takeover`. Reports of the earlier session are refused from then.
- A paused request taken over stays paused; until resumed, a report that
  moves a machine is refused with stop.
- A request the hub ended that the agent had begun holds the cluster until
  the agent's end, or the drain timeout plus ten minutes.
- An all-machines request is frozen to the view's machines when first given;
  later machines are `notChosen`. Over 256 machines or an unnamed machine
  ends it `refused`.
- A machine's reason is a word of the agent's list; a test holds the copies
  equal. A report naming no machine keeps the machines; a refusal is judged
  over them too, so a run that changed a machine never ends refused.

## Consequences

- The earlier process must stop changing machines when it loses its Lease
  or session, and the engine begins no machine before its own report was
  taken: the two minutes are not a lock.
- The engine must take `last` and `resumed` and never run a request twice
  in one session.

Later: 2026-12-04, [0107](0107-upgrade-wiring.md): the agent stops changing
machines 90 s after its last taken report, or at once on a lost session.

Later: 2026-12-06, [0109](0109-upgrade-reports-revision-and-node-uid.md):
reports are numbered; an old number changes nothing.
