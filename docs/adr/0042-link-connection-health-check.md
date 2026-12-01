# 0042. The agent checks its connection to the hub with HTTP/2 PINGs

Date: 2026-11-23

Status: accepted. Refines [ADR-0038](0038-enrolment-and-sessions.md) and
[ADR-0040](0040-agent-process.md).

## Context

The agent calls the hub over one pooled HTTP/2 connection. A connection
can go silent without a reset: a route is lost, a NAT mapping of an idle
connection is dropped, the peer's process or its HTTP/2 loop is frozen. A fault-injection test that
drops everything on an open connection, with no reset, showed what
followed: every later call went out on the dead connection and ended at
its deadline. The kernel gives up its retransmissions after about
15 minutes on Linux, and never while something on the path still
acknowledges. Go's HTTP/2 client has its own guard for this, holding
back a slot for each call cancelled on a connection that has read nothing
since; it dials anew only once those slots reach the number of streams
the hub allows at once, 250 with Go's defaults.

Facts that bear on it (Go 1.27.4, the toolchain the module names; read in
its documentation of `net/http.HTTP2Config` and in its source):

- `http.Transport.HTTP2` takes an `HTTP2Config`; its `SendPingTimeout`
  sends a PING when nothing has been read from a connection for that
  long, and `PingTimeout` (15 seconds when zero) closes the connection
  when no answer comes. The HTTP/2 client inside `net/http`, used when
  `ForceAttemptHTTP2` is set with a TLS configuration of our own, reads
  both. Without `SendPingTimeout` there is no check.
- The hub's HTTP/2 server answers a PING from the connection's own loop,
  beside any call that is slow in its handler.
- The hub releases a silent connection by itself: a call on it ends at
  the listener's read timeout (30 seconds), and a connection with no call
  is closed after its idle timeout (2 minutes). This is read in Go's
  source and not run in a test.

## Decision

- **Both transports of the agent, enrolment and link, send a PING after
  20 seconds without a frame read and close the connection when no answer
  comes within 10 seconds.** A dead connection is left at most 30 seconds
  after its last frame: no longer than one call's own limit, well inside
  the 90 seconds of a session, far inside the five minutes after which
  the hub shows the cluster disconnected. The calls on it fail at once
  and the next call dials.
- The numbers are fixed in the agent, not settings of the owner. The
  client library takes shorter ones for tests.
- The hub is not changed: it already lets a silent connection go.

## Consequences

- An idle connection costs one PING and its answer every 20 seconds,
  until the hub closes a connection with no call for two minutes (its
  idle timer is reset by a finished call, not by a PING). A hub whose
  handlers hang while its HTTP/2 loop answers is not caught: those calls
  end at their own 30-second deadline.
- A live path that does not answer a PING for 10 seconds is taken for a
  dead one: the call on it fails and is tried again on a new connection.
- A connection that HTTP/1.1 was negotiated for has no PING. The hub
  offers HTTP/2, and Go's client does not use again an HTTP/1.1
  connection whose call ended at its deadline (from memory of its source,
  not re-read and not run in a test).
