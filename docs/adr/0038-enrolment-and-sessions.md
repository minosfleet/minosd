# 0038. Enrolment on the link's own port; sessions as an epoch in the store and a timer in memory

Date: 2026-11-23

Status: accepted. Refines [ADR-0017](0017-agent-link.md),
[ADR-0033](0033-agent-link-protocol.md) and [ADR-0035](0035-link-ca.md).

## Context

The link's listener was built to refuse, at the TLS handshake, every
client that shows no agent certificate of the hub's link CA
([ADR-0035](0035-link-ca.md)). An agent that is attached for the first
time has no certificate: it has a join token and a key it just made
([ADR-0017](0017-agent-link.md)). It must reach the hub once without one.

The protocol ([ADR-0033](0033-agent-link-protocol.md)) says what a session
is and which of its writes must be durable. Its model does not cover the
join and the renewal of a certificate, and it leaves open where the hub's
code keeps what the model calls the session and its timer.

Facts that bear on it (2026-11-23):

- **The record already names the network of an agent**: behind NAT,
  outbound only, often port 443 only. Every further port an agent must
  reach is one more rule in somebody's firewall.
- **What an unauthenticated peer can reach is the same code either way.**
  A second port for enrolment would be served by the same process, the
  same TLS and HTTP libraries and the same decoder as the port beside it.
- **How comparable projects let a newcomer in** (from memory of their
  documentation; not re-read for this record, and not fact-checked): Kubernetes takes a bootstrap token on the
  API server's one secure port, which asks for a client certificate and
  does not demand one, and authorises per request; k3s serves its join on
  the supervisor's one port; SPIRE attests a new agent on the port of the
  server API. None of them opens a second port for the first contact.
- **connect-go v1.21.1** (2026-10-14, Apache-2.0) is the latest release of
  the v1 line and is the version [ADR-0017](0017-agent-link.md) named. Its
  known issue at this version, recorded in
  [dependencies.md](../dependencies.md) from an earlier reading and not
  re-read for this record: a compressed message is expanded past the read
  limit, and a Connect unary body that does not end is read on. The fix is
  in the v2 line only.
- **A join token** is 256 random bits, kept by the hub as a hash, single
  use, valid for at most 24 hours ([ADR-0017](0017-agent-link.md)). The
  hub's API issues and revokes them; one rule decides whether a token
  still counts.

Weighed, for how an agent without a certificate reaches the hub:

- **A second port, for enrolment only.** The link's port would keep its
  handshake as it was. The price: a second address in the attach material,
  a second Service port and firewall rule, and an agent that cannot enrol
  where only one port is open. What it buys is protection against one
  mistake, a call of the link mounted where a connection without a
  certificate can reach it; the per-request check of the certificate
  stands behind that mistake on a single port as well.
- **The same port, told apart by a TLS extension** (a protocol name of its
  own in ALPN, as ACME's TLS-ALPN-01 does). Separation at the handshake
  without a second port, but a construction of our own in the one place
  that must be boring, and one more thing a middlebox can drop.
- **The same port; a connection without a certificate reaches one call.**
  What the comparable projects do.

Weighed, for when a new binding replaces the one before:

- **When the owner creates a join token.** The model's attach is the
  owner's act. But a token that is created and never used would cut off a
  working agent, and the API would have to learn that creating a token is
  destructive.
- **When the token is spent.** The token is the owner's word, carried by
  the agent; the old binding works until the new agent has its
  certificate, and both changes are one transaction.

Weighed, for the wire format: gRPC, gRPC-Web and the Connect protocol, all
of which the library speaks, with protobuf or JSON, compressed or not; or
one of them.

## Decision

- **Enrolment is a call on the link's own port.** The handshake asks for a
  client certificate and no longer demands one. A certificate that is
  shown must still be an agent certificate of the link CA, or the
  handshake fails as before.
- **A connection without a certificate reaches the enrolment and nothing
  else.** Every other path and method on it is answered `certificate`
  (401) before any record is read. A connection with a certificate does
  not reach the enrolment: a certificate never stands in for a join token.
  Behind that rule the per-request check of the certificate stands
  unchanged, and behind that each call refuses when it was reached
  without a verified identity. Each of the three is tested with the
  others out of the way.
- **Enrolment decides nothing from what it is sent** except whether the
  join token counts and which public key to sign. The cluster is the
  token's. The binding is new and made by the hub. The certificate request
  must be, to the byte, the one the hub expects for that cluster
  ([ADR-0035](0035-link-ca.md)); a request for another cluster is refused
  and does not spend the token.
- **One transaction does all of an enrolment or none of it**: the token is
  spent, every other unused join token of the cluster is revoked, the
  binding the cluster had is revoked, the new binding is
  recorded pending, the certificate is signed, the binding becomes active.
  The certificate leaves the hub after that transaction is synced. The
  rule for a token is one function, used by the API's code and by the
  link.
- **A join token that does not count gets one answer**, whatever is wrong
  with it: unknown, used, expired, revoked, of a cluster that is gone, or
  not in the form of a token. It is refused on a read; only a token that
  could be spent takes the store's one writer.
- **Renewal** is a call over a connection authenticated with the
  certificate in use. The hub signs for the cluster and the binding that
  the per-request check verified, and for no other; the request chooses
  the key. An agent renews after a third of its certificate's life, with a
  new key, and keeps the old identity until the new one is saved.
- **The epoch is the cluster's, in the store.** One row per cluster holds
  the epoch and the binding and stream its session was granted to. The
  database refuses an update that does not raise the epoch, and a session
  for anything but the active binding of that cluster. Revoking a binding
  ends the epoch of its cluster in the same statement, by a trigger, so no
  code path can revoke and leave a session. The row goes only with the
  cluster's record: a detach and a new attach go on from the epoch.
- **The session timer is in the hub's memory**: per cluster, when the hub
  last heard of the session of which epoch. A session is live while that
  epoch is the store's and the time is within the session timeout (90
  seconds). A hub that starts again has heard of nothing, so it has no
  live session; an epoch the database ended is no longer the one memory
  heard of. The timer is written only after the transaction of a `Hello`
  is committed.
- **`Hello` holds the binding against the record again inside its own
  transaction**, the one that grants. The per-request check ran before
  it, on another view of the store.
- **The wire has one form**: unary calls of the Connect protocol, POST,
  `application/proto`, not compressed, a body of at most 16 KiB cut at a
  hard cap, a deadline on the connection. Anything else is refused before
  the library decodes it. gRPC and gRPC-Web are not served.
  [ADR-0017](0017-agent-link.md) named gRPC with the Connect protocol as a
  fallback; with unary calls only, the Connect protocol does the same over
  HTTP/1.1 and HTTP/2, and one form is what can be guarded against the
  library's known issue.
- **A refusal names its reason in a response header**
  (`Minosd-Link-Refused`), whichever layer refused, and the agent's client
  reads it there. `Busy` is an answer of `Hello`, not a refusal of the
  transport.
- **The agent's client is a package of its own.** Of this repository it
  imports the generated protocol and the certificate package, which it
  shares with the hub and which also holds the hub's signing code; it
  imports nothing of the hub's listener, store or API, and a test holds
  that list. It uses no proxy from the environment and follows no
  redirect. It trusts the hub through the pinned CA certificates and nothing
  else, takes the join token as the path of its file, and keeps a
  certificate the hub answers with only when it is for the key it asked
  for, of the pinned CA and for its own cluster. The hub's clock rules a
  certificate's dates: one that begins ahead of the agent's clock is kept,
  one that has ended is not. It tells apart, as errors of their own, an
  address that does not show a certificate of the pinned CA and a hub that
  refuses the agent's certificate at the handshake: both may need the
  owner, where other failures pass. The second is named only for a call that showed the agent's
  certificate on a connection whose hub certificate verified against the
  pin, and that a TLS alert then ended: an alert from something that
  proved nothing is a failure like any other, and so is an alert to the
  enrolment, which shows no certificate. It is a hint for the owner, never
  final by itself, and it is not complete: a refusal that shows as a
  closed connection looks like any failed network.

## Consequences

- **A stranger completes a TLS handshake with the link** and can send it
  HTTP requests; before, a stranger was stopped at the handshake. What a
  stranger gets is one call that needs 256 random bits, and a refusal for
  everything else. The count of refused handshakes no longer includes
  clients without a certificate; those count as `certificate`.
- **Enrolments are bounded in number, not in rate.** Eight may be at work
  at once; further ones are refused (`overload`). The place is taken after
  the request's body was read, so a caller that opens the call and sends
  nothing holds a connection until its deadline (15 seconds) and no place.
  What a connection without a certificate is refused is logged at debug
  level only. An enrolment that fails on the hub's store is not a refusal
  of the caller and is logged as an error. There is no
  limit per source address and none per agent for `Hello` or renewal: an
  agent that holds a certificate can make the hub sync a new epoch as
  fast as it asks. Limits per agent come with the reports.
- **A certificate lost on its way costs a join token.** The token is
  spent when the transaction commits; if the answer does not arrive, the
  agent has no certificate and the binding has no holder. The owner issues
  another token. The same holds for an agent that cannot save its new
  identity.
- **The old agent is cut off the moment a new one enrols**, not when the
  owner creates the token. Until then both the old certificate and the
  unused token work.
- **An enrolment ends the other unused join tokens of its cluster.** A
  token that was issued and left lying cannot replace the agent later. A
  token issued after the enrolment can: whoever holds it enrols as that
  cluster's agent and cuts the current one off, until the token is used,
  revoked or ended.
- **An agent whose clock is more than seven days ahead of the hub's loses
  its join token.** The certificate it is answered with has ended by its
  own clock, so it keeps no identity, and the token is spent. A clock that
  is behind costs nothing.
- **A copy of an agent's key that renews beside the agent** keeps renewing
  until the binding ends ([ADR-0035](0035-link-ca.md)); renewal has no
  count and no record.
- **Enrolment and renewal are not in the audit log.** They are logged, with
  the cluster, the binding and the id of the join token, never the token.
  An audit entry needs an actor kind for an agent in the API's contract.
- **Not built by this record**: reports, heartbeats, the view and its
  position. Until they are, a session is kept alive by nothing but a new
  `Hello`, every session starts with a snapshot, and no `Hello` is told a
  position. The hub's settings have no value for the session timeout.
- **Several hub processes on one store** each have a timer of their own,
  as [ADR-0033](0033-agent-link-protocol.md) states; nothing here changes
  that.
- **The fault-injection test of durability is still not written**
  ([ADR-0033](0033-agent-link-protocol.md)): that an epoch, a binding and
  a spent token survive a power loss rests on the store's sync setting.
- The traces of the protocol's model that concern `Hello` and the attach
  are tests of the hub by name; the table in
  [the hub](../hub.md#the-agent-link) lists them.

Later (2026-11-23): a certificate that is due again as soon as it is renewed means the agent's clock is ahead of the hub's by more than a third of the certificate's life. The agent then waits half of what is left of the new certificate by its own clock before it renews again, at least one second, and logs a warning to check the node's clock: the certificate is renewed before that clock calls it ended. A clock ahead by the whole life still finds each certificate ended and stops the agent. [The agent](../agent.md) describes it.

Later (2026-11-24): an agent whose own Deployment is going ends its session with a goodbye (`Leave`), taken only from the active session; the session then ends as when its timeout passes. See [ADR-0047](0047-agent-goodbye.md).

Later (2026-12-06): a pod that gives up the agent's Lease without a goodbye ends its session with a hand-over (`HandOver`), taken only from the active session; the session then ends as when its timeout passes, and nothing else changes. See [ADR-0112](0112-the-session-goes-with-the-lease.md).
