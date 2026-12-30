# The agent link: the protocol, its model and how the model is checked

The agent in a cluster reports observations to the hub: a snapshot, then
deltas. The code sends snapshots only: deltas and heartbeats are in the
model and not built ("From properties to tests" says what is). This page
states the protocol. `link_protocol.tla` is the same protocol as a model
in TLA+. TLC, the TLA+ model
checker, explores every behaviour of the model within stated bounds and
checks the properties below.

The model is not the implementation. It says which transitions exist and
what must hold between them; the tests of the real code are tied to it by
the transition names in the last sections, and by the properties in
"From properties to tests".

## Files

| File | What it is |
|---|---|
| `link_protocol.tla` | The specification: the agent, the hub, the owner, the network, the faults, a holder of the key that lies, the properties |
| `MClink_protocol.tla` | What the model checker needs on top of it |
| `MClink_protocol.<name>.cfg` | One configuration each: the bounds and what is checked within them |
| `link-protocol-configs.tsv` | The configurations `make model-check` runs, and the TLC exit status each must give |
| `link-protocol-mutants/` | Deliberately broken variants of the specification, as patches or changed constants, and `mutants.tsv`: the configuration and the one property each is checked against, the exit status TLC must give, and the properties and rules it covers |
| `link-protocol-check.sh` | Runs TLC in a container; called by the two make targets |
| `link-protocol-check-test.sh` | Proves that the check script and the jar target can fail, with a stub in place of Docker; called by `make model-check-selftest` |
| `link-protocol.mk` | The make targets and the pinned tools; included by the `Makefile` |

A TLA+ module name cannot contain a hyphen, so the modules are named
`link_protocol` and `MClink_protocol`.

## How to run

```sh
make model-check           # the model: every configuration must end as its table says
make model-check-mutants   # the broken variants: every one must end as its row names
make model-check-selftest  # the check script itself: every case breaks one thing and requires a refusal
```

The first two need Docker, curl, awk and `sha256sum` or `shasum`; the
second also needs `patch`; the third needs neither Docker nor TLC. Nothing
else is installed: TLC v1.7.4 (`tla2tools.jar`) is downloaded into
`.tools/` and held against the sha256 pinned in `link-protocol.mk` on
every run, a cached copy included, and a file that does not match is
deleted. It runs on a Java 21 runtime in a container pinned by digest,
named `minosd-tlc-<run>-…` and started without a network. The versions are
recorded in [dependencies.md](../dependencies.md).

| Variable | Default | Meaning |
|---|---|---|
| `TLC_HEAP` | `3g` | Java heap of one run |
| `TLC_WORKERS` | `auto` | TLC worker threads of one run |
| `TLC_JOBS` | `1` | Runs at a time |
| `TLC_TMPFS` | not set | Keep TLC's state files in memory, in a tmpfs of this size; by default they go to `tmp/_tla/` and are deleted after each run |

The output of every run is kept in `tmp/_tla/<name>/tlc.out`. A run that
does not end as expected prints that whole output, with the counter-example
as a sequence of states. A broken variant must fail with the exit status
of its row and, for a violated invariant or action property, TLC must
name the property of its row; for a false assumption it must say one is
false. One row (`N1-no-duplicates`) must pass: it shows that a guard is
not needed without that fault.

The check refuses to pass on nothing. A table that is missing, empty or
without its final newline, a row of the wrong shape, no run at all, a
configuration file that no row of the table lists, a configuration with
no `INVARIANTS` line (or, when its specification has fairness, no
`PROPERTIES` line), a property or a rule that no broken variant covers
(the list `REQUIRED` in the script), a patch that no row uses, a patch
that does not apply or changes nothing, and a variant that fails for
another reason than its row names: each fails the target.

None of the three is part of `make check`. Measured on 2026-11-22 in one
run of all three on a 27-core machine, three runs at a time with eight
workers each and the state files on disk (`TLC_JOBS=3 TLC_WORKERS=8
TLC_HEAP=10g`): `make model-check` took about 59 minutes, most of it
`safety` and `safety-adversary`, `make model-check-mutants` about 10
minutes and `make model-check-selftest` under a minute; 69 minutes in
all. CI runs them in a workflow of their own
(`.github/workflows/model-check.yml`): the self-test and the variants
whenever the model or its tools change; on a hosted runner the full `make
model-check` only when the workflow is started by hand, because there it
does not fit the job's time limit. A change of the model is merged after a
full run on a large machine. While the repository variable
`MINOSD_HEAVY_RUNNER` is `button`, both jobs of a run from a branch of this
repository, the full check included, go to a self-hosted runner with the
label `minosd-heavy` on such a machine, one after the other, three TLC
runs at a time; pull requests from forks never do.

TLC exit statuses: 0 no error found, 10 an assumption is false, 12 a safety
property is violated, 13 a liveness property is violated; anything else is
an error in the specification or in the run.

## The protocol

### Stance

- **Direction.** The agent dials out. Every message is an agent request
  and a hub reply. The hub never commands; a reply may only ask for a
  snapshot. One stated exception, in the code and not in the model: an
  agent in the manage mode, which the owner sets in the cluster, asks for
  apply requests, and a reply may give it one or ask it to stop the one it
  runs ("Apply requests", below), give it an agent update: change the
  image of its own container ("Agent updates", below), or give it an
  upgrade request, the resume of one it paused, or ask it to stop the one
  it runs ("Upgrade requests", below). One call of that agent, `ApplyWait`, is
  answered late on purpose: the hub holds it a few seconds and answers it
  with a word that the cluster's requests changed, so that the agent asks
  now; the word carries nothing and asks for nothing the agent would not
  ask at its next poll.
- **Delivery.** At least once. The network may lose a request or a reply,
  deliver requests late and out of order, and hand the same request to the
  hub more than once (**N1**). The hub applies requests idempotently.
- **Replies arrive in any order.** The reply to a request may reach the
  agent after the replies to requests that the hub handled later. A reply
  counts only for the stream and the connection of its request: the agent
  drops a reply to a request of a stream it has given up or of a
  connection it has left.
- **The source of truth for the current state is the cluster.** The hub's
  view is a cache that a snapshot can always rebuild.
- **Two promises, kept apart.** State: the current state is always
  recoverable by a snapshot. History: the history of changes is best
  effort, and every break in it is marked.

### Identifiers

| Name | Issued by | Scope | Meaning |
|---|---|---|---|
| `binding` | hub, random, on each attach | one attach of one cluster | Which trust relation is current; carried in the agent certificate |
| `epoch` | hub, at `Hello` | one session | Which session may write. Monotonic per cluster; a detach or a re-attach does not start it again |
| `stream` | agent, random, at process start or when it gives a stream up | one run of sequence numbers | Which sequence the numbers belong to |
| `seq` | agent, 1, 2, 3 … within a stream | one stream | Order and deduplication of observations; independent of sessions |
| `snap` | agent, random, per snapshot | one snapshot | Which chunks belong together |
| `asOf` | agent | one snapshot | The `seq` a snapshot reflects |
| `keyGen` | agent, with the digest key | the cluster's digest key | Which key produced a digest. A key generation is never used again: a new key gets a value that no earlier key of the cluster had |

Observations buffered in one epoch are sent with their own `seq` in the
next. A new stream always starts with a snapshot.

### Requests and replies

Every request carries the `binding` (from the certificate), the `stream`
and, except `Hello`, the `epoch`. `Delta` and `Heartbeat` are the model's
and not built. In the code a `Session` always resumes with a snapshot and
tells no position, and `Hello` carries, besides the agent's version, the
agent's mode and the capabilities it has (the paragraphs below name
them). The table leaves out the calls that carry the agent's
certificate rather than observations: `Enrol` (a join token for a first
certificate), `EnrolMachines` and `Pickup` (the first certificate of an
agent that Talos runs, below) and `Renew`. A malformed request of any call is refused
`request`, and any call may be answered `unavailable` when the hub cannot
read its record.

`Renew` keeps the agent's binding and gives it a certificate of seven days
for a new key. An agent of today's form renews after a third of its
certificate's life, with a new key at every try, and the hub signs any key
for it and records none. An agent that Talos runs is held to the rule of
its keys: the hub records, for its binding, the current key K, from the
first renewal on the previous key P, and the certificate it issued last.
The agent makes its next key N, writes it and its request to its directory
and syncs them before the first send, and sends that same request until it
is answered; it renews a day after its certificate began, less up to two
hours chosen by the certificate's serial number. The hub decides and writes
in one transaction:

| Presented under | Asking for | The hub |
|---|---|---|
| K | a key the binding never had | signs it; P := K, K := N |
| P | K | answers the certificate it issued last again; nothing changes (the first answer was lost) |
| P | any other key | revokes the binding, writes why to the audit log, answers `revoked`: two processes hold the agent's identity |
| neither K nor P, with a certificate of its CA for the binding newer than the recorded one | a key the binding never had | takes the presented key as K and signs as in the first row (its store was restored from an older copy) |
| neither, with an older certificate or one of the same second | any | revokes, as in the third row: a renewal under a key replaced twice since means two holders |
| K | K or P | refuses `request`; nothing changes |
| neither, with a newer certificate (the fourth row) | the presented key, K or P | refuses `request`; nothing changes |

A renewal that would begin before the recorded certificate (the hub's clock
was set back) signs nothing and is answered `unavailable`.

Every other call of an agent that Talos runs is served under K, P, or a
certificate of the hub's CA for the binding newer than the recorded one.
Any other key was replaced twice since: a copy of the agent's directory, or
a connection left open past two renewals. The call is refused `certificate`
and the binding stays; the owner reads it in the audit log once per key,
however many calls come under it. After a renewal the agent dials its calls
on new connections, and asks once more on a fresh one when refused. Refused
again, it reads its directory: a newer identity there (another process of
the same directory renewed) is taken and nothing is sent; otherwise it makes
one renewal under the key it holds, which revokes the binding when that key
was replaced twice, and then stops.

An agent that Talos runs gets its first certificate without a join token
in the cluster. It makes its key, keeps the key and its request in its
directory, synced, and writes the request alone to `link-request.pem`.
The owner's `minosctl` reads each control plane's request with the
owner's talosconfig, takes a file of exactly one certificate request in
the cluster's form and nothing else, and sends them all in
`EnrolMachines`, with a join token it holds in memory, over a connection
without a certificate. In one transaction the hub spends the token,
revokes the cluster's other unused tokens and unfetched attach links,
makes one binding for each request, signs its certificate under the name
it writes itself, and keeps it as the binding's last certificate. It
revokes no binding. The call is refused whole, the token not spent and
nothing changed, for a request not in the cluster's form, a key twice,
more than 16 agents in the cluster (`size`, counting bindings never
collected), or a key that is the first, the current or the previous key
of any binding of the cluster, live or revoked: the hub keeps those three
of each binding and no other. A refused request is named by its place in
the call, counted from 1, in the header `Minosd-Link-Refused-Request`.
The exception is the current key of a live binding that never renewed
and whose certificate is inside its dates: that binding is the answer
again, marked bound before, so an attach cut after the hub's commit runs
again. A cluster with a live agent of today's form refuses
the call (`form`); a cluster that ever had an agent that Talos runs
refuses `Enrol` (`join`, the word today's agents know), and the token is
not spent.

The agent then sends `Pickup`, also without a certificate: its request
and an ECDSA signature by the request's key over the SHA-256 of
`minosd link pickup v1`, a zero byte, the connection's TLS exporter with
the label `EXPORTER-Channel-Binding` and no context (the channel binding
`tls-exporter` of RFC 9266, 32 bytes), and the SHA-256 of the request.
The hub checks the signature before it reads anything, and answers
`unknown` alike for a signature that fails and for a key for which
nothing waits, `revoked` for a key whose binding was revoked. It answers
the certificate kept while the binding is active, has never renewed, and
the certificate is inside its dates; it signs and writes nothing, so a
`Pickup` sent again gets the same certificate. From the first renewal on,
the rule of the keys above holds. Both calls are bounded for each source
address (an IPv4 address or an IPv6 /64: 32 at once, then two a second)
and for all sources together (200 at once, then 100 a second), held once
the body is decoded and before a request in it is parsed, and answered
`overload` past that. A hub older than these calls answers them
`certificate`.

A copy of an agent's directory that renews ends both within a day: at the
second one's renewal, or, when the copy renewed twice first, at the
original's renewal after its call is refused. A copy that does not renew is
refused after the original's second renewal, within about two days. The
price: whoever holds an old copy that is still within its dates cannot use
the binding, but can end it by renewing under it.

| Request | Fields | Replies |
|---|---|---|
| `Hello` | stream, keyGen, the buffered range [lo, hi]; in the code also the agent's version | `Session(epoch, resume: Deltas or Snapshot, and, only to the committed stream, its position)`, `Busy`, `Unknown`, `Revoked` |
| `SnapshotChunk` | epoch, stream, snap, asOf, keyGen, i of n, the declared reason | `ChunkAck(i)`, `NeedSnapshot(Stale, always with the mark of the chunk's own stream; or ChunkOrder)`, `Fenced`, `Unknown`, `Revoked` |
| `Delta` | epoch, stream, seq, keyGen, payload hash | `Ack(seq, position)`, `Duplicate(seq, whether the window still holds it, position)`, `Resend(from)`, `NeedSnapshot(UnknownStream, KeyChanged, Violation)`, `Violation`, `Fenced`, `Unknown`, `Revoked` |
| `Heartbeat` | epoch, stream | `Alive(position, for the committed stream)`, `Fenced`, `Unknown`, `Revoked` |
| `Leave` | epoch, stream | `Left`, `Fenced`, `Unknown`, `Revoked` |
| `HandOver` | epoch, stream, the upgrade request it hands over or none | `HandedOver`, `Fenced`, `Unknown`, `Revoked` |
| `Intent` | epoch, stream | `Intent(text, version, digest)`, `None`, `Fenced`, `Unknown`, `Revoked` |
| `IntentReport` | epoch, stream, machine, intent version and digest, Talos version, a state per path | `Taken`, `Changed`, `Fenced`, `Unknown`, `Revoked`, `report` |
| `ApplyPoll` | epoch, stream, whether it takes a takeover | `Offer(request, intent version and digest)`, `Chosen(request, intent version and digest, machines)`, `Update(update, image, bundle)`, `Upgrade(request)`, `UpgradeResume(request, next, pods picked)`, `UpgradeHeldPicks(request, machine and pod of each)`, `None`, `Fenced`, `Unknown`, `Revoked` |
| `ApplyProgress` | epoch, stream, request, running or ended, a state and a reason per machine, or why the run reached no machine | `Taken(stop)`, `Unknown request`, `Fenced`, `Unknown`, `Revoked`, `report` |
| `ApplyWait` | epoch, stream, the mark of the last answer | `Word(mark)`, `Quiet(mark)`, `Fenced`, `Unknown`, `Revoked`, `request` |
| `AgentUpdateReport` | epoch, stream, update, a refusal word or none | `Taken`, `Unknown update`, `Fenced`, `Unknown`, `Revoked`, `request`, `report` |
| `UpgradeProgress` | epoch, stream, request, revision, phase, a step per machine, the next step, the manifests sync, why paused, a reason or a refusal word | `Taken(pauses, stop)`, `Unknown request`, `Fenced`, `Unknown`, `Revoked`, `request`, `report` |
| `ReadFailed` | epoch, stream, a reason word (`talosUnreachable`, `noMachinesListed`, `noDigestKey`, `readFailed`, `noAPIServerAddresses`) | `Noted`, `Fenced`, `Unknown`, `Revoked`, `request` |

What the replies mean:

- `Unknown`: the hub knows no such binding: its database was lost, the
  cluster was detached on the hub's side (which deletes its record and
  bindings), or the attach never existed. The owner attaches again.
- `Revoked`: the binding was detached (in the model) or, in the code,
  replaced by a new enrolment of its cluster. Final.
- `Fenced`: the request is not of the active session: another epoch is
  active, or the session belongs to another stream. Stop and say `Hello`.
- `Busy`: a live session belongs to another stream. A claimant may not
  take it.
- `NeedSnapshot`: the hub cannot continue from here. Send a snapshot.
- `Resend(from)`: the delta is ahead of the committed position; go on
  from `from`.
- `Violation`: the same `seq` came with another payload.
- `Ack` means **durably committed**.

`Unknown`, `Revoked`, `Fenced` and `Busy` are refusals. A refused request
changes nothing in the hub: not its record, and not the session timer. It
neither ends a session nor keeps one alive (S16).

### The hub

Each transition runs in one database transaction. A request is held
against the rules in the order given, and the first that applies answers.
A rule is named by its transition and its number: H2.3 is rule 3 of H2.
The broken variants and the script name the rules that way.

**What the hub keeps outside retention.** The history (the committed
deltas and the gap markers) may be trimmed: retention deletes the oldest
part of it, of any stream, at any time. One thing is not history and is
never trimmed: for every stream of the current binding, the **mark**, the
highest position ever committed for that stream, by a snapshot or by a
delta. It is a record of its own, one small row per stream. The marks of
a binding live as long as the hub's record of that binding and go only
with it. The rule against snapshots that go back (H2.4) reads the mark,
never the history.

**H0, for every request.** A binding that is not the active binding of
its cluster gets `Revoked` if the hub remembers detaching it, `Unknown`
otherwise, before anything else. In the code the hub remembers only a
binding a new enrolment replaced; a detach on the hub's side deletes the
record, so its binding gets `Unknown`.

**H1 Hello**

1. H0.
2. A live session of another stream answers `Busy`. Nothing changes: the
   session is not ended, and its timer is not refreshed.
3. The stream that holds the session takes it over at once: its `Hello`
   does not wait for the timeout.
4. The epoch goes up by one, and the session now belongs to the stream of
   this `Hello`.
5. An assembly of an older epoch is dropped.
6. The reply says `Deltas` when the stream is the committed one, nothing
   is in dispute (H3.3), the key generation is that of the view and the
   committed position lies in [lo - 1, hi]; otherwise `Snapshot`. Only a
   `Hello` of the committed stream is told that stream's position. A
   `Hello` of another stream learns nothing about the hub's stream,
   position or key generation. In the code every `Session` also says that
   the hub takes numbered snapshots (below, "Numbered snapshots").

**The agent's version (in the code; not in the model).** A `Hello` may
say the version of the agent's program, in the form Talos prints its own
version (`v0.2.0`, `v0.2.0-3-gabc1234`) and nothing else. A version in
another form is taken as none: the `Hello` is granted as it would be
without it, and nothing of the version is kept or logged, so that a field
that is only shown never costs the observation. The process that granted
the session shows that version, or none when the `Hello` said none, with
every snapshot the session publishes. It is what the API calls the
agent's version. No rule of the model changes.

The version is held in the memory of the process that granted the
session. A hub that started again takes the session's chunks from its
store without a `Hello` and does not know what that `Hello` said: the
version shown is the one shown before the restart. So it can be absent
when the session was granted by a hub that did not know the field, and
absent or stale when the hub restarted between the `Hello` and the
session's first published snapshot, until the agent's next `Hello` (a pod
restart, a new Lease term, a new stream or a Fenced answer), which may be
days away. Keeping the said version with the session's row in the store
would close this; it is not built.

**H2 SnapshotChunk**

0. H0.
1. Another epoch than the active one: `Fenced`.
2. Another stream than the session's: `Fenced`.
3. A chunk of the snapshot published last: `ChunkAck`, and no assembly is
   opened. The code also answers so a chunk of a snapshot that the
   session published, or acknowledged as the one published last, before
   the last, among the last eight: a copy that came late. The model has no such rule, because what a snapshot
   contains is abstract there. It matters only for an agent that numbers
   nothing: a late copy of a numbered snapshot older than the view is
   below the mark (rule 4).
4. An `asOf` below the mark of the chunk's stream: `NeedSnapshot(Stale)`
   with that mark. This covers the committed stream and every stream the
   view has left, whatever retention has done to the history. The reply
   always tells the mark: the sender named the stream, so nothing is
   disclosed to it.
5. The first chunk opens an assembly and replaces the one there was. The
   other chunks are taken only in order and only for the snapshot being
   assembled, and only with the chunk count `n` that the assembly was
   opened with; anything else is `NeedSnapshot(ChunkOrder)`.
6. The last chunk publishes: the view becomes the snapshot, the committed
   position becomes (stream, asOf), the mark of the stream is raised to
   it, the dedup window is emptied.
7. Publication writes a gap marker unless the snapshot is of the same
   stream, key generation and position as the view it replaces. The
   marker names both ends and one reason: `NoPreviousView` (the first
   attach and the first snapshot after a database loss cannot be told
   apart), `Violation`, `NewStream`, `KeyChanged` (also at the same
   position), or what the agent declared for a jump within its stream:
   `Overflow` or `OutOfOrder`. A jump declared a whole re-read writes no
   marker (below, "Numbered snapshots"); a jump that declares no reason is
   refused.
8. The objects of the old view are held against the snapshot only when
   both carry digests of one key generation. Across generations the
   result is "unknown", never "different".

**System components (in the code; content only, not in the model).** A
hub whose `Session` says `components` takes objects and problems of the
kinds `talos/static-pod`, `talos/kubelet-status`, `talos/etcd-status`,
`kube/deployment` and `kube/daemonset`; the last two belong to the cluster
and carry no machine. An agent sends them only to such a hub, because a
hub without the flag refuses a chunk with a kind it does not know. This is
what a chunk carries, not how the protocol moves: no rule of the model
changes ([ADR-0063](../adr/0063-system-components.md)).

**Numbered snapshots (in the code; the model's own numbering).** The
agent sends whole snapshots and no deltas yet. For a hub whose `Session`
says that it takes numbered snapshots, the agent gives each whole read of
the cluster the next `seq` of its stream as its `asOf`, and declares it
`ReRead` (`DECLARED_REASON_RE_READ`): a whole re-read. Its `Hello` tells
the buffer as empty above the highest position sent, [hi + 1, hi]. The
model numbers its snapshots the same way (a snapshot's `asOf` is the
position of the stream when it was collected), so H2.4 and S13 carry the
order: a late copy of a snapshot older than the view is below the mark of
its stream and is `Stale`, whether it was never published, the hub process
started again since, or any number of publications came after it. A late
copy that arrives before any later read was published is published, and
the next read overtakes it: the view moves forward, never back. `ReRead` is one
more value of what the agent declares for a jump; it is not a new rule.

The one deviation from the model: **a whole re-read writes no gap
marker.** The model writes one for every jump within a stream (H2.7, S5).
With whole snapshots nothing lies between `n` and `n + 1`, or between `n`
and a later read when one in between was never published, that could be
missing; a marker would say only "a minute passed", once a minute per
cluster, in a table that retention does not trim. Every other break keeps
its marker: the first view, a new stream, a key change (also within a
re-read).

The agent numbers only when its session says so: a hub that does not say
so refuses `ReRead` for its form, and would refuse an undeclared jump. An
agent of an older version numbers nothing and is served as before (H2.3
and its memory of eight). A snapshot read before a session is not sent in
it: when a session is granted the agent reads the cluster anew (A9).

**H3 Delta**

0. H0.
1. Another epoch than the active one: `Fenced`.
2. Another stream than the session's: `Fenced`.
3. After a `Violation`, until a snapshot is published:
   `NeedSnapshot(Violation)`.
4. No view, or a view of another stream: `NeedSnapshot(UnknownStream)`.
5. Another key generation than the view's: `NeedSnapshot(KeyChanged)`.
6. `seq` at or below the committed position: `Duplicate` if the window
   holds that `seq` with the same hash, or no longer holds it;
   `Violation` if the window holds it with another hash. On a
   `Violation` the hub ends the epoch, so that the session is closed,
   raises an alert, and takes nothing but a snapshot (H3.3). It revokes
   nothing by itself.
7. `seq` is the next one: the delta is applied to the view, appended to
   the history with its hash, entered in the window, the mark of the
   stream is raised to it, and all of that is committed. Only then `Ack`.
8. `seq` is further ahead: `Resend(from = committed + 1)`.

**H4 Heartbeat**

0. H0.
1. Another epoch than the active one, or another stream than the
   session's: `Fenced`.
2. Any request of the session, a heartbeat or not, is heard by the
   session timer. A session is live until the hub has heard nothing of it
   for the session timeout. In the code, two calls are not heard:
   `ApplyWait`, which reads and writes nothing, and `Leave` and `HandOver`,
   which end the session instead.

**Leave, the agent's goodbye (in the code, not a transition of the
model).** An agent that is told to end and finds its own Deployment gone
or being deleted sends one `Leave` in its session, best effort, within two
seconds, never again. A restart, a rollout or a drain sends none.

0. H0.
1. Another epoch than the active one, or another stream than the
   session's, or a session of another binding: `Fenced`. Nothing changes
   (S16).
2. Otherwise the attachment is recorded as detached, in one transaction,
   and after the commit the session timer forgets the session and the
   assembly of the cluster, if any, is dropped: the session ends as it
   does when the timeout passes. The epoch, the binding, the marks and the
   view stay as they are. The same goodbye again is answered `Left` and
   announces nothing.
3. A later `Hello` of any stream is granted at once, with a new epoch
   (H1.4), as after a timeout, and records the attachment as connected
   again: a goodbye loses to a later `Hello` of the binding. The silence
   rule then reads the last report. An enrolment or a published snapshot
   records connected as well.
4. While the attachment is detached, and only then, a cluster with a
   binding that is not revoked gets an attach link. The rule is read again
   when the link is claimed and fetched, and when the join token of its fetch
   is spent: an agent that came back by its `Hello` is not replaced by them.

A known small window: a chunk of the same session that was already on its
way when the goodbye was taken still matches the store's session (H2.1,
H2.2) and is taken; the timer then hears of the session again, and a
published snapshot records the attachment as connected. The agent sends
its goodbye only after its loop has stopped, so only a chunk that was in
flight before that can do it.

The model is frozen and has no `Leave`. It needs none: a `Leave` that is
taken is the session timer firing early, which the model's timer may do at
any moment (it fires after two ticks with nothing heard, and a tick may
happen at any moment), and a refused `Leave` is a refusal, which changes
nothing (S16). What it writes, the attachment state the API shows, is
not a variable of the model: the model's attachment is the binding, and a
`Leave` revokes nothing and ends no epoch, unlike a detach on the hub's
side (H5.1, H5.2). No property is added. The tests are
`TestAGoodbyeOfTheActiveSessionEndsIt` and
`TestAGoodbyeOfAnotherSessionChangesNothing` (internal/link), and
`TestAGoodbyeOfTheAgentIsWhatTheAPIShows` (the API's conformance tests).

**HandOver, the session goes with the Lease (in the code, not a transition
of the model).** A pod that ends its term of the agent's Lease without a
goodbye the hub took (it is told to end and its Deployment stays, it lost
the Lease to another pod, or it could not renew it) sends one `HandOver`
in its session, best effort, within two seconds, never again, after its
loop has stopped and before it gives the Lease up. It is not a goodbye.

0. H0.
1. Another epoch than the active one, or another stream than the
   session's, or a session of another binding: `Fenced`. Nothing changes
   (S16). So a hand-over that comes late, after a later `Hello` of any
   stream was granted, never ends that later session.
2. Otherwise, read under the lock of the cluster's session and with
   nothing of the session written: the session timer forgets the session of that epoch,
   and the assembly of the cluster, if any, is dropped, as a goodbye
   drops it (a timeout keeps the assembly for a later chunk of the same
   session; the sender of a hand-over sends none). For the model the
   session ends as at a timeout. The attachment, the epoch, the
   binding, the marks and the view stay as they are, and nothing is
   announced. The same hand-over again is answered `HandedOver` and
   changes nothing more. The one thing written: a pod that hands over at
   a step's boundary of an upgrade request names it, and in the same
   transaction the hub marks that request handed over, so that the next
   session is given it at once ("Upgrade requests", below).
3. A later `Hello` of any stream is granted at once (H1.4), as after a
   timeout.
4. The process that took the hand-over remembers its epoch, in memory,
   one per cluster, until it grants a `Hello` of the cluster. Every
   later call of that epoch but the hand-over itself (a chunk, an apply
   poll, report or wait, an intent read or report, an update or upgrade
   report, a `Leave`) is `Fenced`, although the store still names the epoch as the
   active session: it writes nothing and the timer does not hear of the
   session (S17). The check is made under the lock of the cluster's
   session, which the hand-over holds too, so a call is wholly before the
   hand-over or wholly after it. The same hand-over again is still
   answered `HandedOver` (rule 2). The binding is held first (H0): a
   binding revoked since is told `Revoked`. A goodbye of the epoch handed
   over is one of these late calls: it is `Fenced`, records and
   announces nothing, and leaves the epoch remembered, so the calls after
   it are `Fenced` as well.

So a call of the pod that handed over, sent before its hand-over and
taken after it, or sent late (the agent cancels its wait for apply words
and its upgrade reports as its term ends, but does not wait for every
call in flight to come back), cannot make the timer hear of the session
again and keep the next pod out until the timeout. A hub without the
call answers it as unimplemented, and the session ends by its timeout.

A late call is `Fenced` whatever it says, also a true report: the last
word of an apply request or of an upgrade request that the old pod sent
after its hand-over is not kept. The hub shows the request as its last
taken report left it. The next session takes the request over from that
report and reads the machines again; a request that no session takes over
within its bound ends `agentLost`, also when its rollout went well.

What remains: the epoch is remembered by one process only. A hub that
starts again between a hand-over and a late call of the old pod has
forgotten it; that call is taken as before, and the next `Hello` waits
for the timeout. With several hub processes on one database (not offered
for the link, see Known limits), a late call that reaches another process
than the one that took the hand-over arms only that process's timer, as
timers are per process already.

The model needs no change, for the reason given for `Leave`: a hand-over
that is taken is the session timer firing early, and a refused one is a
refusal. It writes nothing the model knows (the mark of an upgrade request
is not in the model), so it touches no variable of the model. A
call fenced by rule 4 is a refusal too and changes nothing (S16); the
agent of that epoch has ended its term, and the answer it would read is
the one it gets once a later `Hello` was granted. The tests are
`TestAHandOverOfTheActiveSessionEndsIt`,
`TestAHandOverOfAnotherSessionChangesNothing`,
`TestALateHandOverNeverEndsANewerSession`,
`TestACallAfterTheHandOverIsFenced`, `TestAHelloAfterTheHandOverForgetsIt`,
`TestOnlyATakenHandOverMarks`, `TestAGoodbyeAfterTheHandOverIsFenced`,
`TestAStaleChunkAfterTheHandOverIsFenced`,
`TestARevokedBindingAfterTheHandOverIsRevoked` and the seeds
`AHandOverEndsTheSession`, `AChunkAfterAHandOverIsFenced` and
`ARestartForgetsTheHandOver` of `FuzzTheLink` (internal/link).

**Intent and IntentReport, the owner's intent (in the code, not
transitions of the model).** Once a period, after a snapshot the hub
published, the agent reads its cluster's intent and sends, per machine, a
state for each field path the intent names. Neither carries anything the
model knows: the intent is the owner's, kept by the API, and a report is a
cache row of the API.

0. H0.
1. As H2.1 and H2.2: another epoch than the active one, another stream
   than the session's, or a session of another binding: `Fenced`. Nothing
   changes (S16).
2. `Intent` answers the intent of the binding's own cluster, or `None`. A
   request names no cluster: the binding does. A stored text the hub's
   checks refuse now (an earlier hub kept it, or the Talos machinery the
   hub is built with redacts a field it names) is answered `None`, and
   nothing of it is given; a hub that cannot judge the text gives none.
   With the text come the intent's targeted layers, in the order they
   take effect, each with its target resolved to what the agent can match
   (a role, node labels, or the address a snapshot names a machine by,
   empty when the hub cannot resolve it), and the digest then names the
   whole set. Layers go only to the session whose `Hello` said
   `intent_layers` (the hub keeps the epoch it opened; a later `Hello`
   without it takes it back); to any other, an intent that has layers is answered
   `None`, so that an agent of an earlier version never compares or
   applies the text without them. Removals (`$patch: delete`) are given
   the same way, only to a session whose `Hello` said `intent_removals`.
3. `IntentReport` is kept, in one transaction, as the machine's newest
   report when it names the version of the intent the hub holds, with its
   digest, a machine of the cluster's view, one entry for each path of the
   intent that reaches the machine and no other, each under the part
   whose value the machine is held to (the text reaches every machine, a
   layer for one machine that machine and no other; another layer reaches
   the machine when the report names it), a state of the four, and a
   message only for
   `invalid` and only in a fixed form. A report of an earlier version is
   answered `Changed` and not kept; a version never given, another digest,
   or anything else out of form is refused (`report`); the hub's log names
   the rule, and nothing of what was sent. These checks of the content come
   before rules 0 and 1, so a report out of form is refused `report` also
   from a binding or an epoch those rules would refuse; either way nothing
   is written and the timer does not hear it.
   A report may carry `values_digest`: a digest of what the machine holds
   at the paths that do not match, made with the cluster's digest key. The
   hub keeps it, cannot read a value from it, and gives it back with an
   apply request (`ApplyOffer.values`); the agent computes it again right
   before it changes the machine. Neither side needs a word in `Hello`: a
   hub or an agent that does not know the fields ignores them.
4. A taken call is heard by the session timer, as every request of the
   session is (rule 2 of the timer); a refused one is not (S16).
5. A hub without the calls answers "unimplemented": the agent asks no more
   until its next session. The agent reads the intent before it sends a
   report, so a report does not reach such a hub.

The model is frozen and needs neither: a taken call is a request of the
session, heard as a heartbeat is, and a refused one is a refusal. What they
read and write is not a variable of the model. The tests are in
`internal/link/intent_test.go` and the agent's in
`internal/agent/run/intent_test.go`.

**ApplyPoll and ApplyProgress, apply requests (in the code, not
transitions of the model).** The owner makes an apply request through the
API; an agent in the manage mode takes it over its session, runs it in the
cluster and reports each machine as a state and a reason from closed lists.
These are the only replies that ask the agent to do something.

0. H0. `Hello` carries the agent's mode; the hub records it with the
   session it grants (a `Busy` records nothing, S16), and a mode other
   than manage (an older agent says none) fails the cluster's unfinished
   requests. A `Session` says `apply_requests` when the hub takes the two
   calls; an agent asks them only then, and only in the manage mode. In
   the manage mode the `Hello` also says `chosen_machines` when the agent
   takes a request limited to chosen machines; the hub records that with
   the mode.
1. As H2.1 and H2.2: another epoch, another stream or another binding:
   `Fenced`. Nothing changes (S16).
2. `ApplyPoll` answers a request of the binding's own cluster only when
   the mode the session's `Hello` said is manage, the cluster takes
   requests, and the request names the version and digest of the intent
   the hub holds now and serves; a request whose intent changed fails.
   A request offered before and not yet taken is offered again in the same
   session (the reply may have been lost); asked for from another session,
   it fails rather than being given to a second run. A request limited to
   chosen machines is answered `Chosen(request, intent version and digest,
   machines)`, a reply of its own, never `Offer`: an agent that does not
   know it takes it for an answer it cannot read and runs nothing. It goes
   only to a session whose `Hello` said `chosen_machines`; for any other
   the request fails. An agent takes an `Offer` that names machines, or a
   `Chosen` without them, for no answer of the protocol. A request also
   fails when the agent cannot run its form (layers, removals or batches
   its `Hello` did not say) or a machine layer names no machine, and it
   is not offered while an agent update or an upgrade request of the
   cluster is open.
3. `ApplyProgress` is held whole to the closed lists of states and
   reasons, machines by their addresses each once. A message out of shape
   (its ids, its phase, more than 256 machines, the form or size of its
   words) is refused `request`; one whose words are off the closed lists
   is refused `report`; the hub's log names the rule. A request the cluster
   does not have is answered `Unknown request`: the agent stops the run.
   A report of an open request is kept; an ended one ends the request.
   A report of a request limited to chosen machines is held to them: a
   machine not chosen is `notChosen` and nothing else, a chosen one never
   `notChosen`, and the end names every chosen machine (or is refused
   `chosenMachineGone`); a report of a request of every machine has no
   `notChosen`. Anything else is refused (`report`).
   `Taken` says `stop` when the request was canceled or has ended at the
   hub (also when the hub stopped hearing of it, below), and when the
   intent is no longer the one the request named or the hub no longer
   serves it. A refusal of a report
   carries `stop` in a header of its own. Nothing of a final request
   changes, except the machines of one the hub ended as lost, until the
   agent's report of the end.
4. A taken call is heard by the session timer; a refused one is not
   (S16).
5. A request the agent does not take within ten minutes, or that it does
   not speak of for ten minutes while it is sent or running, fails at the
   hub; a later report of it is kept for its machines and answered `stop`.
   The agent reports a run at least every 15 seconds.
6. A hub without the calls answers "unimplemented", and its sessions do
   not say `apply_requests`.
7. `ApplyWait`, the hub's word. A `Session` says `apply_wait` when the hub
   takes it; an agent asks it only then, in the manage mode, and only in a
   session that also says `apply_requests`. The hub checks the session as
   in 1 (`Fenced` otherwise) and then, without holding the cluster's lock,
   holds the call up to `DefaultApplyHold` (10 s, under the link's bound
   of a call). It answers `Word(mark)` when the API of the same process
   committed a request of the cluster, or the cancel of one the agent was
   given (`sent` or `running`), an agent update, or an upgrade request,
   its cancel or its resume, and `Quiet(mark)` when the hold ran out.
   - The word carries a mark and nothing else: no id, no state, no intent.
     On a word the agent makes what its next poll would make: `ApplyPoll`
     when it runs nothing, the report of its run when it runs one (whose
     answer carries `stop`). Every check of those calls holds.
   - The mark is a number of the hub's process (a random high half, a
     sequence in the low half). A wait sent with the mark of an earlier
     answer is answered `Word` at once when a word of its cluster came
     after that answer, so a word between two waits is not lost; words
     told together are one word. The mark 0 is answered `Quiet` with a
     mark at once. A mark of another process (the hub started again) is
     answered `Word` when this process has a word of the cluster, and
     held otherwise. A cluster's last word is kept two minutes.
   - One wait is held per cluster: a newer one takes the place, and the
     older is answered `Quiet`. The end of serving answers every held wait.
   - A wait changes nothing and is not heard by the session timer: it
     neither keeps a session alive nor ends one. A word reaches only the
     waits of its own cluster, and the agent drops one that answers a wait
     of a session it no longer holds.
   - Words live in one process: a hub split by roles, with the API in
     another process than the link, tells no agent; its link does not say
     `apply_wait` and answers the call "unimplemented", and its agents are
     served by their poll alone.
   - The agent makes each wait on a connection of its own, which ends with
     the wait. A wait is held almost all the time: on the connection the
     other calls share it would keep that connection busy, and a new
     certificate, or the agent's disconnect after `Fenced` or a refused
     certificate, would never leave it. The poll stays in every case; a lost word
     costs the wait for it (30 s).
   - The agent waits again at most once a second, whatever the hub answers
     (at once only after the first answer, which gives the mark), and backs
     off up to its poll on a failure; a hub that answers
     "unimplemented" is not asked again in that session.
8. **A takeover.** A `Session` says `apply_takeover` when the hub gives a
   running request to the next session; an agent asks for one in its poll
   (`takes_takeover`) only then, and only when its engine can take one.
   The poll of a session the request was not given to is answered
   `Offer` (`Chosen` for a request limited to chosen machines) with
   `takeover` and `last` (the hub's last taken step of each
   machine). A request canceled meanwhile ends `canceled`, one that can no
   longer be given fails, and nothing is given. Each poll of that session
   is given the takeover again until the session reports the request; a
   re-give moves nothing. The bound of a quiet agent counts again from the
   move only when the session the request was with had reported it since it
   was given. An agent takes `takeover` or `last` only when it asked for a
   takeover, with `last` held to addresses as Go writes them, each once,
   at most 1,024, each with a state; otherwise the answer is none of the
   protocol. When the session promised a takeover, a run still going when
   its term ends is left at once: it sends nothing more, reports nothing
   and writes no Event of its end, and the next term asks for nothing until
   it has stopped (the term's end waits for it up to `ApplyLastWord`): the abandon is the first cancel of the run's context,
   which the term's end reaches only through it. The engine keeps what
   `last` says ended and judges each machine it shows applying from what
   the machine holds, running a machine whose try went back at most once
   more (ADR 0143). A
   session without `apply_takeover` keeps the run to the next term, which
   reports its end.

The model is frozen and needs none of them: a taken call is a request of
the session and a refused one a refusal. What they read and write are rows of
the API; `ApplyWait` reads the session's record and writes nothing, and is
not heard by the session timer, so it is no action of the model. What holds when the link breaks mid-run is the engine's own
safety in the cluster: a machine under a try that is not confirmed returns
to its configuration from before when its window ends. The tests are in
`internal/link/apply_test.go` and `internal/link/applywait_test.go`, and
the agent's in `internal/agent/run/apply_test.go`,
`internal/agent/run/words_test.go` and, over the hub's own listener,
`internal/agent/run/hubapply_test.go`.

**Agent updates (in the code, not transitions of the model).** The owner
asks through the API that the agent of a cluster in the manage mode change
the image of its own container to the hub's manage image. The request
carries no image: the hub names its own.

1. `Hello` in the manage mode carries `agent_image`, the image of the
   agent's own pod, once it checked that its Deployment is attach's, and
   `agent_updates` when it takes an update. The hub keeps the image only in
   the pinned form (`registry/name[:tag]@sha256:<64 hex>`) and only from an
   agent that says the manage mode; an agent that says another mode says
   no image, and its open update fails. A `Session` says `agent_updates`
   when the hub takes them.
2. `ApplyPoll` answers `Update(update, image, bundle)` only to the session
   whose `Hello` said the manage mode and `agent_updates` and the image the
   update was asked against, only when it gives no apply request, and only
   once: the update is then sent, and is not offered again. While an update
   is open no apply request is given. `bundle` is the Sigstore bundle of the
   image's signature, at most 48 KiB, which the hub read from the registry
   or from its operator's file; a hub without one gives no update, and the
   update fails (`noSignature`). An update whose image is no longer the
   hub's manage image, whose agent says another image than the one it was
   asked against, or whose cluster's setting `apply` is `report` fails
   instead. It is a reply of its own: an agent that does not know it takes
   it for an answer it cannot read and does nothing.
3. The agent refuses unless it is in the manage mode, the image is in the
   pinned form, of the same repository (registry and name) as the image it
   runs, with another digest, its Deployment is attach's, and the bundle
   verifies against the Sigstore root built into the agent as this
   project's release of the manage agent, for exactly that digest, at a
   version higher than its own (package `signature`). Then it applies
   server-side, as the field manager `minosctl`, the fields `minosctl`
   applied with the image replaced, at the resource version it read: first
   as a dry run, whose result must differ in the image alone, then, after
   an Event naming both images and the signed version, for real. The
   cluster's right for it is one rule of the manage mode's Role (`get` and
   `patch` of the Deployment `minosd-agent`); without it the dry run is
   refused.
4. `AgentUpdateReport` says what the agent did: no word when the change
   was taken, or one word of a closed list. A report of an update not given
   in that session is answered `Unknown update`; a word outside the list is
   refused (`report`). A refusal ends the update `refused`. An agent whose
   answer to the change was lost or unexpected, and whose Deployment read
   back does not show the new image, sends no report.
5. The process that took an update asks for nothing more: once its report
   is taken or dropped (at once when it sends none) it ends its session,
   hands it over and gives the agent's Lease up, so that another
   pod serves; it sends no later `Hello` unless its Deployment names the
   image it runs again (the update undone, or never written). The update is `done` when the `Hello` of a
   later session than the one it was given in says the new image's digest;
   it fails when the agent does not take it within ten minutes, or does not
   come back with the new image within ten minutes of taking it. The image
   a `Hello` says is the one of the agent's own pod, not its Deployment's:
   during the rollout a pod of the old image may hold the Lease. The
   Deployment's rolling update starts a new pod before an old one goes: if
   the new image does not start, the old pods run on, and the owner puts
   the previous image back with minosctl or kubectl.

The tests are in `internal/link/update_test.go`, the hub's in
`internal/hub/apiserver/agentupdates_test.go`, the agent's in
`internal/agent/run/update_test.go`,
`internal/agent/apply/selfupdate_test.go` and
`internal/agent/signature/signature_test.go`.

**Upgrade requests (in the code, not transitions of the model).** The
owner asks through the API that the agent of a cluster in the manage mode
upgrade Talos or Kubernetes on the cluster's machines to a version. The manage agent
says that it runs them when its own pod is named to it and its account has
the rights of the manage mode's ClusterRole; what follows is the hub's
side.

1. `Hello` carries `upgrade_requests` from an agent that runs them. The
   hub records it at every Hello, true only in the manage mode, false when
   the Hello does not say it; when it is false, the cluster's open request
   fails `notTaken` (pending) or `agentLost` (given to an agent). A
   `Session` says `upgrade_requests` when the hub takes them. With it the
   agent says `upgrade_schematic` when it takes a request's named
   schematic; the hub records it with `upgrade_requests`, and gives a
   request that names a schematic only to a session whose `Hello` said
   both (an agent that does not know the field would install each
   machine's own schematic), and takes over a run that names one only in
   such a session. The agent reads a named schematic's content from the
   factory, checks it against the id and takes only official system
   extensions. With `upgrade_requests` the agent also says `upgrade_steps`
   when it runs a request in steps; the hub records it the same way, gives
   a request in step mode only to a session whose `Hello` said it, and
   refuses step mode, a pause and a run without pauses through the API
   (`agentCannotStep`) while the cluster's session has not said it. In the
   same way `upgrade_kubernetes` gates a request of kind `kubernetes`
   (given, and taken over, only in a session that said it), and
   `upgrade_drain_holds` says the agent pauses on a drain a disruption
   budget holds and takes the pods a caller picks.
2. `ApplyPoll` answers `Upgrade(request, kind, to_version, machines,
   batch, drain, drain timeout, pause after the first worker, two control
   planes, schematic, schematic override, pauses)` only to a session whose `Hello` said the manage mode and
   `upgrade_requests` (the word counts only while that session is the
   cluster's), under the setting `onRequest`, only when it gives no apply
   request or agent update and none of the cluster's is open; while an
   upgrade request is open no apply request or agent update is given either,
   nor while a request the hub ended may still run unheard (item 5). A
   request of every machine is given as a request of the machines of the
   hub's view at that moment, by their addresses (it is frozen then): a
   machine that joins later is `notChosen`. The request waits while the
   view names no machine yet, and fails `refused` at once (nothing done)
   when the view names a machine by no address or more than 256 machines.
   The request is then sent, and given again only to the same session (its
   answer may have been lost); asked for from another session, a sent
   request fails `agentLost` at once. A sent request a caller canceled is
   not given again: the poll ends it `canceled`. A request pending for
   thirty minutes fails `notTaken` before it is given, so the agent may be
   given it up to thirty minutes after it was made, and begin it up to ten
   minutes after that. It is a reply of its own: an agent that does not
   know it does nothing. **The agent changes no machine until a report of
   the request (`running`) was taken without `stop`.**
   **A takeover.** A request that runs or waits paused when its session
   ends (the agent's pod restarted, or the machine it ran on rebooted) is
   given, in the poll of the cluster's next session that said the manage
   mode and `upgrade_requests`, once nothing was heard of it for two
   minutes (two report periods; a rule on the stored request, so it holds
   across hub processes), or at once when that session handed it over at
   a step's boundary (`HandOver`), as `Upgrade` with `takeover`, `last` (the hub's
   last taken step of each machine, possibly none) and `resumed` (a caller
   resumed its pause already). Until then that session is given nothing.
   The earlier agent process must stop changing machines when it loses its
   Lease or session, and the engine must begin no machine before a report
   of its own session was taken. The request's session moves to the new one: reports of the
   earlier session are fenced, or `Unknown` at a hub that still holds that
   session active. Each poll of the new session is given the takeover again
   until that session reports the request. The bound of a quiet agent counts
   again from the move, once for each session that reported: a session that
   was given the takeover and never reported gives the next one no more
   time. A request taken over while paused, not resumed, stays `paused`:
   until a caller resumes it, a report of the new session in which any
   machine, control planes included, left the state the hub kept is
   refused with stop (a pending machine found `alreadyAt` or `skipped`
   moved nothing), and a report that moves nothing leaves it paused. The
   agent pauses before it changes any machine on such a takeover. A
   `paused` report taken again clears a resume a caller gave for another
   pause; a resume of the same step that the agent has not taken yet is
   kept, and a resume after the first worker still counts after a pause
   on a held drain. A session that does not say `upgrade_requests` ends
   the request `agentLost` at its `Hello` (item 1).
3. A caller's resume of a paused request is given as
   `UpgradeResume(request, next, pods picked)` in the reply of the polls of the session
   the request was given to, until the agent reports that it went on
   (`running`) or ended, and never once a caller asked to cancel it.
   While the run waits for held pods, those a caller picked go to it as
   `UpgradeHeldPicks`, on each poll until its report no longer holds them:
   only of a machine whose step says `takes_picks`, never after a pause,
   to another session or after a cancel. The agent takes one only when its
   own last report holds that pod on that machine, and says in
   `deleted_pods` what it deleted.
   `next` is the step the agent named in its `paused` report (its machine
   and part: `machine`, `controlPlaneImages`, `kubelet` or `manifests`),
   kept by the hub; the pods picked go only to a session that said
   `upgrade_drain_holds`; the agent takes a resume only for the step it waits before, and in
   step mode never one that names no step. Without it a report that goes
   on from the pause is refused. Reports carry a revision, one higher each:
   a late copy of a report is answered as taken and changes nothing. Only
   from an agent that numbers no reports does a late copy of a `running`
   report from before the pause take the resume as taken; that fails
   toward waiting: the paused agent says `paused` again and a caller
   resumes once more. A resume whose session is gone is taken by nobody until a new
   session takes the request over; a paused request is never ended by
   time, unless a caller asked to cancel it (then `agentLost` by item 5,
   at the earlier of its bounds: ten minutes after the agent was last
   heard, or the drain timeout and ten minutes after the cancel). **Pauses.** The hub says where the run pauses in the
   offer and in every `UpgradeProgressTaken` of a request still open: as asked (after the first
   worker when the request asks it), after each step (step mode, set at
   creation or by a caller's pause), or none (a caller's run without
   pauses, which also resumes a paused request). The agent reads it at
   each step's boundary; it pauses only between steps, with no node of the
   request cordoned, no try pending and no machine in a step.
4. `UpgradeProgress` reports the run: phase `running`, `paused` (only for
   a request that asked for the pause, runs in step mode or runs without
   pauses, the hub answering the last by going on at once; or, for any
   request, on a drain a disruption budget holds, which says so) or `ended`; a
   `paused` report may name the next step (`next`), no other may; per machine its address,
   role, a state of the contract's closed list, a reason word, the version
   it ran, its start and end, and the installer's digest; at the end a
   reason word (none, or `manifestsSyncFailed` for a Kubernetes request
   whose closing manifests sync failed, only when the report names every
   machine of the request, the chosen ones or every machine of the
   cluster's view, each `done`, `alreadyAt` or `notChosen`; `canceled` only for a request a caller canceled;
   `pathRefused`, `signatureRefused` and `refused` only when no machine was
   changed). A `from_version` is `v` and three numbers with at most an
   `alpha.N`, `beta.N` or `rc.N` pre-release. A machine's reason is a word
   of the agent's closed list (the upgrade engine's `Reasons`; a test holds
   the hub's copy equal). The machines are the cluster's (its view, the
   machines the request runs on, or named by an earlier report of the
   request); a request names the machines it does not run on only as
   `notChosen`, and those it runs on never so. A report that names no
   machine, an end included, leaves the machines as they were; an end
   `pathRefused`, `signatureRefused` or `refused` is held to the machines
   kept from earlier reports too. A report of
   another session than the one the request was given to, or of a request
   the cluster does not have, is answered `Unknown`; one outside the rules
   is refused (`request` or `report`) with `Minosd-Upgrade-Stop: 1`. A
   taken report says `stop` when a caller canceled the request or it ended.
5. A request given to the agent that it says nothing of for ten minutes
   fails `agentLost`, and so does a canceled request whose end the agent
   does not report within its drain timeout and ten minutes. A request the
   hub ended without the agent (`agentLost`, or `canceled` before the agent
   said it runs it) keeps what the agent says of its machines until the
   agent's own report of the end; the agent is told to stop. One the agent
   had begun (a report of it was taken) holds the cluster until that end,
   or until its drain timeout and ten minutes past the hub's end: no apply
   request, agent update or other upgrade request is given meanwhile, and
   the store keeps it beyond the newest hundred.

The tests are in `internal/link/upgrade_test.go` and
`internal/link/upgrade_takeover_test.go`, the client's in
`internal/link/linkclient/upgrade_test.go`, and the API's in
`internal/api/conformance/upgrades_test.go`.

**H5 The owner**

1. Detach: the attachment becomes detached and its binding is remembered
   as revoked.
2. Detach ends the epoch and closes the session.
3. Attach, also after a detach: a new random binding, pending until the
   join. It starts with no marks: a stream belongs to one binding.
4. The epoch of the cluster goes on across a detach and an attach.

Attaching again while attached replaces the binding: 1 to 4 in one
transaction.

**H6 Loss of the hub database.** Every record is gone. Every binding is
`Unknown` until the owner attaches again.

### The agent

- **A1.** A new stream starts with a snapshot of everything collected, in
  chunks sent one after the other, each after the reply to the one
  before. Deltas are paused during a snapshot; what is collected meanwhile
  is buffered and sent after it.
- **A2.** `Fenced` or `Busy`: disconnect, back off, say `Hello` again.
  `Unknown` or `Revoked`: stop and report locally.
- **A3.** `Ack(seq)` and `Duplicate(seq)` remove everything up to `seq`
  from the buffer: the hub commits in order. A request whose reply does
  not come is sent again; after a reconnect, everything that was sent and
  not acknowledged. A reply applies only to the stream and the connection
  of its request; any other is dropped. Replies may arrive in any order.
- **A4.** Every position the hub tells (in `Session`, a refused snapshot,
  `Ack`, `Duplicate`, `Resend`, `Alive`) is held against the highest
  position the agent ever sent on its stream, a `seq` or the `asOf` of a
  snapshot, before anything else is done with the reply. A higher one
  means that someone else wrote on the stream: the agent raises an alert
  and starts a new stream with a snapshot. A `Stale` that tells no
  position is treated the same way: the hub holds the stream at a
  position the agent cannot check.
- **A5.** `Violation`: the agent raises an alert and starts a new stream.
  It does not stop for good.
- **A6.** `Resend(from)`: a `from` at or below a position the hub has
  already acknowledged on this stream is an old reply and is ignored
  (S13: the position does not go back). Otherwise the buffer still holds
  `from`, and it is sent again like any request whose reply did not come.
  A `Resend` never costs a snapshot.
- **A7.** A key change: a new `keyGen` and a snapshot. A pod restart: a
  new stream, an empty buffer, a snapshot.
- **A8.** Collection never stops. When the buffer is full it is emptied
  and the agent owes a snapshot, declared `Overflow`. An overflow while a
  snapshot is being sent does not start that snapshot again: it
  completes, and another follows.
- **A9 (in the code).** For a hub that takes numbered snapshots, every
  whole read takes the next `seq` and is declared `ReRead`; a `Stale` to
  one (only a hub that does not keep the rules answers so) is followed by
  a new read on the same stream. A snapshot read before
  a session is not sent in it: a granted session is begun with a new read.
  A refusal of the request's form to a numbered snapshot, or a session
  that does not take numbered snapshots on a stream that was numbered (a
  hub that went back to an older version), starts a new stream.

## Properties

### Safety

They hold in every behaviour, with no assumption about fairness, whatever
the network, the owner and a lying holder of the key do.

| Id | What it says |
|---|---|
| S1 | At most one session may write: no two agents hold the same epoch, the hub record never grants an epoch twice, and every commit carried the active epoch of the active binding when it was made |
| S2 | No commit from a stale epoch, also not a snapshot one of whose chunks came from a stale epoch |
| S3 | A published view comes from chunks of one snapshot only, and no assembly ever mixes two |
| S4 | The view changes only by a complete snapshot or by the next delta of the committed stream |
| S5 | The history that is kept of a stream is contiguous, and every break has a gap marker that names both ends and the reason. It is read from the history itself: each delta that is kept follows the delta before it, or a marker that ends there, or the place up to which retention deleted. What retention deleted is not a gap and gets no marker |
| S6 | Digests are compared only within one key generation: a delta is applied only to a view of its generation, and a snapshot is held against the view it replaces only when both have one generation |
| S7 | A request of a binding that is not the active one is refused, whatever it is: no session is granted to it or kept alive by it |
| S8 | The same (binding, stream, seq) is committed at most once, ever: also after retention has deleted the first commit from the history. `Violation` is answered only to a second payload; after it nothing is committed before a snapshot, and its session takes nothing more |
| S9 | If the store is not lost and commits are durable: an acknowledged delta was committed with the payload the agent sent, and it is in the history for as long as retention keeps it. And the agent takes no position of the hub as delivery of something it never sent: every reply that tells a position beyond what the agent sent ends the stream, whichever reply it is |
| S10 | `MaxInflight <= Window`: a configuration invariant, an `ASSUME` of the model. The code has no window yet (deltas are not built). No other property was found to depend on it |
| S11 | Detach is final: a binding the owner detached gets nothing but a refusal, and only such a binding is called revoked |
| S12 | A session writes only on the stream of its `Hello`, and the hub names its stream to nobody who did not name it first: a holder of the key writes on a stream of the agent only if it was given that stream by other means |
| S13 | The view is never below the mark of its stream, and the mark of a stream is never below a position that was committed for it. So the committed position of a stream never moves back, also not when the view leaves the stream and returns to it |
| S14 | A session is taken by another stream only after the hub heard nothing of it for the session timeout, or after the hub closed it or restarted |
| S15 | The agent is never made to send a snapshot while the hub could go on from the agent's buffer: a repeated, duplicated or reordered request, or a reply that arrives late, costs no snapshot and no gap. It speaks of the behaviours in which no holder of the key lies |
| S16 | A refusal changes nothing: `Busy`, `Fenced`, `Unknown` and `Revoked` leave the hub's record and its session timer as they were |

One more holds in the code and is not a property of the model, because
the model has no hand-over:

| Id | What it says |
|---|---|
| S17 | After a hub process took a `HandOver`, no call of that epoch but the hand-over itself, a `Leave` included, writes anything or makes that process's session timer hear of the session, until the process grants a `Hello` of the cluster |

How they are checked: the variable `audit` holds one flag per property.
Every reply, every grant of a session and every commit recomputes its
flags from the request and the state before it, in words of its own and
not through the guard of the transition; the property is the invariant
"the flag is still true". S5, S9, S12 and S13 also read the state itself:
the history, the acknowledgements the agents hold, what the lying holder
knows, the view and the marks.

Once retention has trimmed the history, the history cannot say what was
committed. The checks therefore remember three things that no transition
reads and the hub does not keep: every delta ever committed with its
payload (S8, S9, S12), the highest position ever committed for each
stream (S13), and how far retention deleted the history of each stream
(S5, S9).

### Without durable commits

`DurableCommit = FALSE` lets a hub crash undo what had not reached the
disk. Seven properties are then expected to fail, and each has a variant
that shows it (`<property>-not-durable`):

| Property | What a crash does |
|---|---|
| S9 | A delta was committed and acknowledged, and is gone |
| S11 | A detach is undone: the detached binding is served again |
| S1 | The commit of an epoch is undone: the same epoch is granted twice |
| S8 | A commit is undone and the same delta is committed again: twice ever, once in what is left |
| S13 | The view, and the mark with it, falls below a position that was committed |
| S4 | The view changes, and no snapshot or delta changed it |
| S15 | The hub has lost what it committed, and the agent is made to send a snapshot it did not owe |

The other safety properties were not found to fail without durable
commits. Without the marks, retention and late replies, S2, S3, S5, S6,
S7, S12 and S14 held in a run at the smallest sizes with one hub crash,
one detach, one broken connection and no other fault (61.6 million
states, nothing forgotten). The same run with all of them and S16 was
stopped at 51.8 million states with nothing found; it has not been run to
its end. It is not part of the make
targets.

Which setting of the database makes commits durable is not a question for
the model. Every transaction of H1 to H5 must be durable, not only the
commit of a report: the attachment and its binding, the epoch, the stream
the session belongs to, the flag that nothing but a snapshot is taken
after a `Violation`, the view, the window, the marks and the history. The
SQLite store syncs every commit (`synchronous=FULL` on every connection)
and a test reads that setting back. The fault-injection test of the real
store, which drops unsynced writes as a power loss would, is not written
yet; it is to cover a `Hello`, a `Violation` and a detach as well as the
commit of a report.

### Liveness

| Id | What it says | Holds under |
|---|---|---|
| L1 | After any gap a snapshot of the legitimate agent is published, and the hub's view is its view again: of its stream, of its key generation, with nothing in dispute | F1 to F5 |
| L2 | The committed position reaches everything the legitimate agent collected. Checked where collection ends | F1 to F5 |
| L3 | The session timer: a session nobody holds does not stay. It is closed, or its own stream takes it up again. This is the fairness of the timer seen from outside, not a consequence of the protocol; it guards against a model whose timer cannot fire | F1, F2 and the timer |
| L4 | With two agents of one binding, a single session that stays is reached | F1 to F5 |

| Id | Assumption | In the specification |
|---|---|---|
| F1 | The network delivers each request that is repeated long enough | Weak fairness on the hub answering the chunk an agent waits on, and each delta it waits on, by number; broken connections and lost replies are bounded |
| F2 | The hub is eventually available | Weak fairness on `HubRecover` |
| F3 | The agent process keeps running | Weak fairness on each protocol step of each agent: connect, retry, start a snapshot, send a delta, heartbeat. Collecting, restarting and key changes are not obliged to happen |
| F4 | The binding stays active | Weak fairness on `OwnerAttach` and `AgentRegister`: after a database loss the owner attaches again and the agent gets the new certificate. No detach in the liveness configurations |
| F5 | No second holder of the key keeps at it for ever | No formula: the configurations bound the requests of the lying holder and the connection attempts of a second agent |

Liveness comes in two halves, and the model checks both:

- **When no second holder keeps the session,** L1 and L2 hold for the
  legitimate agent. This includes a lying holder that sends a bounded
  number of requests and stops: two in `liveness-adversary`, four in
  `liveness-adversary-four`, which is enough to write on the agent's
  stream and then move the view to a stream of its own.
- **When one does,** only S1 is promised. The configuration
  `limit-held-session` lets a second holder connect first and keep the
  session alive with heartbeats for ever: S1 holds there, and TLC must
  find L1 violated (exit 13). That expected failure is part of `make
  model-check`.

Four rules are liveness rules, or have a liveness half, and are shown by
a configuration:

- **H1.3.** `liveness-no-timer` checks L1 and L2 with a session timer that
  never fires and a pod that does not restart: after a broken connection
  the agent gets its session back because its stream holds it. The broken
  variant answers `Busy` and fails L1.
- **A8.** `liveness-overflow` lets collection go on for ever: an
  observation beyond the last number of the model is one the buffer had no
  room for. L1 holds; in the broken variant, where an overflow starts the
  snapshot again, no snapshot is ever published.
- **H1.2, "its timer is not refreshed".** In `liveness` a pod restarts
  and its new stream asks for the session more often than the timeout. A
  `Busy` that counted as a sign of life would shut it out for good; that
  variant fails L1 (and S16).
- **H2.4, "always with the mark".** In `liveness-adversary-four` a lying
  holder writes on the agent's stream and then leaves it. The agent's
  snapshot is `Stale`. Told the mark, the agent sees that the hub is
  ahead of everything it sent and starts a new stream (A4). The variant
  that tells no position for a stream the view has left, to an agent that
  then only sends its snapshot again, fails L1.

A liveness result is empty if no behaviour satisfies the fairness
assumptions. The broken variants guard against that too: each makes TLC
find a fair behaviour that violates the property.

## From properties to tests

From here on the protocol is held by the tests of the hub
(`internal/link`) and of the agent (`internal/agent/run`,
`internal/link/linkclient`), not by further runs of the model. Each
safety property is named by the tests that go red when the code breaks
it; a test written for that purpose names it in a comment above it,
`// Model: S<n>.` or `// Model trace: <broken variant> (S<n>, ...)`.
What is built: enrolment, `Hello` with epochs and sessions, snapshots in
chunks, `Leave` and `HandOver`. Deltas, heartbeats, the dedup window and retention are not;
a property, or the half of one, that speaks only of them has no test yet.

| Property | Tests | Not built |
|---|---|---|
| S1 | `TestEverySessionHasANewEpoch`, `TestOneSessionAmongStreamsThatAskAtOnce`, `TestEnrollingAgainReplacesTheBinding`, `TestOnlyTheActiveSessionsChunksAreTaken`, `TestABindingRevokedWhileItsViewIsDerivedPublishesNothing`, `FuzzTheLink` (which also fences the session handed over, S17) | commits of deltas |
| S2 | `TestOnlyTheActiveSessionsChunksAreTaken`, `FuzzTheLink` (with S17) | deltas |
| S3 | `TestChunksAreTakenInOrderAndOfOneSnapshot`, `TestOnlyACommittedPublicationCounts`, `FuzzTheLink` | |
| S4 | `TestChunksAreTakenInOrderAndOfOneSnapshot`, `TestOnlyACommittedPublicationCounts`, `TestAPublicationThatFailsOrWaitsHoldsNothing`, `TestAViewThatMovedIsNotWrittenOver`, `TestAHubThatDiesWhilePublishingLosesNothingAcknowledged`, `FuzzTheLink` | the next delta |
| S5 | `TestTheLastChunkPublishesTheSnapshot`, `TestEveryBreakHasAMarkerWithItsReason`, `TestAStreamTheViewHasLeftIsNotTakenBack`, `TestAHubThatDiesWhilePublishingLosesNothingAcknowledged`, `FuzzTheLink`; the deviation (no marker for a whole re-read): `TestAWholeReReadMovesTheViewWithoutAMarker` | the history of deltas, the `Violation` marker, retention |
| S6 | `TestNothingIsComparedAcrossKeyGenerations`, `TestTheViewBelongsToItsBinding` | a delta applied to a view |
| S7 | `TestHelloHoldsTheBindingAgainstTheRecordItself`, `TestAChunkOfABindingThatIsNotActiveIsRefused`, `TestOnlyTheActiveBindingIsServed`, `TestABindingRevokedWhileItsViewIsDerivedPublishesNothing` | deltas, heartbeats |
| S8 | for snapshots, that the one published last is not committed again and an older one is not taken back: `TestTheSnapshotPublishedLastIsAcknowledgedAgain`, `TestASnapshotBelowTheMarkIsStale`, `TestAStreamTheViewHasLeftIsNotTakenBack` | deltas: the whole property |
| S9 | `TestOnlyACommittedPublicationCounts`, `TestTheLastChunkPublishesTheSnapshot`, `TestNoAnswerBeforeTheCommit`, `TestAHubThatDiesWhilePublishingLosesNothingAcknowledged`, `FuzzTheLink`; the agent's half: `TestAPositionBeyondWhatWasSentStartsANewStream`, `TestAStaleSnapshotStartsANewStream`, `TestTheAnswerToAChunk` | an acknowledged delta |
| S10 | none | deltas: the whole property |
| S11 | `TestEnrollingAgainReplacesTheBinding`, `TestHelloHoldsTheBindingAgainstTheRecordItself`, `TestARevokedBindingIsRevokedOnlyForItsOwnCluster`, `TestABindingRevokedWhileItsViewIsDerivedPublishesNothing`, `TestARevokedAgentStopsAndEnrolsWithTheNextToken` | |
| S12 | `TestOnlyTheActiveSessionsChunksAreTaken`, `TestHelloTellsNoPosition`, `TestAStreamTheViewHasLeftIsNotTakenBack` | the position told to a `Hello` of the committed stream |
| S13 | `TestTheLastChunkPublishesTheSnapshot`, `TestASnapshotBelowTheMarkIsStale`, `TestAStreamTheViewHasLeftIsNotTakenBack`, `TestOnlyACommittedPublicationCounts`, `TestAHubThatDiesWhilePublishingLosesNothingAcknowledged`, `FuzzTheLink`; numbered snapshots: `TestALateCopyOfANumberedSnapshotIsStale` (internal/link), `TestALateCopyDoesNotTakeTheViewBack` and `TestTheAgentNumbersItsReadsForAHubThatTakesThem` (internal/agent/run) | the mark raised by a delta |
| S14 | `TestALiveSessionIsNotGivenToAnotherStream`, `TestTheSessionsOwnStreamTakesItOverAtOnce`, `TestEverySessionHasANewEpoch`, `TestTheSessionTimerHearsOnlyOfACommittedHello`, `TestAPodThatStartsAgainKeepsItsIdentity`, `FuzzTheLink` | heartbeats |
| S15 | `TestTheSnapshotPublishedLastIsAcknowledgedAgain`, `TestASnapshotPublishedBeforeTheLastIsNotPublishedAgain`, `TestASnapshotAcknowledgedAgainInANewSessionIsNotPublishedAgain`, `TestRepeatedAcknowledgementsDoNotCrowdOutWhatWasPublished`, `TestAChunkWhoseAnswerDidNotComeIsSentAgain`, `TestAHubThatDiesWhilePublishingLosesNothingAcknowledged` | `Duplicate`, `Resend` and the late replies of deltas |
| S16 | `TestBusyIsNoSignOfLife`, `TestHelloHoldsTheBindingAgainstTheRecordItself`, `TestAChunkOfABindingThatIsNotActiveIsRefused`, `TestOnlyTheActiveSessionsChunksAreTaken`, `TestARevokedBindingIsRevokedOnlyForItsOwnCluster`, `TestAHandOverOfAnotherSessionChangesNothing`, `TestACallAfterTheHandOverIsFenced`, `FuzzTheLink` | heartbeats |
| S17 (code only) | `TestACallAfterTheHandOverIsFenced`, `TestAHelloAfterTheHandOverForgetsIt`, `TestOnlyATakenHandOverMarks`, `TestAGoodbyeAfterTheHandOverIsFenced`, `TestAStaleChunkAfterTheHandOverIsFenced`, `TestARevokedBindingAfterTheHandOverIsRevoked`, `FuzzTheLink` | heartbeats |

`FuzzTheLink` (`internal/link/link_fuzz_test.go`) is a stateful fuzzer
built on Go's native fuzzing. It decodes its input into operations on one
cluster with two agent pods that hand the session over as on a Lease
handover: `Hello`, new snapshots, chunks in and out of order, late copies
of chunks and of whole snapshots from the current or an older epoch, a
restart of the hub on the same database file, the clock past the session
timeout or the deadline of an assembly, and a pod that starts again on a
new stream; a pod's goodbye or hand-over, after which the pod keeps its
epoch, so that what it sends next is a late call of the session it ended.
After every request it holds against the store: a refusal, `Fenced` and
`Busy` change nothing (S16); only the active session's chunks are
answered (S1, S2), and of it only while the hub process has not taken its
hand-over since its last granted `Hello` (S17; a restart of the hub
forgets the hand-over, the stated limit); a goodbye of the session handed
over is `Fenced`; a publication is exactly one snapshot whose
chunks were all taken in its epoch (S3, S4); a `ChunkAck` of a last chunk
means the snapshot was committed (S9); the view stands at its mark, no
mark goes down, and every break has one marker, a whole re-read none
(S5, S13, and the deviation above); a session is not given to another
stream while it is live (S14); and on a stream a snapshot the agent made
earlier is not published after one it made later. Its pods send numbered
snapshots (once a pod numbers a stream it never stops) and snapshots that
are not numbered; a numbered one never goes back, and one that is not may
only in the three cases of the limit on late copies under "Known
limits". It predicts each answer before it reads the hub's: `Busy` from
its own record of when the hub last heard of the session, `Fenced`,
`Stale` and the refusal of an undeclared jump from the hub's stored
state read just before the request (and a hand-over from its own
record).
Its seeds are the scenarios of the tests above and run in every
`go test`, with a test that each still reaches the answers it was
written for; `make fuzz-link` (`FUZZTIME`, default 60s, a smoke run)
searches beyond them.

Four faults the model shows in a protocol without its guards are each
held by a test of what is built, as far as it is built:

- A request delivered twice within a session: the last chunk of the
  snapshot published last is acknowledged again and changes nothing, and
  an older snapshot below the mark is `Stale`
  (`TestTheSnapshotPublishedLastIsAcknowledgedAgain`,
  `TestASnapshotBelowTheMarkIsStale`). A delta committed twice waits for
  deltas.
- A snapshot that goes back after the history was trimmed: the rule reads
  the mark, which retention does not touch
  (`TestAStreamTheViewHasLeftIsNotTakenBack`).
- A reply that arrives late and costs an observation (S15): for snapshots
  as above; for deltas it waits for deltas.
- A refusal that refreshes a session and locks a restarted pod out (S16):
  `TestBusyIsNoSignOfLife`.

Faults of the hub's store and of the network under the link are
injected through `internal/faults/faultstore` and
`internal/faults/faultnet`, by tests of `internal/link`, `internal/hub`
and `internal/auth`.

The crashes of the hub that the model allows are held for the
publication of a snapshot by a test that kills a hub process and starts
another on the same database file
(`TestAHubThatDiesWhilePublishingLosesNothingAcknowledged`):

- Killed while the view is derived, or in the publishing transaction
  after every statement of it ran: the last chunk got no answer, the new
  process shows the view before, and the agent's own rules
  (`NeedSnapshot(ChunkOrder)`, the snapshot from its first chunk) publish
  the snapshot once, with one gap marker (S4, S5, S13).
- Killed after the commit and before the answer: the new process shows
  the snapshot; the last chunk, the whole snapshot and the snapshot in a
  new session sent again are acknowledged and change nothing, and a chunk
  of the session before is `Fenced` (S9, S15).
- No answer before the commit: the last chunk is answered only after its
  transaction returned, and acknowledged only when it returned nil
  (`TestNoAnswerBeforeTheCommit`, S9).

A crash is a killed process, not a lost machine: that the commit reached
the disk before a power failure rests on `synchronous=FULL`
([ADR 0020](../adr/0020-storage.md)),
which these tests do not exercise.

## Known limits

- **One key, two holders.** The hub cannot tell which holder of a
  certificate is the legitimate one. What holds whatever the second one
  does is S1 to S14 and S16. What does not:
  - A holder that connects first and keeps its session alive shuts the
    agent out; only the owner, by detaching the binding, ends that
    (`limit-held-session`). Detection: refused claims, a second source
    address.
  - A holder that knows the agent's stream can commit its own payload
    under a `seq` that the agent has sent and not yet seen acknowledged.
    The agent then takes the hub's position for its own delivery. If the
    agent's copy still arrives within the window, it is a `Violation`;
    otherwise nothing shows it. What such a holder writes beyond
    everything the agent sent is detected by the agent on the next reply
    that tells a position, whichever it is (A4, S9).
  - A holder that knows the agent's stream can also replace the view by a
    snapshot of its own at the view's own stream, key generation and
    position. That writes no marker (H2.7), is no `Violation`, and tells
    the agent no position beyond its own, so nothing shows it. What a
    snapshot contains is abstract in the model, so no property speaks of
    it. A marker for every publication other than a repeat of the
    snapshot published last would show it; that is not decided.
  - A holder that sends on the epoch of the agent's session is not told
    apart from the agent: a session is not bound to its transport
    connection. The model's lying holder does exactly that.
- **A database restored from an older backup revives a detached binding.**
  The model has no such action. What ends such a binding is the expiry of
  its certificate and removing the agent in the cluster.
- **A loss of the hub database ends the continuity of the history.** State
  is recovered after a new attach; the history before the loss is gone
  with the database, and the first snapshot afterwards is marked
  `NoPreviousView` like a first attach.
- **A pod restart without a hand-over waits for the session timeout**
  before its new stream gets a session (H1.2): a pod that crashed, or
  whose `HandOver` was lost or not served, sends none. A restart loses
  what was buffered and not acknowledged.
  The gap is marked.
- **A second payload older than the window is not detected.** The hub
  answers `Duplicate`.
- **A repeated chunk of the snapshot being assembled can cost a new
  snapshot** (H2.5). A middle chunk that comes again, after a lost
  `ChunkAck`, is out of order. The first chunk that comes again opens the
  assembly anew: that costs nothing while the assembly holds only the
  first chunk, and a new snapshot once it holds more, because the chunk
  the agent sends next is then out of order. Only the chunks of a
  published snapshot are answered idempotently (H2.3): of the one
  published last, and of the last eight that the session published or
  acknowledged as the one published last.
- **A late copy of a snapshot of an agent that numbers nothing can take
  the view back.** An agent of an older version, or one whose session
  began before the hub said it takes numbered snapshots, puts every
  snapshot at one position, so the mark (H2.4) does not stop an older one
  there. The hub remembers, in its process's memory, the last eight
  snapshots each session published or acknowledged as the one published
  last; a copy of an older session is `Fenced`. A late copy of the
  session's own is taken as a new snapshot in three cases:
  - the snapshot was never published in that session (the agent gave it
    up and read the cluster again under a new name);
  - the hub process started again since: a copy normally ends with the
    process that held its request, but one retried by something between
    the agent and the hub can reach the next process on the same
    database; with several processes on one database the memory is per
    process;
  - eight or more other snapshots were published in the session after
    it.

  Numbered snapshots close all three (above, "Numbered snapshots"): each
  such copy older than the view is below the mark of its stream, which is
  in the store; one that arrives before a later read was published is
  published and then overtaken, forward, not back. An
  agent of this version numbers from its next `Hello` to a hub of this
  version; one that holds a session from before the hub was upgraded
  numbers nothing until then. `FuzzTheLink` delivers such copies and holds
  that a numbered snapshot never goes back, and one that is not numbered
  only in these three cases.
- **A snapshot read before a session, sent in it, could take the view
  back across streams** (a pod that kept it while another pod published
  a newer one on its own stream). The agent of this version reads the
  cluster anew when a session is granted (A9). The hub cannot hold an
  agent to it: another holder of the key could send such a snapshot.
- **A `NeedSnapshot` that arrives late can cost one more snapshot.** The
  agent that is streaming again by then cannot tell it from a new one. It
  is not fixed: within the bounds it does not happen unless a holder of
  the key lies (S15 holds with late replies).
- **Retention ends the history where it cuts.** What it deleted is gone
  from the history and is not a gap. The marks are not history: one row
  per stream of a binding stays for as long as the binding's record, so a
  binding whose pod restarts often collects one row per restart. In the
  code the gap markers themselves are kept to the newest 1,000 per
  cluster: an older break loses its marker (S5 holds for those kept).
- **A view can return to an older key generation at the same position.**
  H2.4 compares positions only. A snapshot with digests of an older key
  generation, at the position of the view, is taken, and the view carries
  the older digests until the agent's next delta or `Hello` leads to a
  snapshot. Nothing is compared across the generations (S6) and both
  changes are marked `KeyChanged`, so no numbered property is touched.
  The configuration `limit-older-key` shows it: TLC must find the
  property `NoOlderKey` violated (exit 13), there by a lying holder. The
  network alone would need every chunk of the older snapshot handed over
  a second time after a key change, which is beyond the bounds; with
  numbered snapshots such a copy is below the mark, so the network alone
  cannot do it at all. A key generation that the hub could order would
  close it against a holder of the key.
- **Several hub processes on one database are not modelled.** The session
  timer is in the memory of one process, and H1.2, H4.2 and S14 rest on
  it: two processes would each have a timer of their own, and so a
  remembered hand-over (S17) of its own. Running the hub
  as several processes, as a highly available installation on PostgreSQL
  would, needs a design of its own before it is offered.
- **Not modelled:** time (that the session timeout is longer than the
  heartbeat interval, backoff, how long a recovery takes); what a snapshot
  or a delta contains, and the rule that an object missing from a new
  snapshot becomes "deleted, final state unknown"; the chunk count of a
  snapshot, which is one constant in the model; freshness; alerts; the
  join and the renewal of the certificate; the marks of a detached
  binding, of which nothing is taken any more.

## How the model is cut

What is left out is as much a part of the model as what is in it.

- **One cluster.** One hub record, the processes that hold the agent
  certificate of that cluster and follow the protocol, and one holder that
  does not.
- **A hub transition is one step**, as one database transaction is. A check
  "on receipt" and the same check "at commit time" are therefore one check
  in the model.
- **Requests in flight.** A snapshot chunk or a delta that was sent is in
  the set `net`. The hub handles it at any later time, in any order, also
  after the agent has left the connection it was sent on and after a hub
  restart. `Deliver(m, heard, again, delay)` handles one: `heard = FALSE`
  loses the reply, `again = TRUE` leaves a copy in flight (N1). A request
  that is never handled is a lost one. The agent repeats a request whose
  reply did not come (`AgentRetry`).
- **Replies on their way.** With `delay = TRUE` the reply of a chunk or a
  delta, whatever it says, is not read at once: it waits in the set
  `late`, and `LateReply` hands it to the agent at any later time, after
  the replies to requests the hub handled since, if the agent is still on
  the stream and the connection of the request. Meanwhile the agent may
  send the request again. `MaxLate` bounds how many replies are delayed
  in one behaviour.
- **Retention** (`Retention`, bounded by `MaxRetention`) deletes the
  history of one stream up to any position it holds, deltas and markers
  alike, at any moment, the committed stream included.
- **Hello and Heartbeat are one step each**: sent and handled at once. A
  `Hello` that the hub handles after the agent gave up on it is a `Hello`
  whose reply is lost: the hub starts an epoch that nobody holds. Their
  replies are never late. A `Busy` reply must change nothing; then it is
  no step. A variant in which it changes the record or the timer makes it
  a step, and S16 sees it.
- **The session timeout is two ticks** of a timer (`Tick`) with no request
  of the session between them. There is no other clock: a tick, a broken
  connection and a crash may happen at any moment.
- **The lying holder keeps no state.** Each of its requests is sent and
  handled in one step and carries the active epoch (any other would be
  fenced). It may say `Hello`, send any chunk of any snapshot at any
  `asOf`, and any delta with any `seq` and a payload of its own, under any
  key generation, on a stream of its own making or on a stream of an
  agent that it was given (`AdvSteal`, bounded by `MaxSteal`). With
  `AdvKeeps` it may also send heartbeats without bound.
- **Random identifiers are tuples that cannot repeat.** A stream is
  (binding, process, incarnation). A snapshot is (stream, epoch, asOf, key
  generation, declared reason, sender): two snapshots of one agent at the
  same position, in the same epoch and with the same key are one snapshot
  in the model.
- **The view and the payloads are abstract.** The view is the position
  (stream, seq) it reflects and the key generation of its digests. A
  payload is the hash of what its sender observed: one value per stream,
  and one for everything the lying holder makes up.
- **The history** is the set of committed deltas, each with its hash, and
  the set of gap markers. Both are state.
- **What the checker forgets** (`Forget = TRUE`). A request that the hub
  will refuse whenever it arrives and that no agent waits on is removed
  from `net`. The history of a stream that can never be committed to again
  is dropped, with its mark and with what the checks remember of it: no
  agent runs it, the hub holds no view or assembly of it, none of its
  chunks is in flight, and the lying holder cannot use it any more. Both
  only make the state space smaller. They are switched off when
  commits are not durable. The configuration `safety-unreduced` checks the
  safety properties with nothing forgotten.
- **Collection ends at `MaxSeq`** unless `CollectForever` is set; then an
  observation beyond `MaxSeq` is not numbered and stands for an overflow.
- **A process stops at `MaxStreams` streams.** A step that would start one
  more is not taken; the liveness configurations check that this bound and
  the epoch bound are never reached (`Headroom`).

## Configurations

`link-protocol-configs.tsv` lists them with what each checks. In the
tables below, a "rare" event is a key change, a database loss, a detach or
a replacement of the binding, a hub crash, a request of the lying holder
or a run of the retention; a "routine" event is a pod restart, a lost
reply, a request handed over twice or a reply that arrives late. A broken
connection and a tick of the session timer are neither: they may happen
at any moment unless the table bounds them.

| `safety-…` | (plain) | two-faults | two-agents | unreduced | three-chunks | overflow | adversary |
|---|---|---|---|---|---|---|---|
| Agents that follow the protocol | 1 | 1 | 2 | 1 | 1 | 1 | 1 |
| The second agent: observations, connection attempts | - | - | 1, any number | - | - | - | - |
| Observations of a stream (`MaxSeq`) | 4 | 2 | 2 | 2 | 2 | 5 | 2 |
| Chunks of a snapshot | 2 | 2 | 2 | 2 | 3 | 2 | 2 |
| `MaxBuffer` | 3 | 1 | 1 | 1 | 1 | 2 | 1 |
| `Window` = `MaxInflight` | 2 | 1 | 1 | 1 | 1 | 2 | 1 |
| Streams of a process (`MaxStreams`) | 3 | 3 | 2 | 2 | 3 | 3 | 3 |
| Epochs of a hub record (`MaxEpoch`) | 5 | 5 | 5 | 4 | 5 | 3 | 5 |
| Attaches (2 is one re-attach) | 2 | 2 | 2 | 2 | 2 | 1 | 1 |
| Broken connections | any number | any number | any number | 3 | any number | 2 | 1 |
| Pod restarts | 1 | 1 | 1 | 0 | 1 | 1 | 1 |
| Lost replies | 1 | 1 | 1 | 1 | 1 | 1 | 0 |
| Requests handed over twice | 1 | 1 | 1 | 0 | 1 | 1 | 0 |
| Replies that arrive late | 1 | 1 | 1 | 1 | 1 | 1 | 0 |
| Times retention deletes history | 0 | 1 | 1 | 1 | 1 | 1 | 1 |
| Key changes | 1 | 1 | 1 | 1 | 1 | 1 | 0 |
| Database losses | 1 | 1 | 1 | 1 | 1 | 0 | 0 |
| Detaches and replacements | 1 | 1 | 1 | 1 | 1 | 0 | 0 |
| Hub crashes | 1 | 1 | 1 | 1 | 1 | 1 | 0 |
| Requests of the lying holder | 1 | 2 | 0 | 0 | 0 | 0 | 4 |
| Streams it is given | 1 | 1 | 0 | 0 | 0 | 0 | 1 |
| Kinds that use up `MaxFaults` | the rare ones | all | all | all | all | all | none |
| `MaxFaults` | 1 | 2 | 1 | 1 | 2 | 1 | - |
| Restarts, lost replies, duplicates and late replies together | 1 | - | - | - | - | - | - |
| Nothing forgotten by the checker | no | no | no | yes | no | no | no |
| Session timer assumed to fire | - | - | - | - | - | - | - |

| `liveness-…` | (plain) | retries | late | faults | two-claims | no-timer | overflow | adversary | adversary-four |
|---|---|---|---|---|---|---|---|---|---|
| Agents that follow the protocol | 1 | 1 | 1 | 1 | 2 | 1 | 1 | 1 | 1 |
| The second agent: observations, connection attempts | - | - | - | - | 0, 2 | - | - | - | - |
| Observations of a stream (`MaxSeq`) | 4 | 4 | 3 | 2 | 2 | 2 | 2, then for ever | 2 | 1 |
| Chunks of a snapshot | 2 | 2 | 2 | 2 | 2 | 2 | 2 | 2 | 2 |
| `MaxBuffer` | 3 | 3 | 2 | 1 | 1 | 1 | 1 | 1 | 1 |
| `Window` = `MaxInflight` | 2 | 2 | 2 | 1 | 1 | 1 | 1 | 1 | 1 |
| Streams of a process (`MaxStreams`) | 3 | 3 | 3 | 3 | 2 | 2 | 3 | 4 | 6 |
| Epochs of a hub record (`MaxEpoch`) | 8 | 8 | 8 | 8 | 8 | 8 | 8 | 8 | 14 |
| Attaches (2 is one re-attach) | 1 | 1 | 1 | 2 | 1 | 1 | 1 | 1 | 1 |
| Broken connections | 1 | 1 | 0 | 1 | 1 | 2 | 1 | 1 | 0 |
| Pod restarts | 1 | 0 | 0 | 0 | 0 | 0 | 1 | 0 | 0 |
| Lost replies | 0 | 1 | 0 | 1 | 0 | 1 | 0 | 0 | 0 |
| Requests handed over twice | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 | 0 |
| Replies that arrive late | 0 | 0 | 1 | 0 | 0 | 0 | 0 | 0 | 0 |
| Times retention deletes history | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 |
| Key changes | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 0 | 0 |
| Database losses | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 0 | 0 |
| Detaches and replacements | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 |
| Hub crashes | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 0 | 0 |
| Requests of the lying holder | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 2 | 4 |
| Streams it is given | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 1 | 1 |
| Kinds that use up `MaxFaults` | none | none | none | the rare ones | none | none | none | none | none |
| `MaxFaults` | - | - | - | 1 | - | - | - | - | - |
| Restarts, lost replies, duplicates and late replies together | - | - | - | - | - | - | - | - | - |
| Nothing forgotten by the checker | no | no | no | no | no | no | no | no | no |
| Session timer assumed to fire | yes | yes | yes | yes | yes | no | yes | yes | yes |

| `limit-…` | held-session | older-key |
|---|---|---|
| Agents that follow the protocol | 1 | 1 |
| The second agent: observations, connection attempts | - | - |
| Observations of a stream (`MaxSeq`) | 2 | 2 |
| Chunks of a snapshot | 2 | 2 |
| `MaxBuffer` | 1 | 1 |
| `Window` = `MaxInflight` | 1 | 1 |
| Streams of a process (`MaxStreams`) | 3 | 3 |
| Epochs of a hub record (`MaxEpoch`) | 8 | 5 |
| Attaches (2 is one re-attach) | 1 | 2 |
| Broken connections | 1 | any number |
| Pod restarts | 0 | 1 |
| Lost replies | 0 | 1 |
| Requests handed over twice | 0 | 1 |
| Replies that arrive late | 0 | 0 |
| Times retention deletes history | 0 | 0 |
| Key changes | 0 | 1 |
| Database losses | 0 | 1 |
| Detaches and replacements | 0 | 1 |
| Hub crashes | 0 | 1 |
| Requests of the lying holder | 1, and heartbeats for ever | 2 |
| Streams it is given | 0 | 1 |
| Kinds that use up `MaxFaults` | none | all |
| `MaxFaults` | - | 2 |
| Restarts, lost replies, duplicates and late replies together | - | - |
| Nothing forgotten by the checker | no | no |
| Session timer assumed to fire | yes | - |

What the configurations gave on the machine and with the settings named
under "How to run", three runs at a time. The
depth is left out: with several workers TLC can report it too low. All
rows are from the one run of `make model-check` of 2026-11-22 named under
"How to run".

| Configuration | TLC exit | Distinct states | Time |
|---|---|---|---|
| `safety` | 0 | 59,528,994 | 42min 55s |
| `safety-two-faults` | 0 | 9,629,467 | 06min 23s |
| `safety-two-agents` | 0 | 36,887,482 | 23min 42s |
| `safety-unreduced` | 0 | 2,657,281 | 01min 38s |
| `safety-three-chunks` | 0 | 3,809,694 | 02min 14s |
| `safety-overflow` | 0 | 1,609,074 | 01min 06s |
| `safety-adversary` | 0 | 45,694,376 | 47min 19s |
| `liveness` | 0 | 52,440 | 05min 14s |
| `liveness-retries` | 0 | 42,940 | 04min 48s |
| `liveness-late` | 0 | 2,265 | 21s |
| `liveness-faults` | 0 | 37,816 | 04min 13s |
| `liveness-two-claims` | 0 | 109,710 | 11min 46s |
| `liveness-no-timer` | 0 | 17,123 | 51s |
| `liveness-overflow` | 0 | 21,962 | 02min 19s |
| `liveness-adversary` | 0 | 97,463 | 06min 47s |
| `liveness-adversary-four` | 0 | 68,943 | 03min 10s |
| `limit-held-session` | 13 | 3,113 | 12s |
| `limit-older-key` | 13 | 32,696 | 07s |

What the bounds exclude, and why:

- **Three rare faults in one behaviour** are only the lying holder's
  requests (`safety-adversary`, `liveness-adversary-four`). Two others
  are in `safety-two-faults`, `safety-three-chunks` and `limit-older-key`
  only, at the smallest buffer sizes.
- **Routine events beside a rare fault, without using its budget,** are
  in `safety` (one of them), `liveness-faults` (a lost reply) and
  `safety-adversary` (a restart beside the lying holder) only. With a restart, a lost reply
  and a duplicate all free beside one rare fault, the smallest buffer
  sizes alone gave more than 23 million states and no end after 14
  minutes. In the other configurations with a rare fault a routine event
  counts like a rare one.
- **The full buffer sizes** (four observations, a buffer of three, two
  deltas in flight) are in `safety`, `liveness` and `liveness-retries`
  only. No configuration has a window larger than the number of deltas in
  flight, or more than five observations in a stream.
- **The lying holder** sends one request in `safety`, two in
  `safety-two-faults` and four in `safety-adversary`, where nothing else
  goes wrong but a restart, a broken connection and one run of retention.
  Five requests in one behaviour (beyond the heartbeats with which
  `limit-held-session` keeps a session), two stolen streams, and a lying holder beside a second agent
  that follows the protocol are not explored.
- **A reply that arrives late** is one in a behaviour, never two, and
  only the reply to a chunk or a delta. In `safety` it is the routine
  event beside a rare fault, with two deltas in flight; elsewhere it
  counts as a fault; `liveness-late` has one. It is not beside the four
  requests of the lying holder: with it `safety-adversary` was stopped
  after 17 minutes at 19.8 million states with nothing found.
- **Retention** runs once in a behaviour, on one stream. It is in every
  `safety-…` configuration but `safety` itself, where the run with it did
  not end within 39 minutes (53.5 million states, nothing found); no
  transition of the hub reads the history. It is in no liveness
  configuration.
- **A second agent that follows the protocol** is in `safety-two-agents`
  and `liveness-two-claims` only, and collects at most one observation.
- **The epoch bound** cuts every behaviour off at its fifth session (its
  fourth in `safety-unreduced`, its third in `safety-overflow`). The
  liveness configurations never reach their bound; the invariant
  `Headroom` fails if they do.
- **What two of the bounds are for** was checked by asking TLC for such a
  state: in `safety-overflow` a delta is committed right after a snapshot
  that an overflow caused, and in `safety-three-chunks` an assembly holds
  two of three chunks.
- **With nothing forgotten** (`safety-unreduced`) there is no pod
  restart, no duplicate and no lying holder, and at most three broken
  connections.
- **The liveness configurations are small.** With one fairness formula
  per agent step and per delta number TLC handles about 20 thousand
  states a minute there, against 2 million without. None combines a rare
  fault with a pod restart or a duplicate, none has a detach, and the
  lying holder sends at most four requests, and four only at the smallest
  sizes with nothing else going wrong.
- **Without durable commits** nothing is explored but the seven broken
  variants and the run described above.

## Broken variants

`link-protocol-mutants/mutants.tsv` is the list. Each row names a patch
(or a changed constant), the configuration it runs in, the single property
left to check, the exit status TLC must give, and what the row covers: the
properties and the rules of this page. `make model-check-mutants` applies
the patch to a copy of the specification and requires that exit status
and, for a violated invariant or action property, that TLC names that
property; for exit 10 that TLC says an assumption is false.

The script holds the list of what must be covered (`REQUIRED`): S1 to S16,
L1 to L4, the type invariant (`TypeOK`), the invariant `Headroom`, the
failures without durable commits (`not-durable`), N1, and every numbered
rule of the transitions (H0 to H5, A1 to A8) except those of the next
section. For a liveness property TLC
says only that a temporal property was violated; the variant's
configuration then holds that one property and no other.

Some rules have two guards, and breaking one alone changes nothing; their
variants break both and say so:

- `H3-await`: after a `Violation` the view is not continued, by `Hello`
  (H1.6) and by the delta path (H3.3).
- `H5-detach-epoch`: after a detach nothing of the binding is taken,
  because the binding is refused (H0) and because its epoch is over
  (H5.2).
- `A7-key-change`: after a key change no delta meets a view of another
  generation, because the agent owes a snapshot (A7) and because the hub
  compares (H3.5). `H3-key-gen` breaks the hub's half alone, against the
  lying holder.
- `H2-stale-position`: an agent whose stream was written on and left is
  not stuck, because `Stale` tells the mark (H2.4) and because the agent
  starts a new stream on a `Stale` that tells none (A4).

`N1-no-duplicates` is a control and is expected to pass: it is the broken
variant `H2-asof` on a network that never hands a request over twice and
never delays a reply, with no lying holder. Nothing is noticed there. It is the reason the
model's network does both: a reply that is late makes the agent send its
request again, and the hub then handles the same request twice, as with a
duplicate of the network.

### Guards the model cannot turn red

These are in the protocol. In the model each is covered by another guard
or defends against a state the model does not reach, so no broken variant
can show it. Those the code has are tested there alone; those of deltas
and heartbeats wait until these are built.

- **The checks repeated inside the committing transaction** (the epoch at
  commit time in H2.6 and H3.7, the assembly's snapshot at publication):
  one step of the model is one transaction.
- **H1.5, dropping the assembly of an older epoch.** A chunk must carry
  the active epoch and belong to the snapshot being assembled, whose
  identity includes the epoch.
- **Each condition of H1.6 alone.** A resume on another stream is stopped
  by H3.4; on another key generation by A7 and H3.5; outside the buffered
  range by the agent, which checks the resume point against its buffer
  and against what it sent (A4).
- **The agent's own check of the resume point.** `Hello` is one step, so
  the reply is never older than the buffer it was computed from.
- **H4.1 for the stream.** A heartbeat of another stream than the
  session's can only make the hub wait longer.
- **H5.2 alone,** as said above, and a pending binding: no certificate of
  a binding exists before its join.
- **A5, a new stream after a `Violation`** rather than the same one: the
  hub takes nothing but a snapshot either way. That the agent does not
  stop for good is shown (`A5-stops`).
- **A4 at `Resend`, and at `Ack` as distinct from `Duplicate`.** A
  `Resend` answers a delta that is ahead of the position, and an `Ack`
  tells the `seq` of its own delta: neither can tell a position beyond
  what the agent sent. The check is shown at `Session`, at a refused
  snapshot, at `Duplicate` and at `Alive`, each switched off alone
  (`A4-session`, `A4-stale`, `A4-ack`, `A4-alive`).
- **A8, the snapshot after an overflow while streaming.** Without it the
  next delta is ahead of the position and A6 leads to the same snapshot.
- **Alerts and the counting of refused claims** are not in the model.

## From model actions to transition names

The code does not use these names. On the hub the built transitions are
the calls `Hello` and `SnapshotChunk` (`internal/link`, `hello.go` and
`snapshot.go`), and on the agent `Hello` and `SendSnapshot`
(`internal/link/linkclient`); the rest wait for deltas and heartbeats.
`FuzzTheLink` drives the hub through them and holds each answer to its
own prediction; no test compares the state of the code with the state of
the model. The table and the states below read the model.

| Model action | Who | What it is |
|---|---|---|
| `OwnerAttach`, `OwnerDetach`, `OwnerReplace` | owner | H5 |
| `AgentRegister` | agent, hub | The join: a certificate of the current binding; the binding becomes active |
| `AgentConnect(a, heard)` | agent, hub | `Hello` and its reply. The hub side is `HubHello` (H1) |
| `AgentHeartbeat` | agent, hub | `Heartbeat` and its reply. The hub side is `HubHeartbeat` (H4) |
| `AgentStartSnapshot` | agent | A new snapshot of everything collected; its first chunk is sent |
| `AgentSendDelta` | agent | The next delta is sent |
| `AgentRetry` | agent | A chunk or a delta whose reply did not come is sent again |
| `AgentCollect` | agent | An observation is collected; a full buffer overflows (A8) |
| `AgentRestart` | agent | The pod restarts: a new stream, an empty buffer |
| `AgentKeyChange` | agent | The digest key changes: a new key generation and a snapshot |
| `NetFail` | network | The connection of an agent breaks |
| `Deliver(m, heard, again, delay)`, `m` a chunk | hub, agent | `HubSnapshotChunk` (H2); the last chunk publishes (`Publish`) |
| `Deliver(m, heard, again, delay)`, `m` a delta | hub, agent | `HubDelta` (H3); the commit is `Commit` |
| `LateReply` | agent | A reply that was on its way arrives, after later ones |
| `Retention` | hub | The history of a stream is deleted up to a position; the marks stay |
| `Tick` | hub | Half a session timeout passes |
| `HubCrash`, `HubRecover` | hub | The hub process dies and comes back |
| `HubSync` | hub | Only without durable commits: what is committed reaches the disk |
| `HubDatabaseLoss` | hub | H6 |
| `AdvSteal`, `AdvHello`, `AdvChunk`, `AdvDelta`, `AdvHeartbeat` | test | The holder of the key that lies |
| `React`, `OnSession` | agent | What the agent does with each reply (A1 to A8) |

The model's state:

| In the model | Meaning |
|---|---|
| `ag[a].id` | `Unregistered`, `Registered`, `Revoked` (after a `Revoked` reply), `Orphaned` (after an `Unknown` reply) |
| `ag[a].b`, `n` | The binding of the certificate; the incarnation: with the process they are the stream |
| `ag[a].conn`, `e` | `Disconnected` or `Connected` with an epoch |
| `ag[a].sync`, `asOf`, `chunk` | `NeedSnapshot`, `SendingSnapshot` (which snapshot, which chunk is awaited), `Streaming` |
| `ag[a].collected`, `lo`, `next` | The buffer holds the deltas `lo..collected`; `lo..next-1` are sent and not acknowledged |
| `ag[a].sent` | The highest position the agent ever sent on its stream (A4) |
| `ag[a].ovf`, `again` | The buffer overflowed and no completed snapshot covers it yet; it overflowed while the snapshot in hand was being sent (A8) |
| `db.att`, `b`, `revoked` | The attachment: `None`, `Pending`, `Active`, `Detached`; the binding; the bindings that were detached |
| `db.e`, `sst` | The active epoch and the stream its session belongs to |
| `sess` | The session timer, in memory: `Live`, `Idle` (one tick with nothing heard), `NoSession` |
| `db.view` | The committed stream, position and key generation, or none |
| `db.await` | Set after a `Violation`: nothing but a snapshot is taken |
| `db.asm`, `last` | The snapshot being assembled and how many chunks of it arrived; the snapshot published last |
| `db.win` | The (seq, hash) pairs remembered for the committed stream |
| `db.marks` | For every stream of the binding, the highest position ever committed for it. Not history: retention never deletes it |
| `db.log`, `gaps` | The history: the committed deltas with their hashes, and the gap markers. Retention deletes from it |
| `late` | The replies on their way to an agent, each with its request |
