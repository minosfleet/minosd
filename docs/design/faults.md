# Faults injected in the hub's tests

The hub's tests make its storage and its network fail on purpose and hold
it to the same rules after every failure. The faults enter through the
code's own interfaces, from two test kits that no package of the product
imports (`TestOnlyTestsImportTheKits` in `internal/faults` fails when one
does). Nothing in the product carries a failpoint or a switch for them.

## The kits

- `internal/faults/faultstore` wraps a `store.Store`. Every step through
  it is counted: the beginning of a read or a write, each query of
  `store.Queries`, and the commit of a write. `Arm(n, class)` fails step
  `n`, once; `ArmNext(point, class)` fails the next step at a point. The
  error has the form the SQLite store returns: the SQLite driver's own
  error, provoked once per test process (a lock held by another
  connection, a database that may not grow, a file system that fails its
  reads), wrapped as the store wraps it. A failed commit is made before
  the real one, as an error of the transaction, so the store rolls it back:
  the kit models a commit that failed and wrote nothing. (SQLite may leave
  a transaction open after a failed commit; the store's own path for that
  is not exercised.) `Log` records each step's transaction and query.
  `Dump` reads every row of a database
  file, for a comparison before and after a call.
- `internal/faults/faultnet` wraps a `net.Listener`, under the link's real
  TLS and HTTP stacks. Its connections suffer a fault set at any moment.
  `Blackhole` makes the connections open at that moment silent both ways,
  without a reset, as a lost route or a dropped NAT mapping does.

## The faults

| Class | Where it enters | What it models |
|---|---|---|
| Busy | the store, at any step | the database locked past the busy timeout (`SQLITE_BUSY`) |
| Full | the store, at any step | a full disk (`SQLITE_FULL`) |
| I/O | the store, at any step | a read or a write the system failed (`SQLITE_IOERR`) |
| Cancelled | the store, at any step | the caller's context ended during the step |
| Latency | the network, every write | a slow link |
| Reset after K bytes read | the network | the request cut by a reset, anywhere in the handshake or the request |
| Reset after K bytes written | the network | the reply cut by a reset |
| Closed after K bytes written | the network | the reply cut short by an orderly close |
| Stall | the network | nothing arrives until the caller's deadline |
| Cut | the network, at a chosen moment | the reply lost after the hub committed (the moment is the commit itself) |
| Blackhole | the network, at a chosen moment | a connection that goes silent without a reset |

## The rules held after every failure

- The caller is told: the agent gets an error it tries again after, never
  a refusal that stops it or sends it to its owner; the API answers with a
  server error, or 401 while the credential is being checked.
- Nothing half-written: every table holds what it held before the call.
  The API may add one audit row, which records the answer given. A call of
  the API that failed in its audit entry, after it was handled, leaves the
  object either as before or wholly changed.
- No secret in the error, in the answer or in the log: the join tokens, the
  CA's and the agent's private keys in several encodings.
- The same call with no fault, sent again to the same hub, then succeeds
  once: no second publication, no view going back, no epoch given twice,
  no new session needed for a snapshot sent again.

## The tests

| Test | Package | What it sweeps |
|---|---|---|
| `TestEnrolmentUnderEveryStoreFault` | `internal/link` | an enrolment, each class at every step |
| `TestHelloUnderEveryStoreFault` | `internal/link` | a Hello, each class at every step |
| `TestASnapshotUnderEveryStoreFault` | `internal/link` | a snapshot in three chunks, each class at every step, sent again from the chunk not acknowledged |
| `TestEnrolmentUnderNetworkFaults` | `internal/link` | an enrolment cut at every 97th byte, read or written, reset or closed |
| `TestHelloUnderNetworkFaults` | `internal/link` | a Hello, the same |
| `TestASnapshotUnderNetworkFaults` | `internal/link` | a snapshot, the same, then sent again |
| `TestARepliesLostAfterTheCommit` | `internal/link` | the answer to an enrolment, a Hello and the last chunk lost after the commit |
| `TestASlowAndAStalledNetwork` | `internal/link` | latency on every write; a stalled reply, then the network back |
| `TestTheAPIUnderEveryStoreFault` | `internal/hub` | create, replace and delete a cluster, issue and delete a join token, through the whole handler, each class at every step; the step's place (the credential's read, the audit entry) from a run with no fault |

Each was seen failing against a change of the product that broke what it
holds: a store error answered as success in the Hello, the enrolment, the
publication and the API's transactions; a failed connection classed as a
final refusal in the agent's client.

## What the faults show

- An enrolment whose answer is lost after the hub committed it has spent
  its join token: the same token is then refused, and the owner issues
  another. The next enrolment replaces the binding the agent never got;
  there is never more than one active binding.
- A call of the API that was handled and could not be written to the
  audit log is answered with a server error that says it may have taken
  effect; the caller reads the object to find out. A join token issued so
  is never shown.
- A store that fails while a credential is checked is answered 401, the
  one answer for every credential that is not accepted.
