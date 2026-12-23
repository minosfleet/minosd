# 0061. Attach from the console: a one-time link the hub serves once

Date: 2026-11-25

## Context

Attaching with `minosctl attach` means downloading the CA, issuing a join
token, writing it to a file and running several commands. The console
should get the owner there with a copied command without weakening the
token's guarantees. The Talos feature can be set only through the Talos
API, so it cannot be part of that command. Comparable hubs serve manifests
from a URL; their advisories show reusable tokens in URLs and CAs trusted on
first use.

## Decision

- Two commands, Talos first: the `talosctl patch` of the owner's line, then
  one `kubectl apply`. `minosctl attach --apply` stays the careful path.
- An attach link is an API resource under its cluster; its address appears
  only in the creating response. The hub keeps its hash, expiry (15 minutes
  to 24 hours), creator, fetch time and the join token it issued.
- `GET /attach/<value>` outside the API: the first fetch marks it used,
  issues a single-use join token in the same write, and serves the manifest
  from `minosctl attach`'s templates. Every other request gets one uniform
  404; nothing redirects; the path is in no log, trace or metric; answers
  are `no-store`; fetches are limited per address and audited.
- The fetch is checked: plain `kubectl apply` only when the hub's
  certificate is publicly trusted, otherwise curl with `--pinnedpubkey`.
- A new link ends unfetched ones; an enrolment ends all; no link is made or
  served while an agent is bound.

## Consequences

- The trust moves: with a link the hub writes what the owner's `kubectl`
  applies. Stated, not prevented; the docs give "save, read, apply", and
  `minosctl attach` does not trust the hub with the manifest. A test holds
  the served objects byte for byte equal to `minosctl attach`'s.

Later: the `kube-system` Role ([0063](0063-system-components.md));
`minosctl attach --link` applies only what it would write itself
([0072](0072-minosctl-talks-to-the-apis-itself.md)); the console's wizard
gives that one command (2026-11-27). A cluster whose agent said goodbye gets
a link to the same record; the link, and the token its fetch issued, are
refused once that agent is back (2026-12-23).
