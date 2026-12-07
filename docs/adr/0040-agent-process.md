# 0040. The agent as a process: identity in its Secret, one pod by its Lease, full snapshots every period

Date: 2026-11-23

Status: accepted. Refines [ADR-0017](0017-agent-link.md),
[ADR-0026](0026-attach-with-the-owners-tools.md),
[ADR-0033](0033-agent-link-protocol.md) and
[ADR-0038](0038-enrolment-and-sessions.md).

## Context

The agent's parts existed as libraries: the reads of the cluster, the
allow-list, the chunks of a snapshot, the agent's end of the link. The
command that puts them together did not, and the manifest gave the agent a
memory volume for its key, which a new pod loses together with a join
token that is spent.

The agent runs in other people's clusters with a Talos certificate of the
role `os:admin`. What it does with it is held by its code alone
([ADR-0012](0012-agent-holds-os-admin.md)).

Facts that bear on it (2026-11-23):

- The hub's link has four calls: enrol, renew, `Hello`, a chunk of a
  snapshot. Deltas and heartbeats are not built. The hub keeps a session
  for its stream while it heard of it within 90 seconds
  ([ADR-0038](0038-enrolment-and-sessions.md)).
- The leader election of `k8s.io/client-go` v0.37.2
  (`tools/leaderelection`, read in the module's source at that version)
  holds a Lease with a get and an update, and asks to create one that is
  missing. Importing it links the informers and listers of every resource
  into the binary: 143 packages more than the agent has without it,
  measured with `go list -deps`, and the module
  `github.com/pmezard/go-difflib`, which the agent does not link today,
  at a commit of 2018. Its Lease
  carries the duration in whole seconds.
- A Lease that names a holder is read by `kubectl` and by attach, which
  looks at the holder's name.

## Decision

- **`cmd/minosd-agent` takes what the manifest passes** and two settings
  of the owner (the period, the log level). It listens on nothing: no
  health endpoint, because the manifest allows no connection into the pod
  and has no probe. Its state is in its log.
- **The identity lives in the Secret `minosd-agent-link`**, key and
  certificate in one update, and in memory. The memory volume and
  `--state-dir` go: a second copy of the key in a file adds a place to
  read it and a way for the two to disagree, and the pod now has no volume
  it can write. A Secret that holds anything but an identity is neither
  used nor written over; only the agent's own certificate past its dates
  (of the pinned CA, for this cluster and the key beside it) counts as
  ended and is enrolled over. Before a join token is spent or a renewal
  asked for, the agent asks for a dry run of the update. An enrolment is
  carried to its end apart from the pod's work once its request is sent
  (the call for 30 seconds at most, the write for 20), so that a pod told
  to end while the hub's answer is on its way does not lose a token the
  hub has spent; the manifest gives the pod 90 seconds to end. A renewal's
  call ends with the pod, since a lost renewal costs nothing; a renewed
  certificate that arrived is written the same way.
- **One pod works at a time, by the Lease `minosd-agent`**, with a holder
  of our own on the record and the rules of client-go's election, and
  without that package. It can ask the API server to get and to update,
  and nothing else; a missing Lease is reported and never created. The
  package was weighed and not taken for what it links into a binary that
  holds `os:admin`. What two pods would do at once is fenced a second time
  by the hub's session. The one bounded exception: a pod that lost the
  Lease during an enrolment may still write the Secret, for up to 50
  seconds after its work was told to end. It writes only while the Secret
  holds what it last read there, never over another pod's identity, and a
  stopped agent reads the Secret again at every look and takes an identity
  that arrived late.
- **Full snapshots, every 60 seconds by default**, at position 0 of the
  agent's stream: no observation is numbered until deltas exist, and a
  snapshot at the position of the view it replaces is not a gap. The
  period is below the hub's session timeout, so the session stays with the
  agent that reports.
- **A final answer stops the reporting, not the process.** `revoked`,
  `unknown` and `certificate` are asked for once more on a fresh
  connection, because a connection made before a renewal still shows the
  certificate of before. The stopped agent reads nothing, says so, and
  enrols again when the owner puts another join token into its file; it
  sees that by the file's time and size, without reading it. The token is
  therefore sent more than once, always to the pinned hub: at every try of
  an enrolment that was not refused, and once by each new process that
  finds itself stopped. A token in the file that the hub still takes
  undoes a revocation; that is safe while tokens are single use.
- **Talos is reached only through the package that reads**, which its own
  test holds to reads; a test of the command refuses a Talos client, a
  Kubernetes client or a network client in any other package of the
  binary, and any package of the hub in it.

## Consequences

- A pod that is replaced keeps its identity and spends no token.
- A manifest written before this passes `--state-dir`, which the agent
  refuses: the manifest is written again.
- The Lease code is ours to keep right. Its rules are client-go's, and
  the tests hold it to them: one holder at a time, nothing written over,
  no time of another machine compared with ours, whole seconds.
- A restart waits for the Lease and for the session of the stream before
  it: the first report can take about two minutes.
- A pass reads machines one after another, up to 30 seconds each, and at
  most 256 of them, the hub's bound of a view. A period above 90 seconds
  leaves the session open to another stream between two passes; the
  agent's own snapshots are still taken in it while nobody else asked.
- A Lease written by someone else with a long duration keeps the agent out
  for five minutes at most.
- The hub's view is as old as the period. A cluster of 200 machines is
  read once a minute by default; the owner may lengthen the period to an
  hour.
- The agent has not run in a cluster. The stand test is the next step.

Later: 2026-11-23. The agent has run in a cluster: `make stand-e2e` puts
its image into two stands of two virtual machines each (one control
plane, one worker), one on Talos 1.13.12 and one on 1.14.5, and the hub's
API shows its first snapshot. Nothing beyond the
first snapshot was seen there.

Later: 2026-11-24. A holder that could not renew told its work to end up
to one retry period after the renew deadline: the deadline was looked at
only after a full pause, also when the last try had waited until the
deadline for an API server that did not answer. The pause is now cut at
the deadline and the deadline is looked at after every pause and every
try, so the work is told to end by the deadline, counted from the try of
the last renewal. With the times of the Lease (30, 20 and 4 seconds) two
pods did not work at once before either; the room left for the work to
return before another pod may take the Lease is now the full 10 seconds,
not 6.

Later: 2026-11-25. The link has a fifth call, `Leave`: the agent's goodbye
when it sees its own Deployment being deleted, which ends its session at
once. For it the Role `minosd-agent` also allows `get` on the Deployment
`minosd-agent`, by its name; still no create, no list, no delete
([ADR-0047](0047-agent-goodbye.md)).

Later: 2026-11-25. For a hub that says it takes numbered snapshots, each
read takes the next position of the stream instead of position 0, and is
declared a whole re-read; a snapshot read before a session is no longer
sent in it, also after Fenced ([ADR-0056](0056-numbered-snapshots.md)).

Later: 2026-11-25. The agent compares each machine against the owner's intent
on a redacted copy and reports a state per path; see
[ADR-0057](0057-cluster-intent.md).

Later (2026-12-06): a pod that gives up the agent's Lease without a goodbye hands its hub session over with a call of its own, `HandOver`, so the next pod is granted a session at once ([ADR-0112](0112-the-session-goes-with-the-lease.md)).

Later: 2026-12-07. "The stopped agent reads nothing" stays true: the one more thing the process reads, the API servers' addresses from Talos, is read only while the agent does not say it has stopped. An agent that stopped on the hub's final answer and is trying to enrol again with the token in its file says it is enrolling, and learns meanwhile; that read is the one resource, kept in the pod's memory. A pod that does not hold the Lease reads those addresses and nothing else; having never spoken to the hub, it cannot know that the agent was revoked, and stops reading when it takes the Lease and finds itself stopped. See [ADR-0119](0119-talos-without-cluster-dns.md).

Later: 2026-12-07. The agent runs as two pods: one works at a time by the Lease, as decided here, and the other stands by, learning only the API servers' addresses; when the holder ends, the next pod to ask takes the Lease. See [ADR-0120](0120-two-agent-pods.md).
