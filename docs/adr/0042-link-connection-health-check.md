# 0042. The agent checks its connection to the hub with HTTP/2 PINGs

Date: 2026-11-23

## Context

The agent calls the hub over one pooled HTTP/2 connection, which can go
silent without a reset (a lost route, a dropped NAT mapping, a frozen
peer). A fault-injection test showed every later call ending at its
deadline on the dead connection; Linux gives up retransmissions only after
about 15 minutes. Go's `HTTP2Config.SendPingTimeout` sends a PING after that
much silence and `PingTimeout` closes the connection without an answer;
without the first there is no check. The hub's server answers PINGs from
the connection's own loop.

## Decision

- Both of the agent's transports, enrolment and link, send a PING after 20
  seconds without a frame read and close the connection when no answer
  comes within 10. A dead connection lasts at most 30 seconds after its last
  frame, inside the 90-second session.
- The numbers are fixed in the agent; the library takes shorter ones for
  tests.
- The hub is unchanged: it already releases silent connections by its read
  and idle timeouts.

## Consequences

- An idle connection costs one PING every 20 seconds until the hub closes it.
- A hub whose handlers hang while its loop answers is not caught by this.
- A live path that does not answer for 10 seconds is taken for dead and the
  call is retried on a new connection.
