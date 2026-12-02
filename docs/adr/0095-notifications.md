# 0095. Notifications: a closed list of events, stored by the hub, filtered by access at read, one read mark per caller

Date: 2026-12-02

Status: accepted. Builds on [ADR-0041](0041-disconnected-from-the-last-report.md),
[ADR-0067](0067-apply-requests.md) and [ADR-0022](0022-permissions.md).

## Context

The console's top bar has a bell: what happened in the fleet that a person
should look at, and what they have not seen yet. The hub already decides
when an apply request ends, when a cluster's agent goes silent or comes
back (computed at read from the last report time, and noticed by a watcher
in each API process) and when an agent says goodbye. Several hub processes
may run on one PostgreSQL, and each of them may notice the same event.

Ways to keep what was read: a mark per notification per person (more rows
and states, which the bell does not need), one mark per person as the
highest sequence number read, or marks kept in the browser (lost per
device, and not in the API).

## Decision

- A notification is one of a closed list: an apply request ended (with an
  outcome word: succeeded, failed, refused, stopped, canceled), a cluster
  went disconnected or came back from disconnected, an agent said goodbye.
  A new kind is a new decision. Observed changes are not in it: the
  cluster's history holds them.
- It holds a sequence number, its time, the cluster's id, its kind, and
  for an apply the outcome and the request's id: nothing from the cluster.
  Clients read the cluster's name from the cluster.
- It is written where the hub decides the event: in the transaction that
  makes an apply request final, in the goodbye's transaction, and by the
  attachment watcher. Its key is made from stored data (the request and its
  final state; the cluster and the report time it went silent after; the
  cluster and the session's epoch) and is unique in the table; the insert
  does nothing on a conflict. Every process may notice an event, and one
  row results. A transition is recorded only when a process sees it
  happen, never on a first sighting after a start.
- The store keeps the newest 100 of each cluster and the newest 1,000 of
  the hub, trimmed in the transaction
  that writes one. A notification goes with its cluster. Sequence numbers
  are never given twice (SQLite `AUTOINCREMENT`, a PostgreSQL identity
  taken under the store's write lock, so they commit in order).
- A caller sees the notifications of the clusters it may read, decided at
  each read with the rule of `GET /clusters`. The event stream carries a
  `notification` event under the same rule. There are no rows per person.
- One read mark per person (a browser session and the token of their
  `minosctl login` share it) and per token of the kind api. It only moves
  forward: a `PUT` sets the larger of the kept and the sent value, so the
  same request twice changes nothing; the database refuses an update that
  lowers it. It goes with its person or token. `GET` of the mark gives the
  count of newer notifications the caller may read: a list answers only
  `items` and `nextCursor`. The `PUT` takes `If-Match` like every replace;
  `*` is safe, because the mark cannot go back.
- Both tables are minosd-owned: the hub's own record, like the audit log;
  nothing a cluster needs.

## Consequences

- A Terraform data source can read the list, and a singleton resource can
  hold a mark.
- A hub that was down when an event happened, or that starts while a
  cluster is disconnected, does not notify it later.
- A mark is held at the newest notification the hub has: a client that
  sends a larger number cannot hide the notifications still to come.
- A notification can outlive its apply request (requests are trimmed to
  the newest 100 of a cluster): its link then finds nothing.
