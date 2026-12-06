# 0033. The agent link protocol: sessions fenced by epochs, streams with sequence numbers, snapshots that cannot go back

Date: 2026-11-22

Status: accepted. Decided, not built yet: the protocol exists as a checked
model, not as code. Refines [ADR-0017](0017-agent-link.md).

## Context

[ADR-0017](0017-agent-link.md) fixed the transport of the agent link: the
agent calls out, the hub answers, three kinds of calls. It did not say what
happens to the hub's view of a cluster when a connection breaks, a reply is
lost, the pod restarts, the hub loses its database, or two processes hold
the same agent certificate. The first written answer tied the numbering of
observations to the session, so a reconnect lost what was buffered.

The protocol was therefore written as a model before any code
([README-link-protocol.md](../design/README-link-protocol.md),
`link_protocol.tla`) and checked with TLC. Prior art it follows:

- the Kafka idempotent producer: a producer identity with sequence numbers,
  an epoch that fences an older instance, and separate answers for "you are
  fenced", "I do not know you" and "out of order";
- Kubernetes list and watch: when the server cannot continue from the
  client's position, the client lists again;
- fencing tokens: a write carries the number of the lease it was made
  under, and the store refuses an older number.

A review of the first model found two faults that it could not see,
because its network never handed a request to the hub twice and no holder
of the certificate ever lied:

- a snapshot chunk delivered a second time, after deltas had been
  committed on top of that snapshot, took the view back and let a delta be
  committed twice;
- a holder of the certificate that sent a snapshot with a lower position,
  or wrote on the stream of the legitimate agent, did the same on purpose,
  and the agent then dropped its own observations without a trace.

The same review showed rules that could be removed with every check still
green, and that "a detached binding is refused for good" was a sentence
and not a property.

## Decision

The protocol is the one stated in
[README-link-protocol.md](../design/README-link-protocol.md). In short:

- **Sessions and observations are numbered apart.** A session is an
  `epoch`, issued by the hub at `Hello`, monotonic per cluster and never
  started again by a detach or a re-attach. Observations belong to a
  `stream` that the agent process names at its start, and carry a `seq`
  within it. What was buffered under one epoch is sent with its own `seq`
  under the next.
- **A new stream starts with a snapshot.** The hub never accepts the first
  delta of a stream it holds no view of.
- **A session belongs to the stream of its `Hello`.** Requests of another
  stream are refused. The hub tells its stream and position only to a
  `Hello` that named that stream. The stream that holds a live session
  takes it over at once; another stream gets `Busy` until the session
  times out. Any request of the session keeps it alive.
- **Requests may arrive twice, late and out of order,** and the hub
  applies each at most once: a delta is committed only as the next one of
  the committed stream; a repeated one is answered `Duplicate`; one ahead
  of the position is answered `Resend` with the position, not with a
  demand for a snapshot.
- **Snapshots cannot go back.** A snapshot below the highest position the
  history holds for its stream is refused, also for a stream the view has
  left. Every chunk of the snapshot published last is acknowledged again
  without opening an assembly.
- **A second payload for a committed `seq` is a `Violation`:** the hub
  closes the session, raises an alert and takes nothing but a snapshot.
  The agent starts a new stream; it does not stop for good.
- **The agent holds every position the hub tells it against the highest
  one it ever sent.** Every reply that can carry the position does,
  `Alive` included. A higher one means that someone else wrote on the
  agent's stream: it raises an alert and starts a new stream.
- **Every break in the history is marked,** with its reason: no previous
  view, a new stream, a buffer overflow, a lost position, a key change, a
  violation.
- **Detach is final.** A detached binding gets nothing but a refusal, also
  after a hub crash: every write of the attachment, of the epoch and of a
  commit is durable.
- **Fifteen safety and four liveness properties** state the guarantees.
  Each has at least one deliberately broken variant of the model that TLC
  must fail, and so has every rule of the protocol that the model can turn
  red. The rules it cannot are listed, and the implementation tests each
  of those alone.

## Consequences

- The hub keeps per cluster: the active epoch, the stream of the session,
  the committed stream with its position and key generation, the snapshot
  published last, a window of the last committed (seq, hash) pairs, and
  the history with its markers.
- **A pod restart waits for the session timeout** before its new stream
  gets a session. Binding a session to its transport connection would
  remove the wait; it is left for later.
- **Two holders of one certificate remain a stated limit.** The hub cannot
  tell which is the legitimate one. What holds whatever a second holder
  does: one session writes at a time, nothing is committed twice, it
  cannot write on a stream it was not given, and what it writes beyond the
  agent's own position is detected by the agent. What does not hold: a
  holder that connects first and keeps its session alive shuts the agent
  out until the owner detaches the binding, and one that knows the agent's
  stream can replace observations the agent had sent and not yet seen
  acknowledged. The model shows the first as a configuration that is
  expected to fail.
- **A view can return to the digests of an older key generation at the
  same position**, by a snapshot that arrives late or is sent on purpose.
  Nothing is compared across generations and the change is marked, so no
  guarantee is touched; a key generation that the hub could order would
  close it. Shown the same way.
- **A database restored from an older backup revives a detached binding.**
  The model has no such action; the documentation says so. What ends such
  a binding is the expiry of its certificate and removing the agent in the
  cluster.
- The store must make every commit durable before it is acknowledged. The
  model only shows what breaks otherwise (six properties fail); the
  setting of the database is proven by a fault-injection test that drops
  unsynced writes, a detach included.
- The implementation names its transitions as the model does, and a
  state-machine test drives both and compares them after each step.
- Model checking is a dependency of the build, not of the product: TLC and
  a Java image, pinned ([dependencies.md](../dependencies.md)).

## What was weighed

- **Require an ordered session that never duplicates of the transport.**
  Refused: unary calls give no such thing, and a retry in a proxy would
  break it silently.
- **Leave the lying holder of the certificate as a limit only.** Refused:
  "committed at most once" is promised in every execution, and the rules
  that keep it are cheap.
- **The agent stops for good on a `Violation`.** Refused: the promise that
  the current state can always be rebuilt by a snapshot would end with it.
- **Guard only the committed stream against a snapshot that goes back.**
  Found insufficient by the model: a holder that knows a stream the view
  has left can return to it at a lower position and have a delta committed
  a second time. The rule covers every stream the history holds.
- **A buffer that survives a pod restart.** Refused earlier and unchanged:
  it would add storage to what attach creates in a cluster.

Later (2026-11-22): three statements above changed after the hub's
retention of the history and the order of replies were held against the
model.

- **Snapshots cannot go back, whatever retention deleted.** The rule no
  longer reads the history. For every stream of the current binding the
  hub keeps a mark, the highest position ever committed for it, in a
  record of its own that retention never touches and that goes only with
  the record of the binding. A snapshot below the mark of its stream is
  refused, and the refusal always tells the mark. Read from a history that
  retention trims, the rule let a holder of the certificate return to a
  stream the view had left and have a delta committed a second time.
- **Replies may arrive in any order,** not only requests. The agent
  ignores a `Resend` at or below a position the hub has already
  acknowledged on the stream, so a `Resend` never costs a snapshot. A
  `NeedSnapshot` that arrives late can cost one more snapshot; that is a
  stated limit.
- **A refusal changes nothing** is a property of its own, the sixteenth
  safety property: `Busy`, `Fenced`, `Unknown` and `Revoked` neither end a
  session nor keep one alive.

Durability covers every transaction of the hub, the stream of the session
and the flag set by a `Violation` included. Without durable commits seven
properties fail, not six: "committed at most once" is now held against
everything ever committed, and a commit that a crash undoes is committed
again. Still left as limits: a holder
of the certificate that has the agent's stream can replace the view by a
snapshot at the view's own position without a marker; and several hub
processes on one database are not modelled, because the session timer is
in the memory of one process, so a highly available installation needs a
design of its own before it is offered.

Later (2026-11-23): the SQLite store now syncs every commit
(`synchronous=FULL` on every connection, [ADR-0020](0020-storage.md)), and
a test reads the setting back. The fault-injection test that drops
unsynced writes, named above as the proof, is not written yet: until it
is, the durability of a commit rests on SQLite's documented behaviour of
that setting and not on a test of ours.

Later (2026-11-23): `Hello` (H1) and the attach's side of H5 are built in
the hub; reports and heartbeats are not. Where the epoch and the session
timer live, and which of the model's traces are tests of the hub, is in
[ADR-0038](0038-enrolment-and-sessions.md).

Later (2026-11-23): `SnapshotChunk` (H2) is built in the hub and in the
agent's client; deltas and heartbeats are not. Where the hub's code keeps
the snapshot being assembled, and the three places where it is stricter
or plainer than the model, is in
[ADR-0039](0039-snapshot-commits.md).

Later (2026-11-25): the status line above was written before the code.
The protocol is built as far as the first release uses it: `Enrol`,
`Renew`, `Hello`, `SnapshotChunk` and `Leave`, in the hub and in the
agent ([ADR-0038](0038-enrolment-and-sessions.md),
[ADR-0039](0039-snapshot-commits.md), [ADR-0040](0040-agent-process.md),
[ADR-0047](0047-agent-goodbye.md)). Deltas and heartbeats are not built.

Later (2026-11-25): the agent numbers its whole snapshots for a hub that
says so in `Session`, with a new declared reason, a whole re-read, which
writes no gap marker ([ADR-0056](0056-numbered-snapshots.md)).

Later (2026-12-06): a pod that gives up the agent's Lease without a goodbye hands its hub session over with a call of its own, `HandOver`, so the next pod is granted a session at once ([ADR-0112](0112-the-session-goes-with-the-lease.md)).
