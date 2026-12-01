# 0065. The hub is ready only once it serves, and its start cannot wait unseen

Date: 2026-11-26

Status: accepted. Refines [ADR-0023](0023-hub-process.md).

## Context

The ops listener served `/readyz` from the first moments of the start,
and `/readyz` answered 200 whenever the store could be read. The public
listener and the agent link were bound later, after the API was built and
the bootstrap admin's write was done: tens of milliseconds on an idle
machine, more under load. A client that waited for "ready" and then signed
in could find nothing listening there. The stand test did exactly that and
failed in most of its starts on a loaded machine; its cleanup then stopped
the hub, whose start ended with an error from its next call into the
store ("context canceled"), which read as a stalled store.

The writes of the start (the link CA's record, the bootstrap admin) had no
bound of their own: a write that waits for the store's one writer waits
until its context ends, and nothing said so.

## Decision

- `/readyz` answers 503 `starting` until every listener of the process is
  bound and handed to its server: the public listener when it serves the
  API, the agent link when it runs the gateway. Run binds them itself (and
  loads the TLS certificate) before it says ready, so a taken port or a
  broken certificate stops the start before anything says ready.
- The two start writes after the migrations (the link CA's record and the
  bootstrap admin) run with a bound of one minute and are logged when they
  have not finished after 5 seconds. Their error names the step, and says
  whether the bound or the hub's stop ended it. On SQLite the store's own
  5-second busy wait usually ends a blocked write first, with an error
  that names the step. The migrations and the first ping keep their own
  waits (SQLite's busy wait, the PostgreSQL migration wait).

## Consequences

- A load balancer or a probe that waits for "ready" can send requests at
  once. `/healthz` is unchanged: it answers from the first moment, so a
  slow start is not killed by the liveness probe.
- A hub whose store cannot be written at its start stops (on SQLite after
  about 5 seconds, on PostgreSQL after at most a minute) with a reason, and its orchestrator starts it again, instead of waiting
  for ever with nothing in its log.
