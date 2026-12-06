# 0109. Upgrade reports carry a number, a whole request's refusal word and the UID of the Node the run cordoned; the fence's timer has a generation

Date: 2026-12-06

Status: accepted. Amends [ADR-0105](0105-upgrade-takeover.md),
[ADR-0106](0106-upgrade-drain.md) and [ADR-0107](0107-upgrade-wiring.md).

## Context

An upgrade request's reports carried the session and the request, not
their order. The agent sends them one at a time, but a copy of an older
report that reaches the hub after a newer one (a retry whose first try was
only late) replaced the stored machines: a machine stored `rebooting` could
go back to `installed`, and a session that takes the run over installs a
machine in `installed` again instead of waiting for its boot.

A run the agent refused before any machine changed ended `pathRefused`,
`signatureRefused` or `refused`. Its word (`schematicUnknown`,
`chosenMachineGone`, `rightsMissing` and the rest) reached the hub only
on a machine's step; a refusal decided on no machine lost it.

The run named a machine's Node by its InternalIP and kept, in its report,
only that it cordoned it (`cordonedByRun`). A Node deleted and made again at
the same address, and cordoned by someone else, would be uncordoned by the
run or by the session that takes it over. Kubernetes gives each object a
UID that is never reused; the merge patch's `resourceVersion` holds only
against changes since the read.

The fence's timer was reset on each report taken, and its callback cut the
fence without looking at the deadline. Go may run an `AfterFunc` callback
whose timer had fired after `Reset`, so a run just renewed could be cut.

## Decision

- **Numbered reports.** The agent numbers its reports of a request in a
  session from 1, one up for every report sent, a report sent again
  included; a request given again in the same session goes on with the
  numbers. The hub keeps the highest number it took of the request for the
  session the request was given to (`upgrade_requests.revision`). A report
  whose number is not higher is answered taken, so the agent goes on, and
  changes nothing the hub keeps; its stop is the request's as it stands. A
  takeover's session counts from 1 again. Number 0 is an agent of an
  earlier release: taken in the order it comes, as before, until a
  numbered report was taken in the session.
- **The refusal's word.** A run ended with one of the three refusals sends
  the word that refused it. The hub takes it only with its end, and only a
  word of the agent's list for that end (held equal to the engine's by a
  test that reads its source), keeps it
  (`upgrade_requests.refused_because`) and gives it as the request's
  `refusedBecause`, a read-only field; the console says it in words.
- **The Node's UID.** Cordon reads the Node at the machine's address,
  patches it with its `resourceVersion` and `uid`, and gives the run the
  UID; a Node whose UID is not of the form Kubernetes gives is not
  cordoned. The step that says `cordonedByRun` carries the UID; the hub
  keeps it with the step and gives it back in a takeover's last report.
  Every uncordon, by the run, by the give-back of a machine that ends
  before its reboot, or after a takeover, goes only to a Node of that UID.
  A Node of another UID keeps its cordon and the machine says
  `nodeReplaced`; a step `cordonedByRun` without a UID (an earlier agent)
  keeps its cordon and the machine says `cordonKept`. The words are on the
  machine when it ends done; one that ends before its reboot keeps its own
  reason, and the agent's log says that the cordon stays and names
  `kubectl uncordon`. The hub's list of a machine's words gains both, held
  equal to the engine's as before. The UID is not shown by the API.
- **The fence's timer.** Each deadline is a generation; a report taken
  makes a new one and a new timer, under the run's lock. The callback cuts
  the fence only when its generation is the run's, under the same lock.

## Consequences

- A late or repeated report never moves a stored machine back, and the
  agent is never told to stop for one.
- An owner sees why a request was refused, also when no machine was
  named.
- The run never makes schedulable a Node it did not cordon. The cost: a
  node cordoned by an agent of an earlier release, taken over by this
  one, stays cordoned until the owner uncordons it.
- One store migration (two columns of `upgrade_requests`), three fields of
  the link, one optional read-only field of the API. A hub of an earlier
  release ignores the new link fields and takes reports in the order they
  come, except a report naming a machine `nodeReplaced` or `cordonKept`:
  its closed list of machine reasons refuses it, the agent calls the run
  off and the request ends `agentLost`. Hence the hub is updated first.
