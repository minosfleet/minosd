# 0039. A snapshot is assembled in memory and published in one commit; what a chunk may carry is checked by the hub

Date: 2026-11-23

Status: accepted. Refines [ADR-0020](0020-storage.md),
[ADR-0024](0024-agent-reports-are-checked.md) and
[ADR-0033](0033-agent-link-protocol.md).

## Context

An agent sends its view of a cluster as a snapshot in chunks
([ADR-0033](0033-agent-link-protocol.md), H2). The protocol's model runs
every transition of the hub in one database transaction, the assembly of a
snapshot included, and requires every commit to be durable. The store syncs
every commit and has one writing connection, so it takes about one commit
per sync of the disk ([ADR-0020](0020-storage.md)). A hub serves 10 to 200
clusters. A snapshot of n chunks committed chunk by chunk costs n syncs,
and the hub would keep partial snapshots that nobody may read.

Measured on the project's Linux stand (2026-11-23, `make commit-cost`: ext4
on the virtual disk of a WSL2 machine, the store as it ships,
`synchronous=FULL`, one run):

| What is committed | Median | 95th percentile | Commits a second |
|---|---|---|---|
| one row of 200 bytes | 1.09 ms | 1.23 ms | 941 |
| 6.4 MiB in 100 rows, one transaction | 4.94 ms | 25.2 ms | 158 |
| 400 KiB, one row (a chunk of that snapshot) | 0.62 ms | 1.57 ms | 1144 |

The figure is that stand's. A virtual disk may acknowledge a sync before
the drive under it has the data, and a network volume commonly takes
several milliseconds for one sync; neither was measured.

How others pay for durable small writes (read 2026-11-23 on the pages
named; the quotes were not checked a second time):

- **SQLite** has one writer at a time and, with `synchronous=FULL` in WAL
  mode, "an additional sync operation of the WAL file happens after each
  transaction commit" (sqlite.org/pragma.html, sqlite.org/wal.html). Its
  documentation names no group commit. What shares a sync is what shares
  a transaction: that is our reading of the rule, not a sentence of the
  page.
- **PostgreSQL** groups commits of concurrent sessions into one flush of
  its log; `commit_delay` (default 0) widens the group at the price of
  latency, "a setting of commit_delay that is too high can increase
  transaction latency by so much that total transaction throughput
  suffers" (postgresql.org/docs/current/wal-configuration.html).
- **etcd** batches the writes of its backend and commits them on a timer
  (`defaultBatchInterval = 100 * time.Millisecond`, `defaultBatchLimit =
  10000`, server/storage/backend/backend.go on its main branch); what
  makes a write durable there is its Raft log, not that batch.
- No sourced example was found of a system that batches reports of many
  agents into one durable commit. That part of what follows is reasoning
  from first principles and is labelled so.
- What goes wrong: with `synchronous=NORMAL` in WAL mode transactions
  "might rollback following a power failure" (sqlite.org/wal.html); a
  failed sync that is tried again can falsely report success
  (wiki.postgresql.org/wiki/Fsync_Errors).

## Decision

- **Chunks are assembled in the memory of the hub process. The last chunk
  publishes the snapshot in one transaction**: the view and its position,
  the mark of the stream, the gap marker, the objects, and what the API
  shows of the cluster. One snapshot is one commit, whatever its number of
  chunks. A `ChunkAck` of a chunk that is not the last says "taken", not
  "durable"; only the `ChunkAck` of the last chunk is given after a commit.
- **Why that keeps the protocol's properties.** The model keeps the
  assembly in the database, and differs from the code in one place: a hub
  that crashes between a `ChunkAck` and the publication. In the model the
  crash ends every connection, every agent must say `Hello`, and a `Hello`
  drops the assembly of an older epoch (H1.5). The assembly therefore
  survives a crash only for a chunk that was in flight across it. The code
  loses the assembly, answers such a chunk `NeedSnapshot(ChunkOrder)`
  unless it is the first, and publishes nothing: the same as when the
  network had lost that chunk, which the model allows. The price is that
  the agent sends its snapshot once more. Nothing that was acknowledged as
  committed is lost, because nothing is acknowledged as committed before
  the publication.
- **Bounds, because memory is now what an agent can fill.**
  - A chunk is at most 1 MiB on the wire, with at most 4096 objects and
    65536 fields, counted before it is decoded. A snapshot has at most 256
    chunks and 16 MiB on the wire.
  - A decoded chunk takes several times its size on the wire: a chunk of
    small fields about six and a half times (449 kB on the wire, 3.1 MB
    allocated by decoding it). The hub counts what it holds, by an upper
    estimate of the decoded size that a test holds against what decoding
    allocates (5.2 MB for that chunk), the last chunk included while its
    snapshot is being published. All assemblies together hold at most 40
    MiB counted so: between 3.5 and 17 MiB on the wire, by the shape of
    the chunks, and five snapshots of a cluster of 200 machines with
    generated configurations at once (715 kB on the wire, about 7 MiB
    counted). A chunk that would go over it is refused as overload and
    comes again later; a snapshot that would not fit that room by itself
    is refused as `size`, which is final.
  - **Why 40 MiB, and the bounds of a view below.** The chart gives the
    hub 256 MiB by default, and one certificate must not be able to get
    the hub killed for the whole fleet. The bounds are set so that the
    worst publication inside them takes under half of that, with
    everything it holds at once. Measured by a test
    (`TestTheWorstViewFitsTheHub`) on a snapshot at the bounds of a view,
    256 machines with 195 fields each, every value another digest, held
    against a view of the same shape: 40 MiB of room, which the snapshot
    is inside (17 MiB counted, 4 MiB on the wire), 17 MiB for the view
    before it, decoded, 53 MiB allocated by deriving and checking (all of
    it, garbage included, so no less than the peak), 4 MiB for the rows it
    is encoded into: 114 MiB of 256. One view is derived at a time in the
    whole hub, so that is the hub's figure and not one cluster's; a
    publication waits for another's, no longer than its request lasts.
    The shape is the worst that was found, not one proved to be the
    worst. The first users run 10 to 200 machines, and a generated
    configuration has about 90 fields a machine: about 18000 for 200. A
    cluster above the bounds needs a hub with more memory and other
    bounds, which are constants of the code today and not settings.
  - One chunk of a cluster is read and handled at a time. A second one at
    the same moment is refused as overload before its body is read, so one
    certificate holds one decoded chunk beside its assembly, not one per
    request.
  - An assembly goes with its epoch, with a chunk that is out of order
    (the agent starts its snapshot again after that answer anyway), and
    ten minutes after its first chunk. Room is made of an assembly past
    that deadline, or without a live session, before a snapshot is
    refused for room.
  - Not bounded: how often an agent sends a snapshot. A few certificates
    that each keep a large snapshot in flight can still hold all the
    room, ten minutes at a time.
- **No group commit across clusters yet** (from first principles, see
  above). At the measured cost one writer takes several hundred commits a
  second. Measured on the same stand through the whole path (`make
  commit-cost`: the link's listener, the check of every chunk, the view
  derived and checked, one commit): the snapshot of a cluster of 200
  machines as the agent's collector makes it from configurations that
  Talos generates (5051 objects, 17795 fields, 715 kB in two chunks) takes
  37 ms at the median from its first chunk to its publication, 41 ms at
  the slowest of 14, of which the last chunk, with the derivation and the
  commit, 23 ms. A fleet of 200 such clusters that all start again at once
  needs 200 commits of a `Hello` (0.2 s) and 200 publications: about
  eight seconds if they came one after the other. They need not: only the
  commit is in the store's one transaction, and the views of different
  clusters are derived at the same time; that was not measured, and
  neither was a cluster whose configuration is larger than the generated
  one. Grouping the commits of several clusters into one transaction
  would make one cluster's failed check undo another's commit, or need a
  savepoint for each. It is decided again, on a measurement, when deltas
  are built: they are the steady load.
- **A commit that fails publishes nothing and acknowledges nothing.** The
  chunk is answered "unavailable" and the agent sends it again.
- **What a chunk may carry is checked by the hub before it is kept**, in
  memory or in the store. The hub and the agent are built from one module,
  so the hub holds the same lists as the agent:
  - a value is exactly one of clear, digest or withheld;
  - a value in clear is taken only at a path where a list of a supported
    Talos line allows one, and only in the form the list names there; for
    what Talos reports about itself, only at the paths and in the forms
    the agent's collector uses;
  - a path of a configuration document that no list knows is refused, as
    a digest too: the text of a path is the agent's, and an unknown one is
    not kept;
  - the checks of [ADR-0024](0024-agent-reports-are-checked.md) stay under
    it as a second net.
  A chunk that fails is refused with the rule and the place, never the
  value, and the assembly it belonged to is dropped.
- **The net of [ADR-0024](0024-agent-reports-are-checked.md) lets one
  thing through that it refused**: the one entry of the lists that is in
  clear and named like a secret, `adUserPortKey` of a bond (a number of 16
  bits), by its path in its own document and in the legacy one. Every
  other value in clear at a field named like a secret is refused whatever
  it is, a boolean or a short number too. A test fails when the lists get
  another such entry.
- **The hub checks form, not truth.** A value in clear is one the lists
  allow, in the form they name; a digest is 32 bytes. The hub cannot tell
  what an agent put into those forms. An agent that is compromised, or
  one that somebody runs with the cluster's certificate, can carry other
  material out in well-formed values: the text of an enumeration, an
  image reference, 32 bytes that are no digest, a wide number, the choice
  between two spellings of one list position. What that reaches is the
  hub's store and whoever may read the cluster there; it is the agent's
  own cluster that it tells about. Narrowing the forms (closed
  vocabularies per path, one spelling of a position) is not done here.
- **The view is derived outside the store's write transaction.** The link
  reads the view the snapshot replaces, the hub derives and checks what
  the API shows, and only then does the one transaction begin; it holds
  the protocol's rules again and does not write over a view that is no
  longer the one that was read. The lock of the cluster's session is held
  across all of it. The derivation is one pass over the fields of the
  snapshot and ends with the request's deadline. A view holds at most
  256 machines, 50000 fields of configuration (250 a machine at 200
  machines) and 10000 distinct paths; a snapshot beyond that is refused
  before any work, as `size`. The agent reads up to 1024 machines in one
  pass: a cluster of more than 256 is refused until the bounds are
  raised. What is shown is bounded as well, with a note in the hub's log
  when something is left out: 5000 differences, 64 groups of one
  difference, 10000 machines named by all differences together, 1000
  changes of one snapshot. A snapshot is taken as a whole only: an object
  that stands in it twice (one machine, one kind, one name), in one chunk
  or in two, refuses it.
- **The view belongs to the binding whose agent published it.** A new
  attach has a new agent with a digest key of its own. Under it, a chunk
  that names the snapshot the old binding published is not answered as
  published, the first snapshot is held against nothing, and its gap
  marker says `NewStream` although the names may be the same. The store
  refuses a view that is not written under the active binding.
- **Four places where the code is stricter or plainer than the model**,
  none of which lets a chunk commit anything the model would not:
  - A chunk that is out of order drops the assembly; in the model the
    assembly stays, and the agent starts again all the same.
  - A chunk of the snapshot published last is acknowledged again in any
    later session of the same binding too. The model names a snapshot by its session as well,
    and would assemble and publish the same content once more; a snapshot
    has an id of its own on the wire, and the agent sends the unanswered
    last chunk again after a new `Hello`.
  - A snapshot that moves the view within its stream and declares no
    reason is refused as a request: its gap marker would have none.
  - `ChunkAck` of a chunk that is not the last is not a commit (above).
- **The published snapshot becomes the cluster's view.** The hub keeps the
  objects per machine (a cache) and derives from them what the API shows:
  machines, health, differences. A machine is named by its address: host
  names leave the cluster as digests
  ([ADR-0025](0025-agent-observation.md)), and the API's `hostname` holds
  the address.
- **Differences are computed by the hub from one snapshot**: machines of
  one role are grouped by the value at each path. All digests of one
  snapshot are of one key generation, so nothing is compared across
  generations. The old view is held against a new snapshot, to record
  changes, only when both are of one binding and one key generation. A
  machine whose configuration was not read in a pass is not compared, and
  keeps the time it was last seen.

## Consequences

- A crash, or a restart of the hub for an upgrade, costs every agent that
  was sending a snapshot one more snapshot.
- A hub older than an agent refuses the snapshots of that agent when the
  agent knows a configuration path the hub does not: the hub is upgraded
  first. The same holds for an agent that still sends a path of a Talos
  line the hub no longer has a list for.
- The hub needs memory for the snapshots in flight and for the one
  publication at a time: 114 MiB in the worst case that was measured,
  inside the 256 MiB the chart gives it. The snapshot of 200 machines
  measured above is 715 kB on the wire.
- When many clusters send their snapshots at once, most are told
  `overload` and come again: the room holds five snapshots of 200
  machines.
- A cluster of more than 256 machines, or with more than 50000 fields of
  configuration, cannot be observed with the bounds as they are.
- A machine that was never read shows the zero time as the time it was
  last seen.
- `Hello` still answers "send a snapshot" in every case and tells no
  position: deltas are not built, so there is nothing to resume.
- Gap markers are recorded and not yet shown by the API.
- Differences are every path whose value is not the same on all machines
  of a role. A path that differs by its nature (a host name, an address)
  is among them, so a role of two machines or more shows as drifted until
  such paths are reviewed onto a list of their own.
- A change is recorded only for a machine that is in both views, and at
  most 1000 for one snapshot.
- Which of the model's traces are tests: `internal/link/snapshot_test.go`
  names them per test (H2-binding, H2-epoch, H2-stream, H2-last-snap,
  H2-asof, H2-left-stream, H2-mark-history, H2-mark-left,
  H2-stale-position, H2-chunk-order, H2-snap, S3-assembly, H2-mark,
  H2-marker-jump, H2-marker-key, H2-compare, and the two not-durable rows
  of S4 and S13 as "only a committed publication counts"); the agent's
  half of A4 and of H2-stale-position is in
  `internal/link/linkclient/snapshot_test.go`, of A7 in
  `internal/agent/report/report_test.go`. Not tests yet, because what they
  break is not built: H2-window-reset, H2-marker-violation and S4-view
  (deltas and `Violation`), H2-mark-retention (no retention touches a
  mark; the store has no method that deletes one).
- Not measured: a disk with slow syncs, PostgreSQL, and the commit under
  load from the API's own writes. A histogram of commit latency is still
  owed.

Later (2026-11-23): a chunk of a snapshot that the session published before
the one published last is acknowledged again and changes nothing, like a
chunk of the snapshot published last. The agent numbers no observation, so
all its snapshots stand at one position and the mark does not stop a late
copy of an older one; before this, such a copy of a one-chunk snapshot was
published again and took the view back without a gap marker, and a late
copy of a first chunk replaced the assembly of the snapshot being sent. The
hub remembers the last eight snapshots of the current epoch of each
cluster, in memory: a copy of an older session is `Fenced`, and a copy
dies with the process that held its request. A copy that comes after
eight more publications of its session is still taken, and so is a late
copy of a snapshot that was never published (one the agent gave up on and
read again under a new name): nothing tells it from a new snapshot until
the agent orders its snapshots. The model has no
such rule: what a snapshot contains is abstract there.

Later (2026-11-24): the one place where views are derived and written is
timed: `minosd_link_publication_gate_wait_seconds` (from asking for it to
holding it, or to giving up when the request ended) and
`minosd_link_publication_gate_held_seconds` (from taking it to giving it
back, for every publication that took it, published or not). Under load
the wait is nearly all of a publication's time: in one run with 200
clusters of 20 machines publishing at once on Linux, a publication took
about 1.2 s at the 95th percentile and the wait for its turn about 1.1 s,
while a turn was held about 8 ms and the store's writer was waited for
0.1 ms. Runs on that machine differ by about a third (an earlier one: 661
ms for a publication at the 95th percentile). The wait's 95th percentile
above 1 s, a queue about a second long, is the first limit of the hub's
capacity ([the hub](../hub.md#capacity)).

Later (2026-11-24): the hub no longer computes differences between the
machines of a role; the grouping, its bounds and its notes are gone
([ADR-0051](0051-no-comparison-of-machines-of-a-role.md)). The bounds of a view and the changes stay.

Later: 2026-11-25. The agent reads at most 256 machines of a cluster, the
bound of a view, not 1024: a cluster with more is reported with its first
256 and a problem that says so, and the agent logs a warning; it is not
refused. Views are published through one gate in the whole hub, held from
the derivation to the commit, so the views of different clusters are not
derived at the same time, as the measurement of a fleet starting again
above supposed.

Later: 2026-11-25. The agent numbers its snapshots for a hub that says in
its session that it takes them, and drops a snapshot read before a session
when a session is granted. The mark of the stream then refuses every late
copy of a numbered snapshot that is older than the view; one that arrives
before a later read was published is published and then overtaken, so the
view moves forward, never back. The three cases above in which a copy
takes the view back remain only for agents that number nothing
([ADR-0056](0056-numbered-snapshots.md)).

Later: 2026-11-25. The store keeps the newest 1,000 gap markers of each
cluster: the write of a marker deletes the older ones in the same
transaction, so the bound holds after every commit with nothing to
schedule. The store's trigger allows that delete and the one of a deleted
cluster, and still refuses any update and any other delete.
