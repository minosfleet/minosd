# 0195. Attach through the agents' address

Date: 2026-12-18

## Context

The attach line fetched the script, minosctl and the link from the hub's
public address. Some clusters' networks reach only the agents' address,
whose certificate key changes at every issue and cannot be pinned.

## Decision

- The agent link serves, to a connection without a client certificate,
  a closed list of paths besides the enrolment: `/attach/...`,
  `/attach.sh`, `/clients/...` and `/link-ca.pem`, with the public
  address's handlers and limits per source. Every other path is refused.
- Only a process that runs the API and the agent link and carries
  minosctl does so. A new link then also returns `viaAgents`: the link on
  that address, the SHA-256 of the served link CA and of the served
  attach.sh.
- `attach.sh --ca-sha256 SUM` reads the link CA without trust, stops
  unless its sum matches, and passes it to minosctl, which trusts that CA
  alone. curl may also trust its system's authorities (macOS does), so
  what curl fetches is held by sums: minosctl by the script's, attach.sh
  in the form without the release's script by `scriptSha256`.
- The panel asks which address the machine reaches and gives one line.
- The sums are of the served bytes, so a plain shell checks them.

## Consequences

- The link stays the credential; it is fetched once, whichever address.
- A link CA started over fails the links made before it.
- Split roles keep the public address or the join token.
- The agents' address tells strangers the hub's version, as the public
  one does; the two share the limits per source, and behind a balancer
  that hides the source all callers are one source.

Later: 2026-12-20, a new link without `viaAgents` says why
(`viaAgentsNotOffered`: `noMinosctl`, `otherProcess`), and the panel says
it. A hub without minosctl gets no line, which would fail on either
address, only minosctl with flags.
