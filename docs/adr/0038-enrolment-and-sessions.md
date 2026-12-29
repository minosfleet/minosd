# 0038. Enrolment on the link's own port; sessions as an epoch in the store and a timer in memory

Date: 2026-11-23

## Context

The link's handshake refused every client without an agent certificate
([0035](0035-link-ca.md)), but a newly attached agent has only a join token
and a fresh key ([0017](0017-agent-link.md)). Agents often reach only
port 443; comparable projects take newcomers on their one port. The protocol
([0033](0033-agent-link-protocol.md)) left open where sessions live.

## Decision

- Enrolment is a call on the link's own port. The handshake asks for a
  client certificate without demanding one; a connection without one
  reaches enrolment and nothing else, and a certificate never stands in for
  a join token.
- Enrolment decides only whether the token counts and which key to sign;
  one transaction spends the token, revokes the cluster's other unused
  tokens and old binding, records the new binding and signs. A token that
  does not count gets one answer whatever is wrong with it.
- Renewal runs over the certificate in use, for its own cluster and binding,
  after a third of its life, with a new key.
- The epoch is the cluster's row in the store; the database refuses an
  update that does not raise it, and revoking a binding ends its epoch by a
  trigger. The session timer (90 s) is in memory.
- The wire is one form: unary Connect calls, `application/proto`,
  uncompressed, bodies capped at 16 KiB; gRPC is not served.
- A refusal names its reason in `Minosd-Link-Refused`.

## Consequences

- A stranger completes a TLS handshake and reaches one call that needs 256
  random bits. Eight enrolments at most run at once.
- A certificate lost on its way costs a join token; the old agent is cut
  off when a new one enrols.

Later: `Leave`
([0047](0047-agent-goodbye.md)); `HandOver`
([0112](0112-the-session-goes-with-the-lease.md)). 2026-12-19: a machine of a config import
read has its own cap, its declared 1 MiB and 64 KiB, beside the chunk's
and the reports'.

Later: 2026-12-29, on Talos 1.15 an attach binds every agent in one call and
revokes none ([0258](0258-each-agent-has-its-own-identity-towards-the-hub.md)).
