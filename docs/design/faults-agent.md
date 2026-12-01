# Faults under the agent, and the tests that hold them

The agent runs in someone else's cluster. Its Kubernetes API, its Talos
API and its clock fail there, and each failure must leave the cluster as
it was and the agent able to go on by itself. This page lists the classes
of failure the tests inject into the agent, what each test holds, and
which change of the code each test has been seen to catch.

Faults enter through the interfaces the agent already uses. There is no
failpoint in the agent's code and no switch in its binary.

## The kit

`internal/agent/faults` is test code. A test of that package fails when a
file of the product, whatever its build tags, imports it outside its tests.

| Part | What it does |
|---|---|
| `Cluster`, `Client` | client-go's fake clientset over one store shared by several clients (two pods on one Lease). Reactors fail requests by verb, resource and name, by class, for a number of requests or until cleared, and can let another pod write just before a request is answered. Every object has a resource version; an update that names one fails with 409 when the object changed, and one that names none is taken whatever the object holds, as the API server does for Secrets and Leases; a dry run is answered and not stored. Every request is recorded, failed or not |
| `Class` | 429 with a Retry-After of one second, 500, 503, 504, a client timeout, 409, 404, 403. Every error carries a canary text: the agent names the class of a failure and never quotes the API server, which can quote an object |
| `Talos` | An `observe.TalosReader` that answers from another one, except for the calls of a machine where a fault is set: an error (unreachable, permission denied), no answer until the caller's deadline, or a machine configuration cut short or with a byte damaged |
| `Clock` | A clock to pass where the agent takes a `Now`, set ahead or behind |

## Kubernetes API

The agent's requests to the Kubernetes API are reads and updates of three
objects by name: its Lease, its Secret for the hub, its digest key Secret.
It lists, watches, creates, patches and deletes nothing. Every test below
also fails when the agent makes any request other than a read or an update
of its own objects, by name, in its own namespace.

| Fault | Test | What it holds |
|---|---|---|
| 429, 500, 503, 504, client timeout on every read or every update of the Lease | `kube.TestTheHolderOutlastsTransientFaults` | The holder does not return and does not work; it reads the Lease once per retry period; it takes the Lease by itself when the fault ends |
| 500 or a client timeout on every request, or 409 on every update, of a holder that holds the Lease, the Lease naming it with a renewal time an hour ahead | `kube.TestALeaderThatCannotRenewStopsByTheDeadline` | The work stops by the renew deadline, by the holder's own clock; a time written into the Lease does not extend it |
| 409, 500, client timeout, 429 on the updates of whichever of two pods holds the Lease | `kube.TestTwoPodsNeverWorkAtOnce` | The other pod takes the Lease; at no moment do two pods work |
| Every class on the read or the update of the identity Secret | `kube.TestTheIdentitySecretUnderFaults` | Every failure is reported; no error quotes the API server; 403 is named; 404 says the Secret is missing; the Secret is left as it was |
| Another pod writes its identity between this pod's read and its update | `kube.TestAConflictNeverWritesOverAnotherIdentity` | The update conflicts, the Secret is read again, and the other pod's identity is not written over |
| 429, 500, 503, 504, client timeout on the read, the dry run or the write of the identity, the read or the write of the digest key, under the loop against the hub's own listener | `run.TestTheAgentOutlastsKubernetesFaults` | The loop stays; it tries no more often than its backoff allows; it says it does not report; it reports by itself when the fault ends, enrolled once. No log line or status holds the API server's message, the join token, the agent's key or the digest key |
| 403, 404 on the read of the identity Secret | `run.TestForbiddenAndMissingAreReportedNotHammered` | The agent says the identity cannot be used, the log names 403 or says to apply the manifest again, tries at its backoff's pace, and reports once repaired |
| 403 on the dry run of the identity's write; 409 on its first real write | `run.TestTheJoinTokenIsNotSpentForAnIdentityThatCannotBeKept` | No enrolment while the dry run fails, so the token is not spent; afterwards the one token enrols once, and the conflict is read again and written once |

The kit answers a watch with a stream that is closed before any event. No
test here uses it: the agent makes no watch, and the tests above fail if it
ever does.

## Talos API

| Fault | Test | What it holds |
|---|---|---|
| Each call of one machine of three: unreachable, permission denied, no answer | `observe.TestAFailingMachineIsNamedNotDropped` | A snapshot that holds the other machines whole and names the failed part of that machine with its class; every part of every machine is either in the snapshot or named as a problem; the error's text is not in it |
| Every call of every machine failing | `observe.TestAllMachinesFailing` | A snapshot of problems, one for every part of every machine, never one that reads as a quiet cluster |
| The member list failing or not answering | `observe.TestTheMemberListFailing` | Without named nodes, no snapshot; with them, the nodes are read and the failed list is named |
| The configuration of a control plane machine cut short, or with a byte damaged, at about eighty points | `observe.TestADamagedConfigurationLetsNoSecretOut` | No run of sixteen characters from the start, middle or end of a secret value is in the snapshot, in the form the YAML writes it or decoded (a private key as PEM text); the configuration is either read or named as a problem; both ends are reached |

## Clock

| Fault | Test | What it holds |
|---|---|---|
| The agent's clock ahead by 1, 3 and 30 hours | `run.TestAClockAheadByHoursDoesNotRenew` | No renewal; the agent goes on reporting |
| The agent's clock behind by 3 and 30 hours from its start | `run.TestAClockBehindByHoursFailsClosedAndSaysSo` | The hub's certificate is not yet valid by that clock, so it is not taken; the agent says to check the node's clock, tries at its backoff's pace, and reports once the clock is right |
| The agent's clock past a third of its certificate's life, and just before its end | `run.TestAClockPastTheRenewalRenews` | The agent renews: the certificate does not lapse without a try |
| A renewal is due and the dry run of its write fails | `run.TestARenewalThatCannotBeKeptIsNotAskedForInALoop` | The renewal is tried at the backoff's pace; the agent goes on reporting with the certificate it has |
| The agent's clock ahead by 60, 120 and 160 hours, more than a third of the certificate's life, so each renewed certificate is due on arrival | `run.TestAClockFarAheadDoesNotRenewAgainAndAgain` (the hub's listener, its clock still), `run.TestAClockFarAheadRenewsBeforeItsOwnEndAtABoundedPace` (a scripted link, ten days passing on both clocks) | The agent keeps reporting; it renews after half of what is left of each certificate by its own clock (one in 54, 24 and 4 hours), so no certificate ends by that clock before it is renewed; the log says to check the node's clock. A right clock is not held (`run.TestARightClockIsNotHeldOrWarned`); the hold never goes below the backoff's minimum (`run.TestSkewHold`) |

The kit's clock moves both readings of a Go time, the wall clock and the
monotonic one. A real clock that is set moves only the wall clock, and the
agent's intervals are measured on the monotonic one. So a clock behind is
set before a run, never in the middle of one.

## Changes each test was seen to catch

Each change was made in the code, the named test run and seen to fail, and
the change undone.

| Change | Test that failed |
|---|---|
| A file of the product imports the kit | `faults.TestNoProductCodeImportsTheKit` |
| The Lease holder counts its deadline from the Lease's duration | `kube.TestALeaderThatCannotRenewStopsByTheDeadline` |
| A save of the identity names no resource version | `kube.TestAConflictNeverWritesOverAnotherIdentity` |
| The loop tries again after a fixed 30 ms | `run.TestForbiddenAndMissingAreReportedNotHammered` |
| Every redacted field that holds a private key is sent whole in clear | `observe.TestADamagedConfigurationLetsNoSecretOut` |
| The first 40 % of every redacted field is sent in clear; the last 40 % | `observe.TestADamagedConfigurationLetsNoSecretOut` |
| The Lease holder returns on a failed try | `kube.TestTheHolderOutlastsTransientFaults` |
| The Lease holder tries again without its retry period | `kube.TestTheHolderOutlastsTransientFaults` |
| The Lease holder works past its renew deadline | `kube.TestALeaderThatCannotRenewStopsByTheDeadline` |
| The Lease holder takes another holder's Lease at once | `kube.TestTwoPodsNeverWorkAtOnce` |
| An error of the identity Secret quotes the API server | `kube.TestTheIdentitySecretUnderFaults` |
| An error of the digest key Secret quotes the API server | `run.TestTheAgentOutlastsKubernetesFaults` |
| A save of the identity writes over another pod's | `kube.TestAConflictNeverWritesOverAnotherIdentity` |
| The loop reads its Secret again without backing off | `run.TestForbiddenAndMissingAreReportedNotHammered`, `run.TestTheAgentOutlastsKubernetesFaults` |
| The loop ends when its Secret cannot be read | `run.TestTheAgentOutlastsKubernetesFaults` |
| The loop enrols without the dry run | `run.TestTheJoinTokenIsNotSpentForAnIdentityThatCannotBeKept` |
| A renewal that could not be kept is asked for at every step | `run.TestARenewalThatCannotBeKeptIsNotAskedForInALoop` |
| A renewal is due at a three-hundredth of the certificate's life | `run.TestAClockAheadByHoursDoesNotRenew` |
| The loop never renews | `run.TestAClockPastTheRenewalRenews` |
| A renewal still due on arrival is not held | `run.TestAClockFarAheadDoesNotRenewAgainAndAgain`, `run.TestAClockFarAheadRenewsBeforeItsOwnEndAtABoundedPace` |
| The hold is a third of the certificate's life, whatever is left of it | `run.TestAClockFarAheadRenewsBeforeItsOwnEndAtABoundedPace` (stopped at hour 48 with the clock 120 hours ahead), `run.TestSkewHold` |
| The hold has no floor | `run.TestSkewHold` |
| Every renewal is held, also with a right clock | `run.TestARightClockIsNotHeldOrWarned` |
| The hub's certificate is checked by the real clock, not the agent's | `run.TestAClockBehindByHoursFailsClosedAndSaysSo` |
| A failed read of a machine is dropped without a problem | `observe.TestAFailingMachineIsNamedNotDropped`, `observe.TestAllMachinesFailing` |
| A failed member list is not named | `observe.TestTheMemberListFailing` |
| A field the redaction changed is sent in clear | `observe.TestADamagedConfigurationLetsNoSecretOut` |
| A denied read is not told from a failed one | `observe.TestAFailingMachineIsNamedNotDropped` |

## Limits

- When the write of a new identity fails after the hub has signed it, the
  join token is spent and the identity is not kept. The agent stops, says
  that the hub refused the token, and waits for the owner's next one. The
  dry run before an enrolment makes this rare; it is not made impossible.
- The command's own start (`cmd/minosd-agent`) needs a pod's service
  account and is not run under these faults; the tests put together the
  same parts as the command does.
- Without the member list, a machine named by its address is not known as
  a control plane machine and its etcd members are not read; the problem
  of the member list stands for that.
- An agent whose clock is ahead of the hub's by more than a third of its
  certificate's life (more than two days) renews more often than one with
  a right clock: at half of what is left of each certificate by its own
  clock. The nearer the skew comes to the whole life, the faster: one
  renewal in five minutes at ten minutes short of it, one a second (the
  floor) at two seconds short. The hold lives in the process: each start
  of the pod renews once more.
- A clock ahead by the certificate's whole life (seven days) or more makes
  each certificate ended on arrival by the agent's clock; the link client
  refuses it, and the agent stops until it is attached again. This was so
  before the hold, and the hold does not change it.
- The wall-clock end of the hold (a clock set forward during it) is not
  run by a test: the kit's clock moves the monotonic reading with the wall
  clock, so only the monotonic end is seen to work.
