# Who may write: one agent at a time, and a take-back met by an apply

The argument behind [ADR
0259](../adr/0259-one-writer-by-a-term-the-hub-grants.md) and [ADR
0256](../adr/0256-the-manage-mode-writes-only-where-every-control-plane-carries-it.md),
for the agent that Talos 1.15 runs on every control plane ([ADR
0254](../adr/0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)).
Nothing here is built or run yet. The tests and stand trials at the end
settle it.

Talos takes no version and no precondition on any write. An apply replaces
the whole machine configuration; `talosctl patch` reads it and applies it
whole too. Two writers would undo each other's work without either seeing
it. So both parts of this page rest on time and on the agent's own code.

## Part 1. One writer

### The property

**S1.** At any moment of real time, at most one agent of a cluster may begin
a call that changes a machine or a Kubernetes object.

Only manage agents write. Observe agents hold no term.

### The figures

| | Agent's window | Hub's wait |
|---|---|---|
| Normal | 75 s | 90 s |
| While a step may cut the agent's road to the hub | 3.5 min | 4 min |
| After a start of the hub | | 4 min, the quiet period |

A renewal (`Keep`) every 10 s. The rate error of any clock is taken as at
most 1 % (ρ).

### The hub's rules

- **H1.** One term per cluster at a time, given to a manage agent. Every
  answer names the hub's incarnation (random at each process start), the
  term (random at each grant) and the bound.
- **H2.** Another agent is granted only after the latest end of every bound
  the hub committed to the holder, each counted from its commit on the hub's
  monotonic clock. A revocation does not shorten this.
- **H3.** A `HandOver` from the holder that names the current term ends the
  wait at once. Any other is ignored.
- **H4.** After its start the hub grants no term for the quiet period, with
  one exception: an agent whose process says that its window from an earlier
  incarnation is still open, by its own count, gets a new term at once. Such
  a claim is taken during the quiet period only. If two agents of one
  cluster claim, the hub renews neither, grants nobody until the quiet
  period and every bound it committed have passed, and reports it.
- **H5.** Nothing is read from the store to decide a term: not a time, not
  the name of a holder.
- **H6.** One link process serves a store. It writes an owner row every 10 s
  and answers `Keep` only while its last write of that row is less than 20 s
  old, counted as in A4. A process that starts takes the row only after it
  saw the row unchanged for 30 s by its own clock; then its quiet period
  begins.

### The agent's rules

- **A1.** Its window ends at the bound it was given, counted from the moment
  it sent the request that was answered. Only the answer to its latest
  request counts.
- **A2.** A request for a shorter bound shortens the window when it is sent,
  answered or not.
- **A3.** A write begins only while the window is open, with the window's
  end as its deadline.
- **A4.** Time is counted on the monotonic clock, the boot-time clock and
  the wall clock; the largest elapsed time counts. After a gap of more than
  two renewal periods on any of them, the agent makes a round trip to the
  hub before its next write.
- **A5.** The window and the term live in the process's memory only, never
  on a disk. A new process of the same agent starts with none.
- **A6.** On SIGTERM, and before a step on its own machine, the agent ends
  its window, then sends `HandOver`.
- **A7.** The session goes with the term: the holder reports and is given
  the work. During the quiet period another agent may report, marked
  writable later; it writes nothing. The other agents stay connected and say
  every 30 s that they are ready, held in the hub's memory. In the observe
  mode there is no term: one agent reports, by the session as before, and
  the others stand by in the same way.

### Why S1 holds

Take a holder A. Its last answered renewal was sent at real time s and
committed at c, with c after s.

- By A1 to A4, A begins no write after s + D_a/(1−ρ).
- By H2, the hub grants another no earlier than c + D_h/(1+ρ).
- S1 needs D_h ≥ D_a(1+ρ)/(1−ρ): 76.5 s for 75 s, and 90 s is chosen; 214 s
  for 3.5 min, and 4 min is chosen.

Late and lost messages make it no worse. A counts from the send, so a late
answer only shortens its window. An answer to an older request is dropped
(A1). A renewal that reaches the hub after a grant to another is refused. A
lost answer leaves the hub waiting the bound it committed (H2), longer than
A writes.

A start of the hub. The new incarnation remembers nothing. Every window of
the earlier one began before the start and ends within 3.5 minutes by its
agent's count, under 3.6 minutes of real time, so inside the quiet period.
Before the start at most one window was open, by S1. So an agent that
truthfully says its window is open is the last holder, and the exception of
H4 adds no second writer. Two claims cannot both be true; H4 then gives
neither more time.

A start of an agent. A new process has no window (A5). It waits like any
other agent, unless the old process ended its window and handed over (A6).
Talos starts a container's replacement only after the old one is gone.

### Three orders of events that broke a first version

1. **A hub restored from an older backup.** The store named A as the holder;
   B had been granted since. The first version let the agent named in the
   store go on at once, beside B. Now the store gives nothing (H5): B says
   its window is open and goes on; A waits the quiet period.
2. **A bound made shorter, its answer lost.** A asked for the long bound and
   was answered, then asked for the normal one, and that answer was lost.
   The hub counted the normal bound, A the long one: about 110 s of overlap.
   Now the hub waits for the latest end of every bound it committed (H2),
   and A shortens its window when it asks (A2).
3. **A machine that was paused.** Go's monotonic clock on Linux does not
   count a suspend, so a resumed agent saw its window still open. Now it
   counts on every clock (A4) and asks the hub after a gap.

### Orders found when the corrected rules were tried

4. **A second process of the same agent.** The first version gave "the same
   agent" its term back at once, since Talos runs one container per
   document. A copy of the agent's directory, or a machine cloned from its
   disk, is a second process of the same identity. Now a new process holds
   nothing (A5) and waits, unless it was handed over.
5. **A link process cut off from its store**, or paused. It went on
   answering renewals while a new process started on the same store, which
   after its quiet period could grant another agent. Now an answer needs a
   fresh owner row, counted on every clock (H6).
6. **A restore and a paused machine together**, or any paused machine whose
   clocks all stopped. Its claim of an open window is false, while the real
   holder's is true. H4 renews neither: this limits the overlap to what the
   pause made, and does not prevent it.

Checked and holding: a revoked holder whose answer is lost (the hub waits
the full bound, and a revoked agent cannot renew); two starts of the hub in
a row (each has its quiet period, and no earlier window outlives the first);
an agent that updates itself (it hands over before Talos starts the new
container); a claim from an agent the store says is revoked (refused, and
the others still wait the quiet period).

### Stated limits

- A pause between the check and the send longer than the margin. With no
  fencing token in Talos, S1 rests on time, as a Kubernetes Lease does.
- A machine paused, or cloned while running, whose clocks all miss the time.
- Two hub processes on two stores under one link CA, such as a restored copy
  run beside the original.
- A Talos call accepted before the window's end that acts after it, such as
  a reboot. The next holder reads the state first; Talos refuses a second
  apply on the same machine at the same moment.
- Root on a control plane, or a taken-over agent process.

## Part 2. A take-back met by an apply

The owner takes the manage mode back by removing the manage documents ([ADR
0255](../adr/0255-the-manage-mode-is-a-second-container.md)). Talos then
stops the manage container. The danger is that the removal does not stay: an
apply of the agent's, read before the removal and sent after it, puts the
documents back.

### The rules

- **M1.** The agent reads its own documents in the same call as the send,
  right before it.
- **M2.** A manage agent sends nothing after SIGTERM.
- **M3.** Every change of the engine is a try. If the configuration's
  version after the agent's send is not the one it read plus one, another
  apply met it: the try is not kept, so Talos takes it back, and the agent
  writes the mark of M4 as if the mode had been taken back.
- **M4.** `minosctl manage on` writes a new random grant into the manage
  container's arguments. On SIGTERM, a manage agent reads its own document;
  if it is gone, it writes "taken back at this grant" into its directory. A
  manage agent whose directory holds the mark for the grant it runs with
  writes nothing and says so. Only a new `manage on` clears it.
- **M5.** A control plane counts as carrying the mode only if its manage
  documents are there and its directory holds no mark for their grant.
  Unless every control plane counts, nothing is written anywhere. A control
  plane that is new (ADR 0260) does not count until the write that puts the
  agent's documents on it, and that write is the only one allowed meanwhile.
- **M6.** `minosctl manage off` checks after 30 s that no manage container
  is left, and repeats once.

### The orders

1. **The removal lands between the agent's read and its send.** The send
   puts the documents back. Talos stopped the container at the removal, so
   it wrote the mark (M4), or it sees the version jump (M3) and writes it
   then. The try is not kept and Talos goes back to the owner's
   configuration. Until then, and after, the mark keeps it silent, and M5
   keeps every other agent silent.
2. **An apply of the owner's lands during the agent's try.** It ends Talos's
   timer: nothing is taken back by itself, and that apply is the
   configuration. If it was the take-back, the mode is off. If it was
   another change made on a read of the try, the documents are back with
   their old grant, and the mark of order 1 stops them.
3. **The removal lands while the agent sends without a try** (the apply that
   keeps what runs). Nothing takes it back. The agent sees the version jump
   and marks itself: the documents stay, the container runs and writes
   nothing, until the owner's check or M6 removes them.

### What stays open

A machine that stops in the same second (a power cut, a kill), after the
send and before the mark is written, keeps documents the take-back removed,
unmarked. The owner checks after a take-back: `talosctl get containerstatus`
on every control plane. `minosctl manage off` does it (M6).

## Checks

- A randomized test of the term with fake clocks, delays, losses, restarts,
  restores, pauses and second processes. Its expected outcome is S1, written
  from this page and not from the code.
- A model in TLA+ beside the link protocol's, with one mutant for each
  numbered order of Part 1.
- One unit test for each order of both parts, red on the rule as first
  written.
- Stand trials: a power cut of the holder's machine; the link cut in the
  middle of an apply and of an upgrade, with Talos's log of calls on every
  control plane; the hub killed and started again, and once from an hour-old
  backup; a machine paused and resumed; an agent update watched every second
  for two processes; an agent applying in a loop while the manage documents
  are removed at random moments, counting how often they come back.
