# 0061. Attach from the console: a one-time link the hub serves once

Date: 2026-11-25

Status: accepted. Builds on [ADR-0026](0026-attach-with-the-owners-tools.md)
and [ADR-0038](0038-enrolment-and-sessions.md).

## Context

An owner who attaches a cluster with `minosctl attach` downloads the hub's
CA, issues a join token, writes it to a file and runs several commands. The
console should get them there with a copied command, without weakening what
the join token guarantees: single use, short life, kept by the hub only as a
hash.

The Talos side cannot be part of that command. "Talos API access from
Kubernetes" is set only in the machine configuration, through the Talos
API, and the agent's manifest holds a `talos.dev` ServiceAccount whose kind
Talos creates only once the feature is on. A mode of the agent without the
Talos API would need new cluster-wide rights and would see neither the
machine configuration nor the Talos versions.

Comparable hubs serve the agent's manifest from a URL. Their advisories show
what goes wrong: a registration token in a URL that never expired and could
be reused, a query parameter of that URL put unescaped into the manifest,
import URLs written to audit logs, and a CA fetched without checking (trust
on first use).

## Decision

- **Two commands, Talos first.** A client of the API (the console's
  wizard, when it is built) shows the `talosctl patch` of the line the owner
  picks (the patch `minosctl attach` writes), then one
  `kubectl apply`. `minosctl attach --apply` stays the careful path, the
  one that records what the feature was before.
- **An attach link is a resource of the API** under its cluster, made and
  revoked like a join token by the same roles. Its address appears only in
  the response that creates it; the hub keeps the SHA-256 of its random
  value, its expiry (15 minutes to 24 hours, one hour by default), its
  creator, when it was fetched and which join token the fetch issued. The
  response also carries the pin of the hub's certificate or the word that
  it is publicly trusted, the Talos patch of each line, the agent's image,
  the cluster's state and its observed Talos versions.
- **`GET /attach/<value>`, outside the API.** The first fetch of an active
  link marks it used and issues a single-use join token (living as long as
  the link had left, at least 15 minutes) in the same write, and answers
  the manifest `minosctl attach` writes, from the same templates, with the
  join token Secret in it. Every other fetch, and every other method or
  shape of path, gets one 404 with one body. Nothing redirects; no query
  parameter is read; the path is in no log line, trace, metric label or
  error; answers carry `Cache-Control: no-store` and `Referrer-Policy:
  no-referrer`; fetches are limited per source address. The served fetch,
  and a refused fetch of a link the hub holds, are in the audit log under
  the link's creator and id.
- **The fetch is checked, not trusted on first use.** Where the hub's
  certificate is publicly trusted, `kubectl apply -f <url>`; otherwise curl
  with `--pinnedpubkey` and the SHA-256 of the hub's public key, which the
  hub reads from its own certificate or from `--public-tls-pin`. The agent
  still trusts only the link CA in the manifest.
- **One link a cluster can use, and none while an agent is bound.** A link
  issues a join token, and a join token's enrolment replaces the agent the
  cluster has. So a new link ends the cluster's links that were not
  fetched; an agent's enrolment ends them all, in the transaction that
  binds it, as it ends the cluster's unused join tokens; and while the
  cluster has an agent bound to the hub no link is made (409) and none is
  served (404).
- **The patches as data.** `GET /api/v1alpha1/talos-access-patches` gives
  the attach and detach patch of each Talos line, the files `minosctl
  attach` writes, so that a client can show the detach as well.
- **The hub needs the agent's image** (`--agent-image`, pinned by digest):
  without it, or without a way to check the fetch, it makes no link and
  says what it lacks.

## Consequences

- **The trust moves.** With `minosctl attach` the manifest is rendered on
  the owner's machine; with a link the hub writes what the owner's
  `kubectl` applies, with the owner's rights. A hub that works as it should
  serves the inventory and nothing else; a hub someone else controls could
  serve more. This is stated, not prevented: the documentation gives a
  "save, read, apply" form, and names `minosctl attach` as the path that
  does not trust the hub with the manifest; the console's wizard, when it is
  built, is to offer the same.

- What attach puts into a cluster is unchanged: the inventory, the agent's
  rights and its link are the same, and a test holds the served objects
  byte for byte equal to `minosctl attach`'s.
- A link is spent by whatever fetches it first: a chat preview or a proxy
  burns it, and the owner gets the uniform 404 and makes another. The
  audit log shows the second fetch and its address.
- Until it is used, the link is a secret in the owner's shell history and
  in the console's page; it grants the join of one agent, and nothing in the
  cluster that the owner does not apply.
- Nothing is recorded of the feature on this path; detach by hand, or
  `minosctl detach`, leaves the Talos configuration to the owner, as after
  any attach by hand.
- curl checks a pin only with some TLS libraries; elsewhere the owner
  fetches with the CA of the hub's public address (`--cacert`). A new key
  at that address makes printed commands fail closed; a new link carries
  the new pin.
- A cluster whose agent is bound is removed from the hub before it is
  attached again by a link.
- Like join tokens, used and expired links stay in the store until their
  cluster is deleted.

Later: the manifest a link serves holds the agent's Role and RoleBinding in
`kube-system` as well, the same templates as `minosctl attach`; detach by
hand deletes them by name after the namespace
([ADR-0063](0063-system-components.md)).

Later: `minosctl attach --link` takes the link itself, fetches it only after
the owner confirmed the plan, and applies nothing the hub served unless it
is byte for byte what that minosctl writes. See
[ADR-0072](0072-minosctl-talks-to-the-apis-itself.md).

Later (2026-11-27): the console's add wizard gives that one command, with
the link, the pin, the cluster's id and the owner's kubeconfig, talosconfig
and both contexts typed in the panel, instead of the Talos command and the
fetch; its steps tick on what the hub sees (the link fetched, the agent
joined, the first report). The commands by hand stay in the documentation,
one fold away in the panel.
