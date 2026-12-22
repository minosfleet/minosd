# 0095. Notifications: a closed list of events, stored by the hub, filtered by access at read, one read mark per caller

Date: 2026-12-02

## Context

The console's top bar has a bell: what happened in the fleet that a person
should look at and has not seen. The hub already decides when an apply ends,
an agent goes silent or comes back, and an agent says goodbye. Several hub
processes may run on one PostgreSQL, each noticing the same event.

## Decision

- A notification is one of a closed list: an apply request ended (with an
  outcome word), a cluster went disconnected or came back, an agent said
  goodbye.
- It holds a sequence number, time, cluster id, kind, and for an apply the
  outcome and request id: nothing from the cluster.
- It is written where the hub decides the event, with a key made from
  stored data that is unique in the table, so every process may notice an
  event and one row results. A transition is recorded only when seen
  happening, never on a first sighting after a start.
- The newest 100 per cluster and 1,000 per hub are kept; sequence numbers
  are never given twice and commit in order.
- A caller sees the notifications of the clusters it may read, decided at
  each read by the rule of `GET /clusters`.
- One read mark per person and per api token, only moving forward: a `PUT`
  keeps the larger value, and the database refuses a lowering. `GET` of the
  mark gives the count of newer notifications.

## Consequences

- A hub down during an event does not notify it later.
- A mark is held at the newest notification, so a client cannot hide those
  still to come.

Later: 2026-12-22, the mark a caller reads, and its tag, are the number of
the newest read notification the caller may read, and a `PUT` moves it only
to such a one: the kept number could stand on a hidden cluster's
notification and tell of it.
