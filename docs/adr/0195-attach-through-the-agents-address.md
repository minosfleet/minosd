# 0195. Attach through the agents' address

Date: 2026-12-18

## Context

The attach line fetched the script, minosctl and the attach link from the
hub's public address. Some clusters' networks reach only the address
agents connect to, so neither the line nor its flags worked there. That
address is served with a link certificate whose key changes at every
issue, so it cannot be pinned in the line.

## Decision

- The agent link serves, to a connection without a client certificate,
  a closed list of paths besides the enrolment: `/attach/...` (the link,
  its claim and progress), `/attach.sh`, `/clients/...` and
  `/link-ca.pem`. The handlers are the public address's own, with the same
  limits per source. Every other path is still refused.
- Only a process that runs both the API and the agent link does so; a new
  attach link then also returns `viaAgents`: the same link on the agents'
  address and the SHA-256 of the bytes served at `/link-ca.pem`.
- `attach.sh --ca-sha256 SUM` reads the link CA without trust, stops
  unless its sum matches, fetches minosctl trusting that CA alone and
  passes it as `--link-ca-file`. The panel asks which address the
  machine reaches and gives one line; a form without the release's script
  does the same check in the line.
- The sum is of the served bytes, not of the DER or the public key, so a
  plain shell can check it; the hub computes it over the bytes the same
  process serves.

## Consequences

- The link value stays the credential of the fetch on both addresses; it
  is fetched once, whichever address.
- A link CA started over makes the sum of a link made before it fail; the
  script says so and a new link is needed.
- Split roles keep the old path: the public address, or the join token.
