# 0040. The agent as a process: identity in its Secret, one pod by its Lease, full snapshots every period

Date: 2026-11-23

## Context

The agent's parts existed as libraries, and the manifest gave it a memory
volume for its key, which a new pod loses with a spent join token. It holds
`os:admin` and is held by its code alone
([0012](0012-agent-holds-os-admin.md)). client-go's leader election would
link the informers of every resource into it: 143 more packages.

## Decision

- `cmd/minosd-agent` takes what the manifest passes plus a period and a log
  level, and listens on nothing; its state is in its log.
- The identity lives in the Secret `minosd-agent-link`, key and certificate
  in one update, and in memory; no volume the pod can write. A Secret
  holding anything but an identity is neither used nor overwritten. A
  dry run precedes spending a token; an enrolment whose request is sent is
  carried to its end apart from the pod's work.
- One pod works at a time by the Lease `minosd-agent`, with our own small
  holder following client-go's rules: get and update only, a missing Lease
  reported, never created. The hub's session fences a second time.
- Full snapshots every 60 seconds by default, below the session timeout.
- A final answer (`revoked`, `unknown`, `certificate`) stops reporting, not
  the process; the agent enrols again when the owner puts a new token in
  its file, seen by the file's time and size.
- Talos is reached only through a package held to reads by its own test.

## Consequences

- A replaced pod keeps its identity and spends no token.
- A restart waits for the Lease and the old session: about two minutes.

Later: run on stands of 1.13 and 1.14 (`make stand-e2e`); renewal deadline
fix (2026-11-24); `Leave` ([0047](0047-agent-goodbye.md)); numbered
snapshots ([0056](0056-numbered-snapshots.md)); intent states
([0057](0057-cluster-intent.md)); `HandOver`
([0112](0112-the-session-goes-with-the-lease.md)); addresses from Talos
([0119](0119-talos-without-cluster-dns.md)); two pods
([0120](0120-two-agent-pods.md));
longer times ([0236](0236-the-lease-outlasts-an-api-server-restart.md)).

Later: 2026-12-29, on Talos 1.15 the identity is in the agent's directory
and a term of the hub replaces the Lease ([0259](0259-one-writer-by-a-term-the-hub-grants.md)).
