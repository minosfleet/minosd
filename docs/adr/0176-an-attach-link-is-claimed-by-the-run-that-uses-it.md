# 0176. An attach link is claimed by the run that uses it

Date: 2026-12-16

## Context

The attach line (0175) runs `minosctl`, which asks its questions in a
terminal before it fetches the link and so mints the join token. Until
then a copy of the line (a shell's history, a second terminal) could
fetch it first. The console wants to show where the run is.

## Decision

- A run makes an ed25519 key and holds it in memory only. Its first
  request, `POST /attach/<value>/claim`, binds the key, the host name it
  gives and its source address to the link, in one write; the claim is
  signed by that key. Nothing is minted. The answer names the cluster,
  its id, the hub's version and its manage image.
- From then on the link takes only requests signed by that key. The
  signature covers the method, the path as sent, the time and the
  SHA-256 of the body, under a fixed prefix. The time must be within five
  minutes of the hub's clock. A claim again by the same key gets the
  same answer.
- Another key, an unsigned fetch or a stale signature gets 409. The
  answer names when the link was claimed and the host the run gave. It
  is audited and spends nothing.
- `POST /attach/<value>/progress` keeps a step of a closed list with
  counts, versions and the mode; a step reported again replaces itself.
  Reports are taken while the link is claimed and for an hour after its
  fetch. Reads of the link show the state `claimed`, the claim's time and
  host, and the steps; the address only in the audit log.
- A claimed link stays a link that is not fetched: it expires with its
  life, a new link ends it, and an enrolment ends it.
- A link nobody claimed is fetched as before (`--link`, scripts).

## Consequences

- A copy of the line run after the claim cannot spend the link; one
  that fetches first spends it, and the run says so.
- The hub keeps the run's public key, host name and address: nothing
  secret.
- The new state and fields are additive to the contract.
