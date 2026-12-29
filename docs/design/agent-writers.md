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

**S1.** At no moment are calls of two agents of one cluster in flight at
once. A call is one that changes a machine or a Kubernetes object; it is in
flight from its beginning until it has returned or its deadline has passed.

Only manage agents write. Observe agents hold no term.

### The figures

One bound. The agent's window is 210 s, the hub's wait 240 s, the quiet
period after a start of the hub 240 s. A renewal (`Keep`) every 10 s. The
rate error of any clock is taken as at most 1 % (ρ).

### The hub's rules

- **H1.** One term per cluster at a time, given to a manage agent. A term
  lives in the hub's memory only: the store holds no term, no holder and no
  time of one.
- **H2.** Another agent is granted only 240 s after the hub's last answer to
  the holder, counted on the hub's monotonic clock. A revocation does not
  shorten this.
- **H3.** A `HandOver` from the holder that names the current term ends the
  wait at once. Any other is ignored.
- **H4.** After any start the hub grants and renews nobody for the quiet
  period. An agent that holds a window may use it up to its end.
- **H5.** One link process serves a store, by a lock held for the life of
  the process: on SQLite an exclusive lock of the operating system on a file
  beside the database, on PostgreSQL a session-level advisory lock on a
  connection of its own. Taking the lock is a start (H4). On PostgreSQL
  every answer that grants or renews waits for a round trip on that
  connection begun after the request arrived.
- **H6.** Each renewal carries a counter the agent raises by one, and a
  random nonce. The hub answers a counter only when it is higher than the
  last one it answered for the term. A counter it answered before, arriving
  with another nonce, means two processes hold the term: the hub ends it,
  answers neither, and reports it. H2 still holds, so both may write up to
  their windows' ends, 3.5 minutes.

### The agent's rules

- **A1.** Its window ends 210 s after it sent the request that was answered.
  A late answer to an earlier request never moves the end back.
- **A2.** A call begins only while the window is open, with the window's end
  as its deadline.
- **A3.** Time is counted on the monotonic clock, the boot-time clock and
  the wall clock; the largest elapsed time counts. After a gap of more than
  two renewal periods on any of them, the agent makes a round trip to the
  hub before its next call.
- **A4.** The window and the term live in the process's memory only, never
  on a disk. A new process of the same agent starts with none.
- **A5.** On SIGTERM the agent begins nothing more, waits until every call
  in flight has returned, with its version check (M3), and only then sends
  `HandOver` and exits. If that does not fit before Talos kills it, it sends
  none and the hub waits its bound.
- **A6.** A step on the holder's own machine (its update, a reboot, an
  upgrade) is sent by the holder itself, in its window. When the call has
  returned, with its check, it hands over. From then on the process forgets
  its window and every request it sent before, so a late answer finds
  nothing; it begins no call and asks for no term, and ends itself 60 s
  later if the step has not ended it. Talos starts it again: a new process
  (A4), which asks for a term like any other and reads the state first. On
  one control plane this is the only way.
- **A7.** The session goes with the term: the holder reports and is given
  the work. The other agents stay connected and say every 30 s that they are
  ready, held in the hub's memory. In the observe mode there is no term: one
  agent reports, by the session as before, and the others stand by.

### Why S1 holds

Take a holder A. Its last answered renewal was sent at real time s and
answered at c, with c after s.

- By A1 to A3, every call of A has returned or passed its deadline by s +
  210/(1−ρ), at most s + 212.1 s.
- By H2, the hub grants another no earlier than c + 240/(1+ρ), at least c +
  237.6 s. The margin is 25 s.
- A hand-over is sent only once A's calls have returned (A5), so a grant at
  once adds no overlap. One that names an earlier term is ignored (H3).

Late and lost messages make it no worse. A counts from the send, so a late
answer only shortens its window. A renewal that reaches the hub after a
grant to another is refused. A lost answer leaves the hub waiting the bound
it committed, longer than A writes.

A start of the hub. The new process remembers nothing (H1). Every window the
earlier one gave began before the start and ends within 212.1 s of real
time, inside the quiet period, which lasts at least 237.6 s. Nobody is
granted or renewed in it (H4), so no window of the new process meets an old
one.

Two link processes on one store cannot both answer (H5). A paused one is
covered too. On SQLite it keeps the lock while paused, so no other process
answers, and a clock that missed the pause only makes it wait longer. On
PostgreSQL a paused process may lose its session; another takes the lock and
begins its quiet period. When the first resumes, its round trip fails and it
answers nothing. An answer it gave before the pause counts from the agent's
send, which was earlier than the second process's start.

A start of an agent. A new process has no window (A4). It waits like any
other agent, unless the old one handed over (A5). Talos starts a container's
replacement only after the old one is gone.

A second process holding the same term, from a machine cloned while running:
both renew, and a counter answered for one arrives from the other within a
few renewals (H6). Until their windows end, both may write: a stated limit.

### Orders of events that broke earlier versions

1. **A hub restored from an older backup.** The store named A as the holder;
   B had been granted since. Now the store holds no term (H1), and a start
   grants nobody (H4).
2. **A bound made shorter, its answer lost.** With two bounds, the hub
   counted the short one and A the long one. Now there is one bound.
3. **A machine that was paused.** Go's monotonic clock on Linux does not
   count a suspend, so a resumed agent saw its window still open. Now it
   counts on every clock (A3) and asks the hub after a gap.
4. **A second process of the same agent**, from a copy of its directory or
   of its disk. Now a new process holds nothing (A4), and a clone in memory
   is found by its counter (H6).
5. **A link process cut off from its store**, or paused, that went on
   answering while a new process granted another. Now the lock (H5).
6. **A hand-over with a call in flight.** A handed over at SIGTERM; B was
   granted, read and wrote; A's older call landed after B's. Now A hands
   over only when its calls have returned (A5). The same order with a
   process that lives on after its hand-over (a step on its own machine that
   did not end it): it took a late answer and wrote beside B. Now it forgets
   every earlier request (A6).
7. **A claim of an open window after a start of the hub.** A resumed
   machine's false claim got a fresh, real window. Now a start renews nobody
   (H4).

Three rules of an earlier version were tested and found to add nothing, and
are gone: the hub's latest end over all commits (each end is later than the
one before), the answer to the latest request only (counting from the send
is enough; without both, the search goes red), and answers dropped after a
hand-over: the process ends (A5) or forgets them (A6), which is that rule in
another form.

### What it costs

- After any start of the link process, no manage cluster writes for up to
  four minutes. A try that cannot be confirmed in that time is rolled back
  by Talos, and run again later.
- A hub away for more than 3.5 minutes in the middle of an apply rolls the
  try back.
- A holder whose process dies is followed after four minutes; one that stops
  in order hands over at once. A holder whose machine is down stops every
  write until it is back or removed (M5).
- A restored hub brings back the bindings revoked since its copy, for at
  most the seven days of their certificates.
- The hub decides who writes. A fault in the hub, or two link processes on
  two stores under one link CA, can give two writers. A restored or moved
  hub starts only after the old process has stopped.

### Stated limits

- A pause between the check and the send longer than the margin. With no
  fencing token in Talos, S1 rests on time, as a Kubernetes Lease does.
- A machine paused whose clocks all miss the pause.
- A clone in memory writes beside its original until its window ends, up to
  3.5 minutes after the hub found it.
- Two link processes on two stores under one link CA: a restored copy run
  beside the original, or a database failed over while the old primary still
  answers.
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

### The property

**T1.** Once a take-back has landed on any control plane, no agent begins a
send on a read made after it, until the owner turns the mode on again.

### The rules

- **M1.** `minosctl manage on` writes a new random grant into the manage
  container's arguments.
- **M2.** Before every send, tries included, the agent writes and syncs a
  record, "sending, grant G, read version v", into its own directory. A
  take-back removes the manage documents, not the directory; documents put
  back by a race mount it again. At its start a manage agent removes the
  records of grants other than its own.
- **M3.** After the send the agent reads that machine's version, as part of
  the call. At v+1 it clears the record. It clears it too when Talos refused
  the call before anything changed: the answer that another apply is in
  progress, or that the configuration is not valid. Any other error, one
  from a proxy, or no answer, keeps the record.
- **M4.** A record of the current grant means the mode was taken back. Every
  agent reads every control plane's records through Talos, with its own
  minted key, never through the hub. A directory that cannot be read counts
  as holding one.
- **M5.** A control plane counts as carrying the mode when its manage pair
  is there, with the grant of the others, and no record counts against it.
  Unless every control plane counts, nothing is written anywhere, workers
  included. A control plane that is new (ADR 0260) does not count until the
  write that puts the agent's documents on it, the only write allowed
  meanwhile.
- **M6.** The agent reads its own documents in the same call as the send,
  right before it, and leaves at least 10 s between two sends to one
  machine.
- **M7.** `minosctl manage off` and `manage on` name every control plane,
  new ones included, and check once, after 30 s. `off` fails naming each
  machine where a manage process is left; `on` fails naming each machine
  whose grant is not the new one, because an apply met it, and is run again.

### The orders

1. **The removal lands between the agent's read and its send.** The send
   puts the documents back. The version moved by two, so the record stays
   (M3), and every agent stops (M4). A try is rolled back by Talos after its
   time; a send without a try leaves the documents, silent, until the
   owner's check (M7).
2. **The agent dies between its send and its check.** The record stays. This
   fails closed: the mode is off until the next `manage on`.
3. **An apply of the owner's lands during the agent's try.** Any accepted
   apply that is not a try, one of equal text included, ends Talos's timer
   and keeps the try's change: the rollback never comes (tried on 1.15.0 for
   `no-reboot`). A take-back turns the mode off. The version moved, so the
   record stays.
4. **Any other apply between the read and the check**, the owner's `talosctl
   patch` of anything included, and an apply of equal text, which Talos
   reports as skipped and still counts. The record stays and the mode goes
   off. `manage on` brings it back.
5. **A take-back sent while an apply runs.** Talos refuses it, and the owner
   runs it again (M6 leaves room for that).
6. **The record's machine reset** (`talosctl reset` of EPHEMERAL), or
   removed from etcd because it is dead. The record goes with it, and the
   others read none. This is a stated limit, and the written way out of both
   ends with `manage on`, which gives a new grant.
7. **`manage on` met by an apply of the agent's** read before it: the old
   grant is back on that machine. M5 sees two grants and nothing is written;
   M7 says so.

Not counted as a take-back: a take-back in the staged mode, which moves
neither the active configuration nor its version until a reboot, and which
the published way never uses. By Talos's source it still ends a try's timer,
not tried. A refusal moves no version: tried for an apply in progress and an
invalid configuration.

### What stays open

A record lost with its machine (order 6). A take-back made by hand on some
control planes and not checked: documents put back by a send without a try
stay, silent. The owner checks with `talosctl processes` on every control
plane, ten seconds after the take-back: a container's status goes at once,
its process at SIGKILL at the latest. `minosctl manage off` does it (M7).

## Checks

- A randomized test of each part with fake clocks, delays, losses, restarts,
  restores, pauses and second processes. Its expected outcome is S1 or T1,
  written from this page and not from the code, and it is seen red once for
  each rule, with that rule broken.
- A model in TLA+ beside the link protocol's, with one mutant for each
  numbered order of Part 1.
- One unit test for each order of both parts, red on the rule as first
  written.
- Stand trials: a power cut of the holder's machine; the link cut in the
  middle of an apply and of an upgrade, with Talos's log of calls on every
  control plane; the hub killed and started again, and once from an hour-old
  backup; a machine paused and resumed; an agent update watched every second
  for two processes; an agent applying in a loop while the manage documents
  are removed at random moments, counting the refusals and how often they
  come back; a record read through Talos from another control plane.
