# 0065. The hub is ready only once it serves, and its start cannot wait unseen

Date: 2026-11-26

## Context

`/readyz` answered 200 whenever the store could be read, from the first
moments of the start, while the public listener and the agent link were
bound later. A client that waited for "ready" and signed in could find
nothing listening; the stand test failed that way in most starts on a loaded
machine, and its cleanup's stop then read as a stalled store. The start's
writes had no bound of their own.

## Decision

- `/readyz` answers 503 `starting` until every listener of the process is
  bound and handed to its server; Run binds them and loads the TLS
  certificate before it says ready, so a taken port or broken certificate
  stops the start first.
- The two start writes after the migrations (the link CA's record, the
  bootstrap admin) run with a one-minute bound, are logged after 5 seconds,
  and their error names the step and what ended it.

## Consequences

- Whatever waits for "ready" can send requests at once; `/healthz` still
  answers from the first moment.
- A hub whose store cannot be written at start stops with a reason (after
  about 5 seconds on SQLite, a minute at most on PostgreSQL) and is
  restarted by its orchestrator.
