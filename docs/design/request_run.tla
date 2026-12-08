---------------------------- MODULE request_run ----------------------------
(***************************************************************************)
(* The agent's run of one request (README-request-run.md): a Talos or      *)
(* Kubernetes upgrade, or an apply, taken one machine at a time by the     *)
(* session that holds the Lease, reported to the hub, taken over by the    *)
(* next session from the last report the hub took, paused between steps   *)
(* in the step mode and called off by the owner.                           *)
(*                                                                         *)
(* A machine's step is abstracted to: report the cordon, wait until the   *)
(* hub took that report, cordon; report the disruptive call, wait until    *)
(* the hub took that report, the call (a                                   *)
(* reboot; for Kubernetes and applies a try), then the check that the      *)
(* machine came back on the target, and the end (uncordon). The gates of   *)
(* the other control planes are read right before the call, in one step    *)
(* with it: a remote read cannot be made atomic with a reboot, and the     *)
(* model states that limit rather than hide it.                            *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, Sequences

CONSTANTS
    Order,        \* the machines in the run's order, control planes first
    CPs,          \* the control planes among them
    Epochs,       \* the sessions that may run, 1..n
    StepMode,     \* the request pauses after every machine done
    PeerFaults,   \* how many times a control plane may go unhealthy
    LostReplies,  \* how many answers to a disruptive call may be lost
    Refusals,     \* how many disruptive calls may be refused
    LateReports   \* how many reports may reach the hub after a newer one

Machines == {Order[i] : i \in 1..Len(Order)}
None == "none"
Final == {"done", "failed", "kept", "skipped"}
Mid == {"cordoning", "cordoned", "rebooting"}
HubFinal == {"done", "failed", "canceled"}
Rank(s) == CASE s = "pending" -> 0 [] s = "cordoning" -> 1 [] s = "cordoned" -> 2
               [] s = "rebooting" -> 3 [] OTHER -> 4

VARIABLES
    \* the Lease and the sessions
    lease,     \* the epoch that holds the Lease, 0 when it is free
    epoch,     \* the newest session started
    fence,     \* fence[e]: session e's fence is up
    phase,     \* phase[e]: "off", "run", "paused", "over"
    loc,       \* loc[e][m]: what session e holds of machine m
    kp,        \* kp[e][m]: session e says m's cordon is kept (not given back)
    own,       \* own[e]: the cordon of the machine in flight is the run's to give back
    rev,       \* rev[e]: the last report revision session e sent
    want,      \* want[e]: the revision the call waits to see taken, 0 none
    taken,     \* taken[e]: the hub took the report of the call
    asked,     \* asked[e]: the machine in flight may have taken a call
    calls,     \* calls[e]: calls made of the machine in flight
    inh,       \* inh[e]: the machine in flight was rebooting at the takeover
    offSeen,   \* offSeen[e]: the session read the call-off
    tgen,      \* tgen[e]: the generation of the hub's acknowledgement timer
    cb,        \* cb[e]: expiry callbacks queued, by the generation they fired for
    gate,      \* gate[e]: the gate as last read (read early only by mutant S9)
    \* the cluster
    cord,      \* cord[m]: the run's cordon is on m's node
    ver,       \* ver[m]: "old" or "new"
    up,        \* up[m]: the machine is up
    health,    \* health[m]: the control plane's etcd member is healthy
    reboots,   \* reboots[m]: disruptive calls m took
    faults,    \* [peer, lost, refused, late]: faults spent
    \* the hub
    hubSess,   \* the session the hub takes reports from
    hubRev,    \* the last revision it took from that session
    hubCk,     \* hubCk[m]: the checkpoint it holds
    hubKept,   \* hubKept[m]: the checkpoint says m's cordon is kept
    hubState,  \* "running", "paused", "done", "failed", "canceled"
    calledOff, \* the owner called the request off
    net,       \* reports in flight, delivered in any order
    \* history, for the invariants
    late,      \* a session acted with its fence down
    badReboot, \* a control plane was called while another was unavailable
    back,      \* the hub's checkpoint of a machine went back
    staleCut   \* a callback of an older timer generation cut a fence

agent == <<lease, epoch, fence, phase, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, tgen, cb, gate>>
node == <<cord, ver, up, health, reboots, faults>>
hub == <<hubSess, hubRev, hubCk, hubKept, hubState, calledOff, net>>
hist == <<late, badReboot, back, staleCut>>
vars == <<agent, node, hub, hist>>

Init ==
    /\ lease = 0 /\ epoch = 0
    /\ fence = [e \in Epochs |-> FALSE]
    /\ phase = [e \in Epochs |-> "off"]
    /\ loc = [e \in Epochs |-> [m \in Machines |-> "pending"]]
    /\ kp = [e \in Epochs |-> [m \in Machines |-> FALSE]]
    /\ own = [e \in Epochs |-> FALSE]
    /\ rev = [e \in Epochs |-> 0] /\ want = [e \in Epochs |-> 0]
    /\ taken = [e \in Epochs |-> FALSE] /\ asked = [e \in Epochs |-> FALSE]
    /\ calls = [e \in Epochs |-> 0] /\ inh = [e \in Epochs |-> FALSE]
    /\ offSeen = [e \in Epochs |-> FALSE]
    /\ tgen = [e \in Epochs |-> 0] /\ cb = [e \in Epochs |-> {}]
    /\ gate = [e \in Epochs |-> FALSE]
    /\ cord = [m \in Machines |-> FALSE] /\ ver = [m \in Machines |-> "old"]
    /\ up = [m \in Machines |-> TRUE] /\ health = [m \in Machines |-> TRUE]
    /\ reboots = [m \in Machines |-> 0]
    /\ faults = [peer |-> 0, lost |-> 0, refused |-> 0, late |-> 0]
    /\ hubSess = 0 /\ hubRev = 0
    /\ hubCk = [m \in Machines |-> "pending"]
    /\ hubKept = [m \in Machines |-> FALSE]
    /\ hubState = "running" /\ calledOff = FALSE /\ net = {}
    /\ late = FALSE /\ badReboot = FALSE /\ back = FALSE /\ staleCut = FALSE

Min(S) == CHOOSE i \in S : \A j \in S : i <= j
InFlight(e) == {m \in Machines : loc[e][m] \in Mid}
FirstPending(e) ==
    LET is == {i \in 1..Len(Order) : loc[e][Order[i]] = "pending"}
    IN IF is = {} THEN None ELSE Order[Min(is)]
Halted(e) == \E m \in Machines : loc[e][m] \in {"failed", "kept"}
OthersOK(m) == \A c \in CPs \ {m} : up[c] /\ health[c]
\* A session acts only with its fence up; a broken variant that does not ask
\* leaves its mark in late.
Acting(e) == phase[e] = "run"
Late(e) == late' = (late \/ ~fence[e])

\* Session e sends a report of new (its machines), k (the cordons it says
\* are kept), in state st.
SendK(e, new, k, st) ==
    /\ rev' = [rev EXCEPT ![e] = @ + 1]
    /\ net' = net \cup {[e |-> e, rev |-> rev[e] + 1, ck |-> new, kp |-> k, st |-> st]}
Send(e, new, st) == SendK(e, new, kp[e], st)

----------------------------------------------------------------------------
(* The Lease and the fence *)

\* The next session takes the free Lease and the request from the hub's
\* checkpoint (the offer of the takeover), and says Hello.
Start(e) ==
    /\ e = epoch + 1 /\ lease = 0 /\ hubState \notin HubFinal
    /\ lease' = e /\ epoch' = e
    /\ fence' = [fence EXCEPT ![e] = TRUE]
    /\ phase' = [phase EXCEPT ![e] = IF hubState = "paused" THEN "paused" ELSE "run"]
    /\ loc' = [loc EXCEPT ![e] = hubCk]
    /\ kp' = [kp EXCEPT ![e] = hubKept]
    \* A cordon the checkpoint says the run made is the run's (by the Node's
    \* UID); one it says was being made is read at the session's own cordon.
    /\ own' = [own EXCEPT ![e] = TRUE]
    /\ taken' = [taken EXCEPT ![e] = \E m \in Machines : hubCk[m] = "cordoning"]
    /\ inh' = [inh EXCEPT ![e] = \E m \in Machines : hubCk[m] = "rebooting"]
    /\ asked' = [asked EXCEPT ![e] = FALSE]
    /\ offSeen' = [offSeen EXCEPT ![e] = calledOff]
    /\ hubSess' = e /\ hubRev' = 0
    /\ UNCHANGED <<rev, want, calls, tgen, cb, gate, node, hubCk, hubKept, hubState, calledOff, net, hist>>

\* The fence ends: the Lease could not be renewed, or the session hands over.
FenceEnd(e) ==
    /\ fence[e]
    /\ fence' = [fence EXCEPT ![e] = FALSE]
    /\ UNCHANGED <<lease, epoch, phase, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, node, hub, hist>>

\* The Lease lapses only after its holder's fence ended: the agent's renew
\* deadline is shorter than the Lease's duration.
LeaseLapse(e) ==
    /\ lease = e /\ ~fence[e]
    /\ lease' = 0
    /\ UNCHANGED <<epoch, fence, phase, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, node, hub, hist>>

\* A session whose fence ended stops; it sends nothing more.
Stop(e) ==
    /\ phase[e] \in {"run", "paused"} /\ ~fence[e]
    /\ phase' = [phase EXCEPT ![e] = "over"]
    /\ UNCHANGED <<lease, epoch, fence, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, node, hub, hist>>

\* The hub's acknowledgement is late: the timer of this generation fires.
TimerFires(e) ==
    /\ phase[e] \in {"run", "paused"} /\ fence[e] /\ tgen[e] \notin cb[e]
    /\ cb' = [cb EXCEPT ![e] = @ \cup {tgen[e]}]
    /\ UNCHANGED <<lease, epoch, fence, phase, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, tgen, gate, node, hub, hist>>

\* A queued expiry callback runs; it cuts the fence only for the generation
\* that is still current (a renewal since makes it stale).
Callback(e, g) ==
    /\ g \in cb[e]
    /\ cb' = [cb EXCEPT ![e] = @ \ {g}]
    /\ LET cut == g = tgen[e] IN
        /\ fence' = [fence EXCEPT ![e] = IF cut THEN FALSE ELSE @]
        /\ staleCut' = (staleCut \/ (cut /\ g # tgen[e]))
    /\ UNCHANGED <<lease, epoch, phase, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, tgen, gate, node, hub, late, badReboot, back>>

----------------------------------------------------------------------------
(* The machine in flight *)

\* The next machine begins: none in flight, the run not called off, halted
\* or paused. It is reported cordoning, and cordoned only once the hub took
\* that report.
Begin(e) ==
    LET m == FirstPending(e)
        new == [loc[e] EXCEPT ![m] = "cordoning"] IN
    /\ Acting(e) /\ fence[e] /\ ~offSeen[e] /\ ~Halted(e)
    /\ InFlight(e) = {} /\ m # None
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ want' = [want EXCEPT ![e] = rev[e] + 1]
    /\ taken' = [taken EXCEPT ![e] = FALSE]
    /\ asked' = [asked EXCEPT ![e] = FALSE]
    /\ calls' = [calls EXCEPT ![e] = 0]
    /\ inh' = [inh EXCEPT ![e] = FALSE]
    /\ Send(e, new, "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, kp, own, offSeen, tgen, cb, gate, node, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

\* The cordon. A node already cordoned is one the session taken over may
\* have cordoned without hearing the answer: it is not the run's to give
\* back, and is said kept.
Cordon(e, m) ==
    LET mine == ~cord[m]
        new == [loc[e] EXCEPT ![m] = "cordoned"]
        k == [kp[e] EXCEPT ![m] = ~mine] IN
    /\ Acting(e) /\ fence[e] /\ ~offSeen[e] /\ loc[e][m] = "cordoning" /\ taken[e]
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ kp' = [kp EXCEPT ![e] = k]
    /\ own' = [own EXCEPT ![e] = mine]
    /\ cord' = [cord EXCEPT ![m] = TRUE]
    /\ SendK(e, new, k, "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, ver, up, health, reboots, faults, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

\* The machine is reported at its disruptive call, and the call waits until
\* the hub took that report.
Announce(e, m) ==
    LET new == [loc[e] EXCEPT ![m] = "rebooting"] IN
    /\ Acting(e) /\ fence[e] /\ loc[e][m] = "cordoned"
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ want' = [want EXCEPT ![e] = rev[e] + 1]
    /\ taken' = [taken EXCEPT ![e] = FALSE]
    /\ gate' = [gate EXCEPT ![e] = OthersOK(m)]
    /\ Send(e, new, "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, kp, own, asked, calls, inh, offSeen, tgen, cb, node, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

Taken(e) ==
    /\ Acting(e) /\ want[e] > 0 /\ ~taken[e]
    /\ hubSess = e /\ hubRev >= want[e]
    /\ taken' = [taken EXCEPT ![e] = TRUE]
    /\ UNCHANGED <<lease, epoch, fence, phase, loc, kp, own, rev, want, asked, calls, inh, offSeen, tgen, cb, gate, node, hub, hist>>

\* The gates read right before the call (one step with it).
GatesNow(e, m) == m \notin CPs \/ OthersOK(m)

\* The call: answered, its answer lost (the machine took it, or did not), or
\* refused. A refused call may be made once more; a call whose answer was
\* lost is never made again.
MayCall(e) == calls[e] = 0 \/ (calls[e] = 1 /\ ~asked[e])
Call(e, m, out) ==
    /\ Acting(e) /\ fence[e] /\ ~offSeen[e]
    /\ loc[e][m] = "rebooting" /\ taken[e] /\ ~inh[e] /\ MayCall(e)
    /\ GatesNow(e, m)
    /\ CASE out = "ok" -> TRUE
         [] out \in {"lostTook", "lostNot"} -> faults.lost < LostReplies
         [] out = "refused" -> faults.refused < Refusals
    /\ faults' = CASE out \in {"lostTook", "lostNot"} -> [faults EXCEPT !.lost = @ + 1]
                   [] out = "refused" -> [faults EXCEPT !.refused = @ + 1]
                   [] OTHER -> faults
    /\ calls' = [calls EXCEPT ![e] = @ + 1]
    /\ asked' = [asked EXCEPT ![e] = out # "refused"]
    /\ IF out \in {"ok", "lostTook"}
         THEN /\ reboots' = [reboots EXCEPT ![m] = @ + 1]
              /\ ver' = [ver EXCEPT ![m] = "new"]
              /\ up' = [up EXCEPT ![m] = FALSE]
         ELSE UNCHANGED <<reboots, ver, up>>
    /\ badReboot' = (badReboot \/ (m \in CPs /\ ~OthersOK(m)))
    /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, loc, kp, own, rev, want, taken, inh, offSeen, tgen, cb, gate, cord, health, hub, back, staleCut>>

\* Every call refused, or the gates do not pass before any call: nothing
\* was asked of the machine, its node is given back.
GiveUp(e, m) ==
    LET new == [loc[e] EXCEPT ![m] = "failed"] IN
    /\ Acting(e) /\ fence[e] /\ loc[e][m] = "rebooting" /\ taken[e] /\ ~inh[e] /\ ~asked[e]
    /\ (calls[e] = 2 \/ (m \in CPs /\ ~OthersOK(m)))
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ cord' = [cord EXCEPT ![m] = IF own[e] THEN FALSE ELSE @]
    /\ Send(e, new, "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, kp, own, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, ver, up, health, reboots, faults, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

\* The run is called off before anything was asked of the machine: it is
\* skipped, its node given back when the cordon is the run's. One still
\* cordoning (a cordon the session taken over may have made) is said kept.
Withdraw(e, m) ==
    LET new == [loc[e] EXCEPT ![m] = "skipped"]
        unknown == loc[e][m] = "cordoning"
        k == [kp[e] EXCEPT ![m] = @ \/ unknown] IN
    /\ Acting(e) /\ fence[e] /\ offSeen[e]
    /\ loc[e][m] \in Mid /\ ~asked[e] /\ ~inh[e]
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ kp' = [kp EXCEPT ![e] = k]
    /\ cord' = [cord EXCEPT ![m] = IF own[e] /\ ~unknown THEN FALSE ELSE @]
    /\ SendK(e, new, k, "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, own, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, ver, up, health, reboots, faults, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

\* The machine came back on the target: done, its node given back; in the
\* step mode the run pauses here.
Back(e, m) ==
    LET new == [loc[e] EXCEPT ![m] = "done"]
        p == IF StepMode /\ FirstPending(e) # None THEN "paused" ELSE "run" IN
    /\ Acting(e) /\ fence[e] /\ loc[e][m] = "rebooting" /\ (asked[e] \/ inh[e])
    /\ up[m] /\ ver[m] = "new"
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ cord' = [cord EXCEPT ![m] = IF own[e] THEN FALSE ELSE @]
    /\ phase' = [phase EXCEPT ![e] = p]
    /\ Send(e, new, IF p = "paused" THEN "paused" ELSE "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, kp, own, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, ver, up, health, reboots, faults, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

\* No boot since the step began, after the wait: the machine may still take
\* the call, so its cordon is kept and said.
NotBack(e, m) ==
    LET new == [loc[e] EXCEPT ![m] = "kept"]
        k == [kp[e] EXCEPT ![m] = TRUE] IN
    /\ Acting(e) /\ fence[e] /\ loc[e][m] = "rebooting" /\ (asked[e] \/ inh[e])
    /\ ver[m] = "old"
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ kp' = [kp EXCEPT ![e] = k]
    /\ SendK(e, new, k, "running") /\ Late(e)
    /\ UNCHANGED <<lease, epoch, fence, phase, own, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, node, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

\* The owner's Continue after a pause.
Continue(e) ==
    /\ phase[e] = "paused" /\ fence[e] /\ ~offSeen[e] /\ hubState = "paused"
    /\ phase' = [phase EXCEPT ![e] = "run"]
    /\ Send(e, loc[e], "running")
    /\ UNCHANGED <<lease, epoch, fence, loc, kp, own, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, node, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, hist>>

\* The run ends when nothing is in flight and nothing more begins: every
\* machine left pending is skipped.
Finish(e) ==
    LET new == [m \in Machines |-> IF loc[e][m] = "pending" THEN "skipped" ELSE loc[e][m]]
        st == IF \A m \in Machines : loc[e][m] = "done" THEN "done"
              ELSE IF Halted(e) THEN "failed" ELSE "canceled" IN
    /\ phase[e] \in {"run", "paused"} /\ fence[e] /\ InFlight(e) = {}
    /\ (FirstPending(e) = None \/ offSeen[e] \/ Halted(e))
    /\ loc' = [loc EXCEPT ![e] = new]
    /\ phase' = [phase EXCEPT ![e] = "over"]
    /\ fence' = [fence EXCEPT ![e] = FALSE]
    /\ Send(e, new, st) /\ Late(e)
    /\ UNCHANGED <<lease, epoch, kp, own, want, taken, asked, calls, inh, offSeen, tgen, cb, gate, node, hubSess, hubRev, hubCk, hubKept, hubState, calledOff, badReboot, back, staleCut>>

LearnOff(e) ==
    /\ phase[e] \in {"run", "paused"} /\ calledOff /\ ~offSeen[e]
    /\ offSeen' = [offSeen EXCEPT ![e] = TRUE]
    /\ phase' = [phase EXCEPT ![e] = IF @ = "paused" THEN "run" ELSE @]
    /\ UNCHANGED <<lease, epoch, fence, loc, kp, own, rev, want, taken, asked, calls, inh, tgen, cb, gate, node, hub, hist>>

----------------------------------------------------------------------------
(* The cluster, the hub and the owner *)

PeerFails(c) ==
    /\ c \in CPs /\ health[c] /\ faults.peer < PeerFaults
    /\ health' = [health EXCEPT ![c] = FALSE]
    /\ faults' = [faults EXCEPT !.peer = @ + 1]
    /\ UNCHANGED <<agent, cord, ver, up, reboots, hub, hist>>

PeerHeals(c) ==
    /\ ~health[c]
    /\ health' = [health EXCEPT ![c] = TRUE]
    /\ UNCHANGED <<agent, cord, ver, up, reboots, faults, hub, hist>>

Boots(m) ==
    /\ ~up[m]
    /\ up' = [up EXCEPT ![m] = TRUE]
    /\ UNCHANGED <<agent, cord, ver, health, reboots, faults, hub, hist>>

\* The hub takes a report of the session it follows only when its revision
\* is newer than the last it took; taking one renews the session's timer.
\* A session's reports arrive in the order sent, but for LateReports of them that
\* overtake an older one still in flight (which then arrives late).
Accepts(msg) == msg.e = hubSess /\ msg.rev > hubRev /\ hubState \notin HubFinal
Oldest(msg) == \A o \in net : o.e = msg.e => o.rev >= msg.rev
Deliver(msg) ==
    /\ msg \in net
    /\ Oldest(msg) \/ faults.late < LateReports
    /\ faults' = IF Oldest(msg) THEN faults ELSE [faults EXCEPT !.late = @ + 1]
    /\ net' = net \ {msg}
    /\ IF Accepts(msg)
         THEN /\ hubCk' = msg.ck /\ hubKept' = msg.kp /\ hubRev' = msg.rev /\ hubState' = msg.st
              /\ tgen' = [tgen EXCEPT ![msg.e] = @ + 1]
              /\ back' = (back \/ \E m \in Machines : Rank(msg.ck[m]) < Rank(hubCk[m]))
         ELSE UNCHANGED <<hubCk, hubKept, hubRev, hubState, tgen, back>>
    /\ UNCHANGED <<lease, epoch, fence, phase, loc, kp, own, rev, want, taken, asked, calls, inh, offSeen, cb, gate, cord, ver, up, health, reboots, hubSess, calledOff, late, badReboot, staleCut>>

CallOff ==
    /\ hubState \notin HubFinal /\ ~calledOff
    /\ calledOff' = TRUE
    /\ UNCHANGED <<agent, node, hubSess, hubRev, hubCk, hubKept, hubState, net, hist>>

----------------------------------------------------------------------------

Next ==
    \/ \E e \in Epochs :
        \/ Start(e) \/ FenceEnd(e) \/ LeaseLapse(e) \/ Stop(e) \/ TimerFires(e)
        \/ \E g \in cb[e] : Callback(e, g)
        \/ Begin(e) \/ Taken(e) \/ Continue(e) \/ Finish(e) \/ LearnOff(e)
        \/ \E m \in Machines :
            \/ Cordon(e, m) \/ Announce(e, m) \/ GiveUp(e, m) \/ Withdraw(e, m) \/ Back(e, m) \/ NotBack(e, m)
            \/ \E out \in {"ok", "lostTook", "lostNot", "refused"} : Call(e, m, out)
    \/ \E c \in CPs : PeerFails(c) \/ PeerHeals(c)
    \/ \E m \in Machines : Boots(m)
    \/ \E msg \in net : Deliver(msg)
    \/ CallOff

Spec == Init /\ [][Next]_vars

----------------------------------------------------------------------------
(* What must hold (README-request-run.md, R1-R8) *)

\* R1 No session acts on a machine after its fence ended, and two sessions
\* never have their fences up at once.
R1 == ~late /\ \A e1, e2 \in Epochs : e1 # e2 => ~(fence[e1] /\ fence[e2])
\* R2 A machine takes at most one disruptive call.
R2 == \A m \in Machines : reboots[m] <= 1
\* R3 The hub's checkpoint of a machine never goes back.
R3 == ~back
\* R4 A control plane is called only while every other is up and healthy,
\* as read after the hub took its report.
R4 == ~badReboot
\* R5 Once the request is final, the run's cordon is on no node, unless the
\* checkpoint says it is kept.
R5 == hubState \in HubFinal => \A m \in Machines : cord[m] => hubKept[m]
\* R6 The request is done only when the hub holds every machine done.
R6 == hubState = "done" => \A m \in Machines : hubCk[m] = "done"
\* R7 While a session is paused nothing is cordoned or in flight. A session
\* whose fence ended acts no more: the pause it was in is not the cluster's.
R7 == \A e \in Epochs : phase[e] = "paused" /\ fence[e] =>
        /\ InFlight(e) = {}
        /\ \A m \in Machines : ~cord[m] \/ kp[e][m]
\* R8 A fence is cut by the timer only for the generation still current.
R8 == ~staleCut

=============================================================================
