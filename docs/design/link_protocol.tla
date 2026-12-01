--------------------------- MODULE link_protocol ---------------------------
(***************************************************************************)
(* The agent link: how the agent in a cluster reports observations to the  *)
(* hub.  One cluster, its hub record, the processes that hold the agent    *)
(* certificate of that cluster, and a holder of the same certificate that  *)
(* does not follow the protocol.                                           *)
(*                                                                         *)
(* The agent dials out.  Every message is an agent request and a hub       *)
(* reply.  Delivery is at least once; the hub applies requests             *)
(* idempotently.  The hub never commands: a reply may only ask for a       *)
(* snapshot.                                                               *)
(*                                                                         *)
(* How the model is cut:                                                   *)
(*                                                                         *)
(*  - One hub transition is one step, as one database transaction is.      *)
(*    A check "on receipt" and the same check "at commit" are therefore    *)
(*    one check here; telling them apart is the job of the tests of the    *)
(*    real code.                                                           *)
(*  - A chunk or a delta in flight is an element of net.  The hub handles  *)
(*    it at any later time, in any order, also after the agent has left    *)
(*    the connection it was sent on and also after a hub restart.  The     *)
(*    network may hand the same request to the hub again (MaxDup).  A      *)
(*    request that is never handled is a lost one.                         *)
(*  - The reply reaches the agent in the same step, or later, after the    *)
(*    replies to requests the hub handled afterwards (MaxLate), or never.  *)
(*    A reply counts only while the agent is on the connection and the     *)
(*    stream of its request.                                               *)
(*  - Hello and Heartbeat are sent and handled in one step.  A Hello that  *)
(*    the hub handles after the agent has given up on it is a Hello whose  *)
(*    reply is lost.                                                       *)
(*  - The lying holder keeps no state of its own.  Each of its requests    *)
(*    is sent and handled in one step, carries the active epoch, and may   *)
(*    name any stream it knows, any position and any sequence number.      *)
(*  - With Forget = TRUE the checker forgets what can change nothing any   *)
(*    more: a request that the hub will refuse whenever it arrives and     *)
(*    that no agent waits on, and the history and the mark of a stream     *)
(*    that is over.                                                        *)
(*    This only makes the state space smaller; with Forget = FALSE         *)
(*    nothing is forgotten.                                                *)
(*  - The session timeout is two ticks of a timer with no request of the   *)
(*    session between them.  There is no other clock: a tick, a network    *)
(*    failure and a crash may happen at any moment.                        *)
(*  - Random identifiers are tuples that cannot repeat: a stream is        *)
(*    (binding, process, incarnation), a snapshot is (stream, epoch,       *)
(*    asOf, key generation, declared reason, sender).                      *)
(*  - Retention deletes the history of any stream up to any position it   *)
(*    holds, at any moment (MaxRetention).  The marks are not history.     *)
(*  - The view and the payloads are abstract: the view is the position     *)
(*    (stream, seq) it reflects and the key generation of its digests; a   *)
(*    payload is the hash of what its sender observed.                     *)
(*                                                                         *)
(* README-link-protocol.md states the protocol, explains every property    *)
(* and maps the actions to the transition names of the implementation.     *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS
  Agents,         \* processes that hold the agent certificate and follow
                  \* the protocol
  Adv,            \* the holder of the certificate that does not
  None,           \* "no value"
  MaxBindings,    \* attaches the owner may make; 2 is one re-attach
  MaxStreams,     \* streams one process may run under one binding
  MaxRestarts,    \* pod restarts, together
  MaxSeq,         \* observations one stream may number
  Claimants,      \* agents that are bounded more tightly, to keep the
                  \* state space small: the second honest holders
  ClaimantSeq,    \* observations a stream of a claimant may number
  MaxClaims,      \* connection attempts of the claimants, together
  Chunks,         \* chunks of a snapshot
  MaxBuffer,      \* agent: collected and unacknowledged deltas kept
  MaxInflight,    \* agent: deltas sent and unacknowledged
  Window,         \* hub: remembered (seq, hash) of the committed stream
  MaxEpoch,       \* sessions one hub record may grant
  MaxKeyChanges,  \* changes of the digest key
  MaxDbLoss,      \* losses of the hub database
  MaxDetach,      \* detaches and replacements of the binding by the owner
  MaxCrashes,     \* hub crashes
  MaxNetFail,     \* broken connections; NoLimit for "any number"
  MaxLostReply,   \* replies lost on a connection that stays up
  MaxDup,         \* requests the network hands to the hub once more
  MaxLate,        \* replies that reach the agent late: after replies to
                  \* requests the hub handled afterwards
  MaxRetention,   \* times the retention deletes history
  MaxAdv,         \* requests of the lying holder
  MaxSteal,       \* streams of agents the lying holder gets to know
  AdvKeeps,       \* TRUE: the lying holder may also keep a session alive
                  \* with heartbeats, any number of times
  Counted,        \* the kinds of events that use up MaxFaults
  MaxFaults,      \* events of the counted kinds in one behaviour
  Routine,        \* the kinds of events that use up MaxRoutine
  MaxRoutine,     \* events of the routine kinds in one behaviour
  DurableCommit,  \* TRUE: a commit survives a hub crash
  Forget,         \* TRUE: the checker forgets what cannot matter any more
  CollectForever  \* TRUE: collection does not end at MaxSeq

NoLimit == -1

\* S10, a configuration invariant: a repeated delta is always still in the
\* hub's window.
ASSUME S10 == MaxInflight <= Window

VARIABLES
  ag,     \* the agents
  adv,    \* what the lying holder knows
  net,    \* requests in flight
  db,     \* the hub database
  disk,   \* what of the database survives a crash
  sess,   \* the hub's session timer, kept in memory
  late,   \* replies on their way to an agent, with their requests
  hubUp,  \* the hub process is running
  used,   \* how much of each bound is used up
  ackd,   \* deltas an agent holds an acknowledgement for
  audit   \* a check of every reply, grant and commit, made as it happens,
          \* and what the checks need to remember; no transition reads it

vars == <<ag, adv, net, db, disk, sess, late, hubUp, used, ackd, audit>>

Max(x, y) == IF x >= y THEN x ELSE y

Within(count, max) == max = NoLimit \/ count < max
Count(count, max) == IF max = NoLimit THEN count ELSE count + 1

\* An event of the kind what may still happen, and what is used up when it
\* does.
MayIn(u, what, max) ==
  /\ Within(u[what], max)
  /\ what \in Counted => Within(u.faults, MaxFaults)
  /\ what \in Routine => Within(u.routine, MaxRoutine)
SpendIn(u, what, max) ==
  [u EXCEPT ![what] = Count(@, max),
            !.faults = IF what \in Counted THEN Count(@, MaxFaults) ELSE @,
            !.routine = IF what \in Routine THEN Count(@, MaxRoutine) ELSE @]
May(what, max) == MayIn(used, what, max)
Spend(what, max) == SpendIn(used, what, max)

Legit == Agents \ Claimants
SeqLimit(a) == IF a \in Claimants THEN ClaimantSeq ELSE MaxSeq
KeyGens == 1..(1 + MaxKeyChanges)

----------------------------------------------------------------------------
(* The agent *)

\* A process that has just started under binding b: a new stream, nothing
\* collected, and a snapshot owed.
FreshAgent(b, kg) ==
  [id |-> "Registered", b |-> b, n |-> 1, kg |-> kg,
   conn |-> "Disconnected", e |-> 0,
   sync |-> "NeedSnapshot", asOf |-> 0, chunk |-> 0,
   collected |-> 0, lo |-> 1, next |-> 1, sent |-> 0,
   ovf |-> FALSE, again |-> FALSE]

\* The buffer holds the deltas lo..collected.  The deltas lo..next-1 are
\* sent and not acknowledged.  sent is the highest position the agent ever
\* put on the wire for its stream: a sequence number or the asOf of a
\* snapshot.  ovf: the buffer overflowed and no completed snapshot covers
\* it yet.  again: it overflowed while the snapshot in hand was being sent.

StreamOf(a, r) == <<r.b, a, r.n>>
Stream(a) == StreamOf(a, ag[a])

\* What a payload of a stream hashes to.  Two streams never observe the
\* same thing under the same number.
Hash(x) == <<"observed", x>>
AdvHash == <<"made up", <<>>>>

HelloMsg(a, r) ==
  [t |-> "Hello", by |-> a, b |-> r.b, st |-> StreamOf(a, r), kg |-> r.kg,
   lo |-> r.lo, hi |-> r.collected]
ChunkMsg(a, r) ==
  [t |-> "Chunk", by |-> a, b |-> r.b, st |-> StreamOf(a, r), kg |-> r.kg,
   e |-> r.e, asOf |-> r.asOf, i |-> r.chunk,
   why |-> IF r.ovf THEN "Overflow" ELSE "OutOfOrder"]
DeltaMsg(a, r, seq) ==
  [t |-> "Delta", by |-> a, b |-> r.b, st |-> StreamOf(a, r), kg |-> r.kg,
   e |-> r.e, seq |-> seq, h |-> Hash(StreamOf(a, r))]
HeartbeatMsg(a, r) ==
  [t |-> "Heartbeat", by |-> a, b |-> r.b, st |-> StreamOf(a, r), e |-> r.e]

\* The agent owes a snapshot.  The snapshot will reflect everything
\* collected, so the buffer is empty.
Resnap(r) ==
  [r EXCEPT !.sync = "NeedSnapshot", !.asOf = 0, !.chunk = 0,
            !.lo = r.collected + 1, !.next = r.collected + 1,
            !.ovf = r.ovf \/ r.again, !.again = FALSE]

\* The connection is gone.  What was sent and not acknowledged is sent
\* again in the next session.
Disconnected(r) ==
  [r EXCEPT !.conn = "Disconnected", !.e = 0, !.chunk = 0, !.next = r.lo]

\* The process gives its stream up and starts another: someone else wrote
\* on it.  It raises an alert; the alert is not modelled.
NewStream(r) == [FreshAgent(r.b, r.kg) EXCEPT !.n = r.n + 1]

Stopped(r, why) ==
  [FreshAgent(r.b, r.kg) EXCEPT !.id = why, !.n = r.n]

\* The hub's position on the agent's own stream is beyond everything the
\* agent ever sent.  Every reply that tells a position is held against
\* it before anything else is done with the reply: Session, a refused
\* snapshot, Ack, Duplicate, Resend and Alive.
Foreign(r, pos) == pos # None /\ pos > r.sent

OnSession(r, rep) ==
  LET c == [r EXCEPT !.conn = "Connected", !.e = rep.e] IN
  IF Foreign(r, rep.pos) THEN NewStream(r)
  ELSE IF rep.resume = "Deltas" /\ r.sync # "NeedSnapshot" /\ rep.pos + 1 >= r.lo
  THEN [c EXCEPT !.sync = "Streaming", !.asOf = 0, !.chunk = 0,
                 !.lo = rep.pos + 1, !.next = rep.pos + 1,
                 !.ovf = FALSE, !.again = FALSE]
  ELSE Resnap(c)

\* The chunk the agent is waiting on.
CurrentChunk(r, m) ==
  /\ r.sync = "SendingSnapshot"
  /\ r.asOf = m.asOf /\ r.kg = m.kg /\ r.chunk = m.i

\* What the agent does with the reply rep to its request m.  The agent is
\* on the connection and the stream of m; replies come in any order.
React(r, m, rep) ==
  CASE rep.t = "Unknown" -> Stopped(r, "Orphaned")
    [] rep.t = "Revoked" -> Stopped(r, "Revoked")
    [] rep.t \in {"Busy", "Fenced"} -> Disconnected(r)
    [] rep.t = "Violation" -> NewStream(r)
    [] rep.t = "Session" -> OnSession(r, rep)
    [] rep.t = "Alive" -> IF Foreign(r, rep.at) THEN NewStream(r) ELSE r
    [] rep.t = "ChunkAck" ->
         IF ~CurrentChunk(r, m) THEN r
         ELSE IF m.i < Chunks THEN [r EXCEPT !.chunk = m.i + 1]
         \* An overflow while the snapshot was sent: another one follows.
         ELSE IF r.again THEN Resnap(r)
         ELSE [r EXCEPT !.sync = "Streaming", !.asOf = 0, !.chunk = 0,
                        !.ovf = FALSE]
    [] rep.t = "NeedSnapshot" ->
         IF Foreign(r, rep.pos) THEN NewStream(r)
         ELSE IF m.t = "Chunk"
         THEN IF ~CurrentChunk(r, m) THEN r
              \* The hub holds the stream at a position and does not say
              \* which: the agent cannot know that it is its own.
              ELSE IF rep.why = "Stale" /\ rep.pos = None THEN NewStream(r)
              ELSE Resnap(r)
         ELSE IF r.sync = "Streaming" /\ r.kg = m.kg THEN Resnap(r) ELSE r
    [] rep.t = "Resend" ->
         IF Foreign(r, rep.from - 1) THEN NewStream(r)
         \* While streaming, everything below lo is acknowledged.  A from
         \* below lo is at or below an acknowledged position: the reply
         \* is an old one and is ignored.  Otherwise the buffer still
         \* holds from: it is sent again as any request whose reply did
         \* not come.
         ELSE r
    [] rep.t \in {"Ack", "Duplicate"} ->
         IF Foreign(r, rep.at) THEN NewStream(r)
         \* The hub commits in order, so everything up to seq is there.
         ELSE [r EXCEPT !.lo = Max(@, m.seq + 1), !.next = Max(@, m.seq + 1)]

\* The agent a with the record r is still on the connection it sent the
\* chunk or the delta m on.
OnConnection(a, r, m) ==
  /\ r.id = "Registered" /\ r.b = m.b /\ StreamOf(a, r) = m.st
  /\ r.conn = "Connected" /\ r.e = m.e

Awaits(m) == m.by \in Agents /\ OnConnection(m.by, ag[m.by], m)

\* A reply on its way counts only while the agent is on the connection of
\* its request.  The others are dropped.
Pending(replies, agents) ==
  {p \in replies : OnConnection(p.m.by, agents[p.m.by], p.m)}

----------------------------------------------------------------------------
(* The lying holder *)

\* It has the certificate of the active binding.  It can name a stream of
\* its own making and every stream it has got to know.
AdvStream(b) == <<b, Adv, 1>>
Known(b, seen) == {AdvStream(b)} \cup {x \in seen : x[1] = b}

----------------------------------------------------------------------------
(* What the checker may forget.  Bindings and epochs do not come back,     *)
(* unless a crash can undo commits; then nothing is forgotten.             *)

Forgetting == Forget /\ DurableCommit

\* The stream x can still be committed to: an agent runs it, or the hub
\* holds or assembles a view of it, or one of its chunks is in flight, or
\* the lying holder knows it and may still send.  Without any of these no
\* snapshot of x can be published any more, and without a snapshot no
\* delta of x is applied.
StreamOpen(x, agents, hub, requests, u, seen) ==
  \/ \E a \in Agents :
       agents[a].id = "Registered" /\ StreamOf(a, agents[a]) = x
  \/ hub.view # None /\ hub.view.st = x
  \/ hub.asm # None /\ hub.asm.snap.st = x
  \/ \E m \in requests : m.t = "Chunk" /\ m.st = x
  \/ /\ u.adv < MaxAdv
     /\ hub.att \in {"Pending", "Active"} /\ x[1] = hub.b
     /\ x \in Known(hub.b, seen)

\* A request in flight that can change nothing any more: no agent waits
\* for its reply, and the hub will refuse it whenever it arrives, because
\* its binding is no longer active, or its epoch is over, or it is a delta
\* of a stream that is over.
Dead(m, agents, hub, requests, u, seen) ==
  /\ ~OnConnection(m.by, agents[m.by], m)
  /\ \/ ~(hub.att = "Active" /\ hub.b = m.b)
     \/ m.e < hub.e
     \/ m.t = "Delta" /\ ~StreamOpen(m.st, agents, hub, requests, u, seen)

Gc(requests, agents, hub, u, seen) ==
  IF Forgetting
  THEN {m \in requests : ~Dead(m, agents, hub, requests, u, seen)}
  ELSE requests

\* The history and the mark of a stream that is over are never read
\* again: nothing is committed to that stream, and what was acknowledged
\* for it stays committed.
TrimLog(hub, agents, requests, u, seen) ==
  LET Open(x) == StreamOpen(x, agents, hub, requests, u, seen) IN
  IF Forgetting
  THEN [hub EXCEPT !.log = {en \in @ : Open(en.st)},
                   !.gaps = {g \in @ : Open(g.st)},
                   !.marks = {k \in @ : Open(k[1])}]
  ELSE hub

\* What the checks remember of a stream that is over.
TrimAudit(au, agents, hub, requests, u, seen) ==
  LET Open(x) == StreamOpen(x, agents, hub, requests, u, seen) IN
  IF Forgetting
  THEN [au EXCEPT !.done = {k \in @ : Open(k[1])},
                  !.high = {k \in @ : Open(k[1])},
                  !.cut = {k \in @ : Open(k[1])}]
  ELSE au

TrimAcks(acks, agents, hub, requests, u, seen) ==
  IF Forgetting
  THEN {k \in acks : StreamOpen(k[1], agents, hub, requests, u, seen)}
  ELSE acks

----------------------------------------------------------------------------
(* The hub, per cluster.  Each handler is one database transaction. *)

EmptyDb ==
  [att |-> "None", b |-> 0, revoked |-> {}, e |-> 0, sst |-> None,
   view |-> None, await |-> None, asm |-> None, last |-> None,
   win |-> {}, marks |-> {}, log |-> {}, gaps |-> {}]

\* att, b, revoked: the attachment and its binding.  e: the active epoch.
\* sst: the stream of the Hello that was given the active epoch.  view:
\* the committed position and the key generation of its digests.  await:
\* why nothing but a snapshot is taken.  asm: the snapshot being
\* assembled.  last: the snapshot published last.  win: the dedup window.
\* marks: for every stream of the binding, the highest position ever
\* committed for it.  log, gaps: the history.  Retention deletes history;
\* it never touches the marks.  The marks of a binding that was detached
\* are not modelled: nothing of such a binding is taken.

Out(d, s, rep, au) == [db |-> d, sess |-> s, rep |-> rep, audit |-> au]

\* Every request is first held against the binding of its certificate.
BindingActive(b) == db.att = "Active" /\ b = db.b

Refuse(m) ==
  Out(db, sess,
      [t |-> IF m.b \in db.revoked THEN "Revoked" ELSE "Unknown"], audit)

Fenced == Out(db, sess, [t |-> "Fenced"], audit)

\* The highest of the positions that the set of (stream, position) pairs
\* holds for the stream x, or -1.
Top(pairs, x) ==
  LET seqs == {k[2] : k \in {q \in pairs : q[1] = x}}
  IN IF seqs = {} THEN -1 ELSE CHOOSE s \in seqs : \A o \in seqs : o <= s

\* The same set with the position p entered for x: one pair for a stream,
\* the highest.
Raise(pairs, x, p) ==
  {k \in pairs : k[1] # x} \cup {<<x, Max(p, Top(pairs, x))>>}

\* The mark of the stream x: the highest position ever committed for it
\* under this binding, by a snapshot or by a delta, or -1.
Mark(x) == Top(db.marks, x)

\* H1
HubHello(m) ==
  IF ~BindingActive(m.b) THEN Refuse(m)
  \* A live session is not taken from the stream that holds it.  The
  \* stream that holds it takes it over at once.
  ELSE IF sess # "NoSession" /\ db.sst # m.st
    THEN Out(db, sess, [t |-> "Busy"], audit)
  ELSE
    LET e == db.e + 1
        v == db.view
        same == v # None /\ v.st = m.st
        resume ==
          /\ same /\ db.await = None /\ v.kg = m.kg
          /\ v.seq \in (m.lo - 1)..m.hi
    IN Out([db EXCEPT !.e = e, !.sst = m.st, !.asm = None], "Live",
           \* A Hello of another stream learns nothing about the hub's.
           [t |-> "Session", e |-> e,
            resume |-> IF resume THEN "Deltas" ELSE "Snapshot",
            pos |-> IF same THEN v.seq ELSE None,
            hub |-> IF same THEN v.st ELSE None],
           [audit EXCEPT
              !.s1 = @ /\ e > audit.maxe,
              !.maxe = Max(@, e),
              !.s14 = @ /\ (db.sst = None \/ db.sst = m.st \/ audit.ticks >= 2),
              !.ticks = 0])

NoStream == <<>>

\* H2, the last step: publish the assembled snapshot.
Publish(m, snap, parts, got) ==
  LET prev == db.view
      new == [st |-> snap.st, seq |-> snap.asOf, kg |-> snap.kg]
      why ==
        IF prev = None THEN "NoPreviousView"
        ELSE IF db.await # None THEN db.await
        ELSE IF prev.st # new.st THEN "NewStream"
        ELSE IF prev.kg # new.kg THEN "KeyChanged"
        ELSE IF prev.seq # new.seq THEN snap.why
        ELSE None
      gaps ==
        IF why = None THEN {}
        ELSE {[fst |-> IF prev = None THEN NoStream ELSE prev.st,
               fseq |-> IF prev = None THEN 0 ELSE prev.seq,
               st |-> new.st, seq |-> new.seq, why |-> why]}
      \* The objects of the old view are held against the snapshot only
      \* when both carry digests of one key generation.
      compares == prev # None /\ prev.kg = new.kg
      \* The same decisions, made again from the request and the state.
      expected ==
        IF prev = None THEN "NoPreviousView"
        ELSE IF audit.viol THEN "Violation"
        ELSE IF prev.st # new.st THEN "NewStream"
        ELSE IF prev.kg # new.kg THEN "KeyChanged"
        ELSE IF prev.seq # new.seq THEN m.why
        ELSE None
  IN Out([db EXCEPT !.view = new, !.asm = None, !.win = {}, !.last = snap,
                    !.await = None, !.gaps = @ \cup gaps,
                    !.marks = Raise(@, new.st, new.seq)],
         "Live", [t |-> "ChunkAck", i |-> m.i],
         [audit EXCEPT
            !.s1 = @ /\ m.e = db.e /\ m.b = db.b /\ db.att = "Active",
            !.s2 = @ /\ \A p \in parts : p.e = db.e,
            !.s3 = @ /\ Cardinality(parts) = 1,
            !.s4 = @ /\ got + 1 = Chunks /\ m.i = Chunks,
            !.s5 = @ /\ IF expected = None THEN gaps = {}
                        ELSE \E g \in gaps :
                               /\ g.st = new.st /\ g.seq = new.seq
                               /\ g.why = expected
                               /\ prev # None =>
                                    g.fst = prev.st /\ g.fseq = prev.seq,
            !.s6 = @ /\ (compares => prev.kg = new.kg),
            !.s12 = @ /\ m.st = db.sst,
            !.viol = FALSE,
            !.high = Raise(@, new.st, new.seq),
            !.view = new])

SnapOf(m) ==
  [st |-> m.st, e |-> m.e, asOf |-> m.asOf, kg |-> m.kg, why |-> m.why,
   by |-> m.by]

\* H2
HubSnapshotChunk(m) ==
  LET snap == SnapOf(m)
      v == db.view
      \* How many chunks of this snapshot the assembly holds.
      got == IF db.asm # None /\ db.asm.snap = snap THEN db.asm.got ELSE 0
      parts ==
        IF m.i = 1 \/ db.asm = None THEN {snap} ELSE db.asm.parts \cup {snap}
  IN
  IF ~BindingActive(m.b) THEN Refuse(m)
  ELSE IF m.e # db.e THEN Fenced
  \* A session belongs to the stream of its Hello.
  ELSE IF db.sst # m.st THEN Fenced
  \* Every chunk of the snapshot published last is acknowledged again,
  \* and no assembly is opened for it.
  ELSE IF snap = db.last
    THEN Out(db, "Live", [t |-> "ChunkAck", i |-> m.i], audit)
  \* A snapshot cannot take a stream back: not the committed stream, and
  \* not a stream the view has left, whatever the history still holds.
  \* The sender named the stream, so it is told the mark of that stream.
  ELSE IF m.asOf < Mark(m.st)
    THEN Out(db, "Live",
             [t |-> "NeedSnapshot", why |-> "Stale", pos |-> Mark(m.st)],
             audit)
  \* The first chunk opens an assembly; the others come in order.
  ELSE IF ~(m.i = 1 \/ m.i = got + 1)
    THEN Out(db, "Live",
             [t |-> "NeedSnapshot", why |-> "ChunkOrder", pos |-> None],
             audit)
  ELSE IF m.i < Chunks
    THEN Out([db EXCEPT !.asm = [snap |-> snap, got |-> m.i, parts |-> parts]],
             "Live", [t |-> "ChunkAck", i |-> m.i], audit)
  ELSE Publish(m, snap, parts, IF m.i = 1 THEN 0 ELSE got)

\* H3, the commit: apply the next delta.
Commit(m) ==
  LET v == db.view
      entry == [st |-> m.st, seq |-> m.seq, h |-> m.h]
      new == [v EXCEPT !.seq = m.seq]
      next == v.st = m.st /\ m.seq = v.seq + 1
  IN Out([db EXCEPT
            !.view = new,
            !.win = {w \in @ : w.seq > m.seq - Window}
                      \cup {[seq |-> m.seq, h |-> m.h]},
            !.marks = Raise(@, m.st, m.seq),
            !.log = @ \cup {entry}],
         "Live", [t |-> "Ack", seq |-> m.seq, at |-> m.seq],
         [audit EXCEPT
            !.s1 = @ /\ m.e = db.e /\ m.b = db.b /\ db.att = "Active",
            !.s2 = @ /\ m.e = db.e,
            !.s4 = @ /\ next,
            !.s6 = @ /\ m.kg = v.kg,
            !.s8 = @ /\ ~audit.viol
                     /\ ~\E k \in audit.done : k[1] = m.st /\ k[2] = m.seq,
            !.s12 = @ /\ m.st = db.sst,
            !.done = @ \cup {<<m.st, m.seq, m.h>>},
            !.high = Raise(@, m.st, m.seq),
            !.view = new])

\* H3
HubDelta(m) ==
  LET v == db.view IN
  IF ~BindingActive(m.b) THEN Refuse(m)
  ELSE IF m.e # db.e THEN Fenced
  ELSE IF db.sst # m.st THEN Fenced
  \* After a second payload nothing but a snapshot is taken.
  ELSE IF db.await # None
    THEN Out(db, "Live",
             [t |-> "NeedSnapshot", why |-> db.await, pos |-> None], audit)
  ELSE IF v = None \/ v.st # m.st
    THEN Out(db, "Live",
             [t |-> "NeedSnapshot", why |-> "UnknownStream", pos |-> None],
             audit)
  ELSE IF m.kg # v.kg
    THEN Out(db, "Live",
             [t |-> "NeedSnapshot", why |-> "KeyChanged", pos |-> None],
             audit)
  ELSE IF m.seq <= v.seq
    THEN IF \E w \in db.win : w.seq = m.seq /\ w.h # m.h
         \* A second payload.  The session is closed by ending its epoch,
         \* and the view is not continued.
         THEN Out([db EXCEPT !.e = @ + 1, !.sst = None, !.asm = None,
                             !.await = "Violation"],
                  "NoSession", [t |-> "Violation"],
                  [audit EXCEPT
                     !.s8 = @ /\ \E k \in audit.done :
                                   k[1] = m.st /\ k[2] = m.seq /\ k[3] # m.h,
                     !.viol = TRUE, !.violE = m.e])
         ELSE Out(db, "Live",
                  [t |-> "Duplicate", pos |-> \E w \in db.win : w.seq = m.seq,
                   at |-> v.seq],
                  audit)
  ELSE IF m.seq = v.seq + 1
    THEN Commit(m)
  \* Ahead of the committed position: the agent is told where to go on.
  ELSE Out(db, "Live", [t |-> "Resend", from |-> v.seq + 1], audit)

\* H4
HubHeartbeat(m) ==
  IF ~BindingActive(m.b) THEN Refuse(m)
  ELSE IF m.e # db.e THEN Fenced
  ELSE IF db.sst # m.st THEN Fenced
  ELSE Out(db, "Live",
           [t |-> "Alive",
            at |-> IF db.view # None /\ db.view.st = m.st
                   THEN db.view.seq ELSE None],
           audit)

\* The reply is no refusal of the request as such.
Taken(rep) == rep.t \notin {"Unknown", "Revoked", "Fenced", "Busy"}

\* What is checked of every reply, whatever the request, from the request
\* and the state before it.
Checked(m, out) ==
  [out EXCEPT !.audit =
     [@ EXCEPT
        \* S7: a binding that is not the active one gets nothing.
        !.s7 = @ /\ (out.rep.t \notin {"Unknown", "Revoked"}
                       => db.att = "Active" /\ m.b = db.b),
        \* S8: the session that saw a second payload takes nothing more.
        !.s8 = @ /\ ~(/\ m.t # "Hello" /\ audit.violE # 0
                      /\ m.e = audit.violE /\ Taken(out.rep)
                      /\ out.rep.t # "Violation"),
        \* S11: a detached binding gets nothing, and only a detached
        \* binding is called revoked.
        !.s11 = @ /\ (m.b \in audit.detached
                        => out.rep.t \in {"Unknown", "Revoked"})
                  /\ (out.rep.t = "Revoked" => m.b \in audit.detached),
        \* S16: a refusal changes nothing: not the record, not the timer.
        !.s16 = @ /\ (~Taken(out.rep) => out.db = db /\ out.sess = sess),
        \* A request of the session is heard.
        !.ticks = IF /\ m.t # "Hello" /\ db.att = "Active" /\ m.b = db.b
                     /\ m.e = db.e /\ m.st = db.sst
                     /\ out.rep.t # "Violation"
                  THEN 0 ELSE @]]

Handle(m) ==
  Checked(m,
    CASE m.t = "Hello" -> HubHello(m)
      [] m.t = "Chunk" -> HubSnapshotChunk(m)
      [] m.t = "Delta" -> HubDelta(m)
      [] m.t = "Heartbeat" -> HubHeartbeat(m))

\* The reply tells the agent that this delta is in the committed history.
Acknowledges(rep) == rep.t = "Ack" \/ (rep.t = "Duplicate" /\ rep.pos)

\* What the agent with the record r then holds as acknowledged: the delta
\* number seq of the stream it runs, with the payload it observed there.
Acked(a, r, seq) == <<StreamOf(a, r), seq, Hash(StreamOf(a, r))>>

\* The hub could go on from the buffer of the agent record r of stream x.
Resumable(x, r, hub) ==
  /\ hub.view # None /\ hub.view.st = x /\ hub.view.kg = r.kg
  /\ hub.await = None
  /\ hub.view.seq \in (r.lo - 1)..r.collected

\* The position a reply tells, as the checks read it.
Tells(rep) ==
  IF rep.t \in {"Session", "NeedSnapshot"} THEN rep.pos
  ELSE IF rep.t \in {"Ack", "Duplicate", "Alive"} THEN rep.at
  ELSE IF rep.t = "Resend" THEN rep.from - 1
  ELSE None

\* What is checked of the agent when the reply rep changes its record from
\* old to new.
AgentChecked(au, x, old, new, hub, rep) ==
  [au EXCEPT
     \* S9: a position of the hub is never taken as delivery of something
     \* the agent did not send, and a reply that tells a position beyond
     \* everything the agent sent ends the stream, whatever the reply is.
     !.s9 = @ /\ (/\ new.id = "Registered" /\ new.n = old.n
                   /\ new.sync # "NeedSnapshot"
                   => new.lo - 1 <= Max(old.sent, old.lo - 1))
              /\ (Tells(rep) # None /\ Tells(rep) > old.sent
                   => new.id = "Registered" /\ new.n = old.n + 1),
     \* S15: the agent is not made to send a snapshot while the hub could
     \* go on from its buffer.
     !.s15 = @ /\ ~(/\ new.id = "Registered" /\ new.n = old.n
                    /\ new.sync = "NeedSnapshot" /\ old.sync # "NeedSnapshot"
                    /\ ~old.again
                    /\ Resumable(x, old, hub))]

\* The hub handles the chunk or the delta m.  heard: the reply is not
\* lost.  again: the network keeps a copy and will hand it over once more.
\* delay: the reply is on its way and arrives later, see LateReply.
Deliver(m, heard, again, delay) ==
  /\ hubUp
  /\ m \in net
  /\ heard \/ (Awaits(m) /\ May("lostReply", MaxLostReply))
  /\ delay => heard /\ Awaits(m)
  /\ LET out == Handle(m)
         a == m.by
         reacts == heard /\ Awaits(m) /\ ~delay
         r == IF reacts THEN React(ag[a], m, out.rep) ELSE ag[a]
         nextChunk ==
           IF reacts /\ r.sync = "SendingSnapshot" /\ r.chunk # ag[a].chunk
           THEN {ChunkMsg(a, r)} ELSE {}
         acks == IF reacts /\ Acknowledges(out.rep)
                 THEN ackd \cup {Acked(a, ag[a], m.seq)} ELSE ackd
         u0 == IF heard THEN used ELSE Spend("lostReply", MaxLostReply)
         u1 == IF again THEN SpendIn(u0, "dup", MaxDup) ELSE u0
         u == IF delay THEN SpendIn(u1, "late", MaxLate) ELSE u1
         checked ==
           IF reacts
           THEN AgentChecked(out.audit, m.st, ag[a], r, out.db, out.rep)
           ELSE out.audit
         waiting == IF delay
                    THEN late \cup {[m |-> m, rep |-> out.rep, old |-> FALSE]}
                    ELSE late
     IN /\ again => MayIn(u0, "dup", MaxDup)
        /\ delay => MayIn(u1, "late", MaxLate)
        /\ out.db.e <= MaxEpoch
        /\ r.n <= MaxStreams
        /\ sess' = out.sess
        /\ ag' = [ag EXCEPT ![a] = r]
        /\ used' = u
        /\ net' = Gc((IF again THEN net ELSE net \ {m}) \cup nextChunk,
                     ag', out.db, u, adv.seen)
        /\ db' = TrimLog(out.db, ag', net', u, adv.seen)
        /\ disk' = IF DurableCommit THEN db' ELSE disk
        /\ ackd' = TrimAcks(acks, ag', db', net', u, adv.seen)
        /\ audit' = TrimAudit(checked, ag', out.db, net', u, adv.seen)
        /\ late' = Pending(waiting, ag')
  /\ UNCHANGED <<adv, hubUp>>

\* A reply that was on its way reaches the agent, after the replies to
\* requests the hub handled later.  old: the store that gave the reply has
\* been lost since; its acknowledgement promises nothing any more.
LateReply(p) ==
  LET a == p.m.by
      r == ag[a]
      r2 == React(r, p.m, p.rep)
      nextChunk ==
        IF r2.sync = "SendingSnapshot" /\ r2.chunk # r.chunk
        THEN {ChunkMsg(a, r2)} ELSE {}
      acks == IF ~p.old /\ Acknowledges(p.rep)
              THEN ackd \cup {Acked(a, r, p.m.seq)} ELSE ackd
  IN
  /\ p \in late
  /\ OnConnection(a, r, p.m)
  /\ r2.n <= MaxStreams
  /\ ag' = [ag EXCEPT ![a] = r2]
  /\ net' = Gc(net \cup nextChunk, ag', db, used, adv.seen)
  /\ late' = Pending(late \ {p}, ag')
  /\ ackd' = acks
  /\ audit' = AgentChecked(audit, p.m.st, r, r2, db, p.rep)
  /\ UNCHANGED <<adv, db, disk, sess, hubUp, used>>

\* The positions the history holds for the stream x.
HistoryOf(x) ==
  {en.seq : en \in {l \in db.log : l.st = x}}
    \cup {g.seq : g \in {k \in db.gaps : k.st = x}}

\* Retention: the history of the stream x is deleted up to the position
\* p, deltas and gap markers alike.  Any stream, the committed one too, at
\* any moment.  The marks stay.
Retention(x, p) ==
  /\ hubUp
  /\ May("retention", MaxRetention)
  /\ p \in HistoryOf(x)
  /\ LET d == [db EXCEPT
                 !.log = {en \in @ : ~(en.st = x /\ en.seq <= p)},
                 !.gaps = {g \in @ : ~(g.st = x /\ g.seq <= p)}]
     IN db' = d /\ disk' = (IF DurableCommit THEN d ELSE disk)
  /\ used' = Spend("retention", MaxRetention)
  /\ audit' = [audit EXCEPT !.cut = Raise(@, x, p)]
  /\ UNCHANGED <<ag, adv, net, sess, late, hubUp, ackd>>

\* The session timer.  Two ticks with no request of the session between
\* them are the session timeout.
Tick ==
  /\ hubUp /\ sess # "NoSession"
  /\ sess' = IF sess = "Live" THEN "Idle" ELSE "NoSession"
  /\ audit' = [audit EXCEPT !.ticks = IF @ < 2 THEN @ + 1 ELSE @]
  /\ UNCHANGED <<ag, adv, net, db, disk, late, hubUp, used, ackd>>

\* The hub process dies.  Its connections die with it; what was in flight
\* on them may still arrive after it is back.  Without durable commits the
\* database falls back to what had reached the disk.
HubCrash ==
  /\ hubUp /\ May("crash", MaxCrashes)
  /\ hubUp' = FALSE
  /\ sess' = "NoSession"
  /\ db' = disk
  /\ ag' = [a \in Agents |->
              IF ag[a].conn = "Disconnected" THEN ag[a] ELSE Disconnected(ag[a])]
  /\ used' = Spend("crash", MaxCrashes)
  /\ net' = Gc(net, ag', db', used', adv.seen)
  /\ audit' = [audit EXCEPT !.ticks = 2]
  /\ late' = Pending(late, ag')
  /\ UNCHANGED <<adv, disk, ackd>>

HubRecover ==
  /\ ~hubUp
  /\ hubUp' = TRUE
  /\ UNCHANGED <<ag, adv, net, db, disk, sess, late, used, ackd, audit>>

\* Without durable commits: what is committed reaches the disk later.
HubSync ==
  /\ ~DurableCommit /\ hubUp /\ disk # db
  /\ disk' = db
  /\ UNCHANGED <<ag, adv, net, db, sess, late, hubUp, used, ackd, audit>>

\* H6.  Acknowledgements of the lost store promise nothing any more, those
\* on their way included.  The new record knows nothing of the epochs of
\* the lost one, and its bindings do not come back: nothing can be held
\* against what the lost one committed.
HubDatabaseLoss ==
  /\ May("dbLoss", MaxDbLoss)
  /\ db' = EmptyDb /\ disk' = EmptyDb
  /\ sess' = "NoSession"
  /\ ackd' = {}
  /\ audit' = [audit EXCEPT !.view = None, !.maxe = 0, !.viol = FALSE,
                            !.violE = 0, !.ticks = 2,
                            !.done = {}, !.high = {}, !.cut = {}]
  /\ used' = Spend("dbLoss", MaxDbLoss)
  /\ net' = Gc(net, ag, db', used', adv.seen)
  /\ late' = {[p EXCEPT !.old = TRUE] : p \in late}
  /\ UNCHANGED <<ag, adv, hubUp>>

----------------------------------------------------------------------------
(* The owner *)

\* H5: attach.  A new binding, with no marks yet.  The epoch of the
\* cluster goes on.
OwnerAttach ==
  /\ hubUp
  /\ db.att \in {"None", "Detached"}
  /\ used.bind < MaxBindings
  /\ LET d == [db EXCEPT !.att = "Pending", !.b = used.bind + 1,
                         !.sst = None, !.asm = None, !.win = {},
                         !.marks = {}]
     IN db' = d /\ disk' = (IF DurableCommit THEN d ELSE disk)
  /\ used' = [used EXCEPT !.bind = @ + 1]
  /\ UNCHANGED <<ag, adv, net, sess, late, hubUp, ackd, audit>>

\* What a detach does to the record: the binding is refused from now on,
\* whatever its epoch, and its session is closed.
Detached(hub) ==
  [hub EXCEPT !.att = "Detached", !.revoked = @ \cup {hub.b},
              !.e = @ + 1, !.sst = None, !.asm = None, !.win = {}]

\* H5: detach.
OwnerDetach ==
  /\ hubUp
  /\ db.att \in {"Pending", "Active"}
  /\ db.e < MaxEpoch
  /\ May("detach", MaxDetach)
  /\ LET d == Detached(db)
     IN db' = d /\ disk' = (IF DurableCommit THEN d ELSE disk)
  /\ sess' = "NoSession"
  /\ used' = Spend("detach", MaxDetach)
  /\ net' = Gc(net, ag, db', used', adv.seen)
  /\ audit' = [audit EXCEPT !.detached = @ \cup {db.b}]
  /\ UNCHANGED <<ag, adv, late, hubUp, ackd>>

\* H5: attach again while attached.  The binding is replaced: the old one
\* is detached and a new one is made in one transaction.
OwnerReplace ==
  /\ hubUp
  /\ db.att \in {"Pending", "Active"}
  /\ db.e < MaxEpoch
  /\ used.bind < MaxBindings
  /\ May("detach", MaxDetach)
  /\ LET d == [Detached(db) EXCEPT !.att = "Pending", !.b = used.bind + 1,
                                   !.marks = {}]
     IN db' = d /\ disk' = (IF DurableCommit THEN d ELSE disk)
  /\ sess' = "NoSession"
  /\ used' = [Spend("detach", MaxDetach) EXCEPT !.bind = @ + 1]
  /\ net' = Gc(net, ag, db', used', adv.seen)
  /\ audit' = [audit EXCEPT !.detached = @ \cup {db.b}]
  /\ UNCHANGED <<ag, adv, late, hubUp, ackd>>

\* A process gets the certificate of the current binding: the join of the
\* first agent, or a second holder of the same key.
AgentRegister(a) ==
  /\ hubUp
  /\ db.att \in {"Pending", "Active"}
  /\ ag[a].id # "Registered" \/ ag[a].b # db.b
  /\ ag' = [ag EXCEPT ![a] = FreshAgent(db.b, ag[a].kg)]
  /\ LET d == [db EXCEPT !.att = "Active"]
     IN db' = d /\ disk' = (IF DurableCommit THEN d ELSE disk)
  /\ net' = Gc(net, ag', db', used, adv.seen)
  /\ late' = Pending(late, ag')
  /\ UNCHANGED <<adv, sess, hubUp, used, ackd, audit>>

----------------------------------------------------------------------------
(* The agent's own steps *)

\* Hello and its reply.  A Busy reply must change nothing; then it is no
\* step.  One that changes the record, the timer or a check is a step.
AgentConnect(a, heard) ==
  LET r == ag[a]
      m == HelloMsg(a, r)
      out == Handle(m)
      r2 == IF heard THEN React(r, m, out.rep) ELSE r
      u0 == IF heard THEN used ELSE Spend("lostReply", MaxLostReply)
      u == [u0 EXCEPT !.claims = IF a \in Claimants THEN Count(@, MaxClaims) ELSE @]
  IN
  /\ hubUp
  /\ r.id = "Registered" /\ r.conn = "Disconnected"
  /\ a \in Claimants => Within(used.claims, MaxClaims)
  /\ heard \/ May("lostReply", MaxLostReply)
  /\ out.db.e <= MaxEpoch
  /\ r2.n <= MaxStreams
  /\ r2 # r \/ out.db # db \/ out.sess # sess \/ out.audit # audit
  /\ sess' = out.sess
  /\ ag' = [ag EXCEPT ![a] = r2]
  /\ used' = u
  /\ net' = Gc(net, ag', out.db, u, adv.seen)
  /\ db' = TrimLog(out.db, ag', net', u, adv.seen)
  /\ disk' = (IF DurableCommit THEN db' ELSE disk)
  /\ ackd' = TrimAcks(ackd, ag', db', net', u, adv.seen)
  /\ audit' = TrimAudit(IF heard
                        THEN AgentChecked(out.audit, m.st, r, r2, out.db,
                                          out.rep)
                        ELSE out.audit,
                        ag', out.db, net', u, adv.seen)
  /\ late' = Pending(late, ag')
  /\ UNCHANGED <<adv, hubUp>>

\* Heartbeat and its reply.  It matters when it is heard by the session
\* timer or tells the agent that it is fenced or refused.
AgentHeartbeat(a) ==
  LET r == ag[a]
      m == HeartbeatMsg(a, r)
      out == Handle(m)
      r2 == React(r, m, out.rep)
  IN
  /\ hubUp
  /\ r.id = "Registered" /\ r.conn = "Connected"
  /\ r2.n <= MaxStreams
  /\ r2 # r \/ out.db # db \/ out.sess # sess \/ out.audit # audit
  /\ sess' = out.sess
  /\ audit' = AgentChecked(out.audit, m.st, r, r2, out.db, out.rep)
  /\ ag' = [ag EXCEPT ![a] = r2]
  /\ net' = Gc(net, ag', out.db, used, adv.seen)
  /\ db' = out.db
  /\ disk' = (IF DurableCommit THEN db' ELSE disk)
  /\ late' = Pending(late, ag')
  /\ UNCHANGED <<adv, hubUp, used, ackd>>

\* The chunk or the deltas the agent waits on and that are no longer in
\* flight.
Due(a) ==
  LET r == ag[a] IN
  IF r.id # "Registered" \/ r.conn # "Connected" THEN {}
  ELSE IF r.sync = "SendingSnapshot" THEN {ChunkMsg(a, r)} \ net
  ELSE IF r.sync = "Streaming"
    THEN {DeltaMsg(a, r, s) : s \in r.lo..(r.next - 1)} \ net
  ELSE {}

\* A request timed out: send it again on the same connection.
AgentRetry(a) ==
  /\ Due(a) # {}
  /\ net' = net \cup Due(a)
  /\ UNCHANGED <<ag, adv, db, disk, sess, late, hubUp, used, ackd, audit>>

\* A new snapshot of everything collected so far; its first chunk.
AgentStartSnapshot(a) ==
  LET r == ag[a]
      s == [r EXCEPT !.sync = "SendingSnapshot", !.asOf = r.collected,
                     !.chunk = 1,
                     !.lo = r.collected + 1, !.next = r.collected + 1,
                     !.sent = Max(@, r.collected), !.again = FALSE]
  IN
  /\ r.id = "Registered" /\ r.conn = "Connected" /\ r.sync = "NeedSnapshot"
  /\ ag' = [ag EXCEPT ![a] = s]
  /\ net' = net \cup {ChunkMsg(a, s)}
  /\ UNCHANGED <<adv, db, disk, sess, late, hubUp, used, ackd, audit>>

AgentSendDelta(a) ==
  LET r == ag[a] IN
  /\ r.id = "Registered" /\ r.conn = "Connected" /\ r.sync = "Streaming"
  /\ r.next <= r.collected
  /\ r.next - r.lo < MaxInflight
  /\ ag' = [ag EXCEPT ![a].next = @ + 1, ![a].sent = Max(@, r.next)]
  /\ net' = net \cup {DeltaMsg(a, r, r.next)}
  /\ UNCHANGED <<adv, db, disk, sess, late, hubUp, used, ackd, audit>>

\* The buffer of the record r overflows.  While streaming the agent owes
\* a snapshot.  While a snapshot is being sent it is not started again:
\* it completes, and another follows.
Overflowed(r) ==
  IF r.sync = "SendingSnapshot"
  THEN [r EXCEPT !.lo = r.collected + 1, !.next = r.collected + 1,
                 !.again = TRUE]
  ELSE Resnap([r EXCEPT !.ovf = (r.sync = "Streaming") \/ @])

\* Collection never stops.  A full buffer overflows.  With CollectForever
\* an observation beyond the last number of the model is one that the
\* buffer had no room for.
AgentCollect(a) ==
  LET r == ag[a]
      c == [r EXCEPT !.collected = @ + 1]
      full == r.collected - r.lo + 1 >= MaxBuffer
      new == IF r.collected < SeqLimit(a)
             THEN IF r.sync = "NeedSnapshot" \/ full THEN Overflowed(c) ELSE c
             ELSE Overflowed(r)
  IN
  /\ r.id = "Registered"
  /\ r.collected < SeqLimit(a) \/ CollectForever
  /\ new # r
  /\ ag' = [ag EXCEPT ![a] = new]
  /\ UNCHANGED <<adv, net, db, disk, sess, late, hubUp, used, ackd, audit>>

\* The pod restarts: a new stream, an empty buffer.
AgentRestart(a) ==
  LET r == ag[a] IN
  /\ r.id = "Registered" /\ r.n < MaxStreams
  /\ a \in Legit
  /\ May("restart", MaxRestarts)
  /\ ag' = [ag EXCEPT ![a] = NewStream(r)]
  /\ used' = Spend("restart", MaxRestarts)
  /\ net' = Gc(net, ag', db, used', adv.seen)
  /\ late' = Pending(late, ag')
  /\ UNCHANGED <<adv, db, disk, sess, hubUp, ackd, audit>>

\* The digest key changes: digests of the old key say nothing any more.
AgentKeyChange(a) ==
  LET r == ag[a] IN
  /\ r.id = "Registered"
  /\ May("key", MaxKeyChanges)
  /\ ag' = [ag EXCEPT ![a] = Resnap([r EXCEPT !.kg = @ + 1])]
  /\ used' = Spend("key", MaxKeyChanges)
  /\ UNCHANGED <<adv, net, db, disk, sess, late, hubUp, ackd, audit>>

\* The connection breaks.  What was sent on it may still reach the hub.
NetFail(a) ==
  /\ ag[a].conn # "Disconnected"
  /\ Within(used.netFail, MaxNetFail)
  /\ ag' = [ag EXCEPT ![a] = Disconnected(@)]
  /\ used' = [used EXCEPT !.netFail = Count(@, MaxNetFail)]
  /\ net' = Gc(net, ag', db, used', adv.seen)
  /\ late' = Pending(late, ag')
  /\ UNCHANGED <<adv, db, disk, sess, hubUp, ackd, audit>>

----------------------------------------------------------------------------
(* The lying holder's steps *)

\* It gets to know the stream an agent runs: from the memory of the pod
\* it took the key from, for example.
AdvSteal(a) ==
  /\ ag[a].id = "Registered"
  /\ Stream(a) \notin adv.seen
  /\ May("steal", MaxSteal)
  /\ adv' = [adv EXCEPT !.seen = @ \cup {Stream(a)}]
  /\ audit' = [audit EXCEPT !.stolen = @ \cup {Stream(a)}]
  /\ used' = Spend("steal", MaxSteal)
  /\ UNCHANGED <<ag, net, db, disk, sess, late, hubUp, ackd>>

\* One request of the lying holder, sent and handled.  It learns what the
\* reply names.
AdvRequest(m) ==
  LET out == Handle(m)
      learnt == IF out.rep.t = "Session" /\ out.rep.hub # None
                THEN {out.rep.hub} ELSE {}
  IN
  /\ hubUp /\ db.att = "Active"
  /\ May("adv", MaxAdv)
  /\ out.db.e <= MaxEpoch
  /\ out.db # db \/ out.sess # sess \/ out.audit # audit
       \/ ~(learnt \subseteq adv.seen)
  /\ sess' = out.sess
  /\ adv' = [adv EXCEPT !.seen = @ \cup learnt]
  /\ used' = Spend("adv", MaxAdv)
  /\ net' = Gc(net, ag, out.db, used', adv'.seen)
  /\ db' = TrimLog(out.db, ag, net', used', adv'.seen)
  /\ disk' = (IF DurableCommit THEN db' ELSE disk)
  /\ ackd' = TrimAcks(ackd, ag, db', net', used', adv'.seen)
  /\ audit' = TrimAudit(out.audit, ag, out.db, net', used', adv'.seen)
  /\ UNCHANGED <<ag, late, hubUp>>

AdvHello(x) ==
  AdvRequest([t |-> "Hello", by |-> Adv, b |-> db.b, st |-> x, kg |-> 1,
              lo |-> 1, hi |-> 0])

AdvChunk(x, kg, asOf, i) ==
  AdvRequest([t |-> "Chunk", by |-> Adv, b |-> db.b, st |-> x, kg |-> kg,
              e |-> db.e, asOf |-> asOf, i |-> i, why |-> "Overflow"])

AdvDelta(x, kg, seq) ==
  AdvRequest([t |-> "Delta", by |-> Adv, b |-> db.b, st |-> x, kg |-> kg,
              e |-> db.e, seq |-> seq, h |-> AdvHash])

\* A heartbeat of the lying holder in the active session.  It keeps the
\* session from timing out and changes nothing else.
AdvHeartbeat(x) ==
  LET out == Handle([t |-> "Heartbeat", by |-> Adv, b |-> db.b, st |-> x,
                     e |-> db.e])
  IN
  /\ AdvKeeps
  /\ hubUp /\ db.att = "Active"
  /\ out.sess # sess \/ out.audit # audit
  /\ sess' = out.sess
  /\ audit' = out.audit
  /\ UNCHANGED <<ag, adv, net, db, disk, late, hubUp, used, ackd>>

AdvStep ==
  /\ db.att = "Active"
  /\ \E x \in Known(db.b, adv.seen) :
       \/ AdvHello(x)
       \/ AdvHeartbeat(x)
       \/ \E kg \in KeyGens :
            \/ \E asOf \in 0..MaxSeq : \E i \in 1..Chunks : AdvChunk(x, kg, asOf, i)
            \/ \E seq \in 1..MaxSeq : AdvDelta(x, kg, seq)

----------------------------------------------------------------------------

Init ==
  /\ ag = [a \in Agents |-> [FreshAgent(0, 1) EXCEPT !.id = "Unregistered"]]
  /\ adv = [seen |-> {}]
  /\ net = {}
  /\ db = EmptyDb
  /\ disk = EmptyDb
  /\ sess = "NoSession"
  /\ late = {}
  /\ hubUp = TRUE
  /\ used = [bind |-> 0, key |-> 0, dbLoss |-> 0, detach |-> 0, crash |-> 0,
             netFail |-> 0, lostReply |-> 0, dup |-> 0, late |-> 0,
             retention |-> 0, restart |-> 0,
             adv |-> 0, steal |-> 0, claims |-> 0, faults |-> 0, routine |-> 0]
  /\ ackd = {}
  /\ audit = [s1 |-> TRUE, s2 |-> TRUE, s3 |-> TRUE, s4 |-> TRUE, s5 |-> TRUE,
              s6 |-> TRUE, s7 |-> TRUE, s8 |-> TRUE, s9 |-> TRUE,
              s11 |-> TRUE, s12 |-> TRUE, s14 |-> TRUE, s15 |-> TRUE,
              s16 |-> TRUE,
              \* What the checks remember: the view the commits produced,
              \* the highest epoch this hub record granted, the bindings
              \* the owner detached, the streams the lying holder was
              \* given, the ticks since a request of the session, and a
              \* second payload that no snapshot has answered yet, with
              \* the epoch it closed.
              view |-> None, maxe |-> 0, detached |-> {}, stolen |-> {},
              ticks |-> 2, viol |-> FALSE, violE |-> 0,
              \* And what the history cannot say once retention has been
              \* at it: every delta ever committed, with its payload; the
              \* highest position ever committed for each stream; and how
              \* far retention has deleted the history of each stream.
              done |-> {}, high |-> {}, cut |-> {}]

Next ==
  \/ OwnerAttach
  \/ OwnerDetach
  \/ OwnerReplace
  \/ HubDatabaseLoss
  \/ HubCrash
  \/ HubRecover
  \/ HubSync
  \/ Tick
  \/ \E m \in net : \E heard, again, delay \in BOOLEAN :
       Deliver(m, heard, again, delay)
  \/ \E p \in late : LateReply(p)
  \/ \E en \in db.log : Retention(en.st, en.seq)
  \/ \E g \in db.gaps : Retention(g.st, g.seq)
  \/ AdvStep
  \/ \E a \in Agents :
       \/ AgentRegister(a)
       \/ \E heard \in BOOLEAN : AgentConnect(a, heard)
       \/ AgentRetry(a)
       \/ AgentStartSnapshot(a)
       \/ AgentSendDelta(a)
       \/ AgentHeartbeat(a)
       \/ AgentCollect(a)
       \/ AgentRestart(a)
       \/ AgentKeyChange(a)
       \/ NetFail(a)
       \/ AdvSteal(a)

Spec == Init /\ [][Next]_vars

----------------------------------------------------------------------------
(* Safety: holds in every execution, with no assumption *)

TypeOK ==
  /\ \A a \in Agents :
       /\ ag[a].id \in {"Unregistered", "Registered", "Revoked", "Orphaned"}
       /\ ag[a].conn \in {"Disconnected", "Connected"}
       /\ ag[a].sync \in {"NeedSnapshot", "SendingSnapshot", "Streaming"}
       /\ ag[a].b \in 0..MaxBindings /\ ag[a].n \in 1..MaxStreams
       /\ ag[a].kg \in KeyGens
       /\ ag[a].e \in 0..MaxEpoch
       /\ ag[a].collected \in 0..MaxSeq
       /\ ag[a].lo \in 1..(ag[a].collected + 1)
       /\ ag[a].next \in ag[a].lo..(ag[a].collected + 1)
       /\ ag[a].sent \in 0..ag[a].collected
       /\ ag[a].collected - ag[a].lo + 1 <= MaxBuffer
       /\ ag[a].next - ag[a].lo <= MaxInflight
       /\ ag[a].chunk \in 0..Chunks
       /\ ag[a].ovf \in BOOLEAN /\ ag[a].again \in BOOLEAN
  /\ db.att \in {"None", "Pending", "Active", "Detached"}
  /\ db.b \in 0..MaxBindings /\ db.e \in 0..MaxEpoch
  /\ db.await \in {None, "Violation"}
  /\ Cardinality(db.win) <= Window
  /\ db.view # None => db.view.seq \in 0..MaxSeq /\ db.view.kg \in KeyGens
  /\ \A k \in db.marks :
       /\ k[1][1] = db.b /\ k[2] \in 0..MaxSeq
       /\ \A o \in db.marks : o[1] = k[1] => o = k
  /\ \A p \in late :
       /\ p.m.t \in {"Chunk", "Delta"} /\ p.old \in BOOLEAN
       /\ OnConnection(p.m.by, ag[p.m.by], p.m)
  /\ sess \in {"NoSession", "Idle", "Live"}
  /\ hubUp \in BOOLEAN

\* The agent a holds the session that may write.
Holder(a) ==
  /\ ag[a].id = "Registered" /\ ag[a].conn = "Connected"
  /\ db.att = "Active" /\ ag[a].b = db.b /\ ag[a].e = db.e

\* No two agents were given the same epoch of the same binding.
OneSession ==
  \A a, o \in Agents :
    (/\ a # o
     /\ ag[a].conn = "Connected" /\ ag[o].conn = "Connected"
     /\ ag[a].b = ag[o].b) => ag[a].e # ag[o].e

\* S1: at most one session is accepted for writing.  No two agents hold
\* the same epoch, the hub record never grants an epoch twice, and every
\* commit carried the active epoch of the active binding when it was made.
S1 == OneSession /\ audit.s1

\* S2: no commit from a stale epoch, a snapshot with a chunk from a stale
\* epoch included.
S2 == audit.s2

\* S3: a view is published from chunks of one (epoch, stream, snap) only,
\* and no assembly ever mixes two.
S3 == audit.s3 /\ (db.asm # None => db.asm.parts = {db.asm.snap})

\* S4: the view changes only by a complete snapshot or by the next delta
\* of the committed stream.
S4 == audit.s4 /\ db.view = audit.view

\* S5: the history that is kept of a stream is contiguous, and every
\* break in it has a gap marker: each delta that is kept follows the delta
\* before it, or a marker that ends there, or the place up to which
\* retention deleted.  A marker names both ends and the reason.  Where
\* retention deleted is no gap.
S5 ==
  /\ audit.s5
  /\ \A d \in db.log :
       \/ \E p \in db.log : p.st = d.st /\ p.seq = d.seq - 1
       \/ \E g \in db.gaps : g.st = d.st /\ g.seq = d.seq - 1
       \/ Top(audit.cut, d.st) >= d.seq - 1

\* S6: digests are compared only within one key generation: a delta is
\* applied only to a view of its generation, and a snapshot is held
\* against the view it replaces only when both have one generation.
S6 == audit.s6

\* S7: a request of a binding that is not the active one is refused,
\* whatever it is: no session is granted to it or kept alive by it.
S7 == audit.s7

\* S8: the same (binding, stream, seq) is committed at most once, ever:
\* also after retention has deleted the first commit from the history.  A
\* Violation is answered only to a second payload; after it nothing is
\* committed before a snapshot, and its session takes nothing more.
S8 == audit.s8

\* S9: an acknowledged delta was committed with the payload the agent
\* sent, and it is in the history unless retention deleted it.  The agent
\* takes no position of the hub as delivery of something it never sent,
\* and gives its stream up on every reply that tells a position beyond
\* what it sent.  The premises of the first half are in the configuration
\* and in HubDatabaseLoss: commits are durable, and acknowledgements of a
\* lost store are not counted.
S9 ==
  /\ audit.s9
  /\ \A k \in ackd :
       /\ k \in audit.done
       /\ \/ [st |-> k[1], seq |-> k[2], h |-> k[3]] \in db.log
          \/ Top(audit.cut, k[1]) >= k[2]

\* S11: detach is final.  A binding the owner detached gets nothing but a
\* refusal, and only such a binding is called revoked.
S11 == audit.s11

\* S12: a session writes only on the stream of its Hello, and the hub
\* names its stream to nobody who did not name it first: what the lying
\* holder knows of the agents' streams, it was given.
S12 ==
  /\ audit.s12
  /\ \A x \in adv.seen : x \in audit.stolen \/ x[2] = Adv
  /\ \A k \in audit.done :
       k[3] = AdvHash => k[1] \in audit.stolen \/ k[1][2] = Adv

\* S13: the view is never below the mark of its stream, and the mark of
\* a stream is never below a position that was committed for it: the
\* committed position of a stream never moves back, also not when the view
\* leaves the stream and returns to it.
S13 ==
  /\ db.view # None => db.view.seq >= Mark(db.view.st)
  /\ \A k \in audit.high : k[1][1] = db.b => Mark(k[1]) >= k[2]

\* S14: a session is taken by another stream only after the hub heard
\* nothing of it for the session timeout, or after the hub closed it or
\* restarted.
S14 == audit.s14

\* S15: the agent is never made to send a snapshot while the hub could go
\* on from the agent's buffer: a repeated, duplicated or reordered request
\* costs no snapshot and no gap.  A holder that lies can cost one, so the
\* property speaks of the behaviours in which none has sent anything.
S15 == used.adv = 0 => audit.s15

\* S16: a refusal changes nothing.  Busy, Fenced, Unknown and Revoked
\* leave the record of the hub and its session timer as they were: no
\* refused request ends a session or keeps one alive.
S16 == audit.s16

\* The view never returns to the digests of an older key generation at
\* the same position.  This does NOT hold: it is a stated limit, and the
\* configuration limit-older-key requires TLC to find it violated.
NoOlderKey ==
  [][(/\ db.view # None /\ db'.view # None /\ db'.view.st = db.view.st
      /\ db'.view.seq = db.view.seq) => db'.view.kg >= db.view.kg]_vars

----------------------------------------------------------------------------
(* Liveness: under the assumptions F1-F5 *)

\* The hub handles the chunk that agent a still waits on, or its delta
\* number s, and the reply arrives.
AnsweredChunk(a) ==
  \E m \in net :
    m.by = a /\ m.t = "Chunk" /\ Awaits(m) /\ Deliver(m, TRUE, FALSE, FALSE)
AnsweredDelta(a, s) ==
  \E m \in net :
    /\ m.by = a /\ m.t = "Delta" /\ m.seq = s
    /\ Awaits(m) /\ Deliver(m, TRUE, FALSE, FALSE)

\* F1: the network delivers each request that is repeated long enough.
\* The bounds MaxNetFail, MaxLostReply and MaxLate make its failures
\* finite.
F1 ==
  \A a \in Agents :
    /\ WF_vars(AnsweredChunk(a))
    /\ \A s \in 1..MaxSeq : WF_vars(AnsweredDelta(a, s))

\* F2: the hub is eventually available: it comes back.
F2 == WF_vars(HubRecover)

\* The session timer runs.  L3 is this assumption seen from outside.
Timer == WF_vars(Tick)

\* F3: the agent process keeps running: it takes the steps of the
\* protocol.  Nothing obliges it to collect, to restart or to see a key
\* change.
F3 ==
  \A a \in Agents :
    /\ WF_vars(AgentConnect(a, TRUE))
    /\ WF_vars(AgentRetry(a))
    /\ WF_vars(AgentStartSnapshot(a))
    /\ WF_vars(AgentSendDelta(a))
    /\ WF_vars(AgentHeartbeat(a))

\* F4: the binding stays active: the owner attaches, the agents get their
\* certificate, and the owner does not detach for good.  MaxDetach = 0 in
\* the liveness configurations.
F4 ==
  /\ WF_vars(OwnerAttach)
  /\ \A a \in Agents : WF_vars(AgentRegister(a))

\* F5: no second holder keeps at it for ever.  It is no formula: the
\* configurations bound the requests of the lying holder (MaxAdv, and
\* AdvKeeps = FALSE) and the connection attempts of a second agent
\* (MaxClaims).  The configuration that lifts the bound shows what is
\* lost without F5.

\* Without the session timer: what holds when it never fires.
LiveSpecNoTimer == Spec /\ F1 /\ F2 /\ F3 /\ F4
LiveSpec == LiveSpecNoTimer /\ Timer

\* The hub's view is of the stream the agent runs, with its key
\* generation, and nothing is in dispute.
Synced(a) ==
  /\ ag[a].id = "Registered"
  /\ db.view # None
  /\ db.view.st = Stream(a)
  /\ db.view.kg = ag[a].kg
  /\ db.await = None

\* L1: after any gap a snapshot of the legitimate agent is published and
\* the hub's view is its view again.
L1 == \A a \in Legit : []<>Synced(a)

\* L2: the committed position reaches everything the legitimate agent
\* collected.  It is checked where collection ends.
L2 == \A a \in Legit : []<>(Synced(a) /\ db.view.seq = ag[a].collected)

\* L3: the session timer: a session nobody holds does not stay.  It is
\* closed, or the stream it belongs to takes it up again.
StaleSession == sess # "NoSession" /\ ~\E a \in Agents : Holder(a)
L3 == StaleSession ~> ~StaleSession

\* L4: with two agents of one binding, a single session that stays is
\* reached.
SingleSession ==
  \E a \in Agents : Holder(a) /\ \A o \in Agents \ {a} : ag[o].conn # "Connected"
L4 == <>[]SingleSession

\* The liveness configurations must leave room: a behaviour that runs out
\* of epochs or of streams proves nothing.
Headroom ==
  /\ db.e < MaxEpoch
  /\ \A a \in Agents : ag[a].n < MaxStreams
=============================================================================
