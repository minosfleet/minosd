# 0101. The intent refuses only the cluster's own secrets; the owner's text is stored as written and read by operators

Date: 2026-12-03

Status: accepted. Supersedes the refusal classes of
[ADR-0057](0057-cluster-intent.md), and moves the key list of
[ADR-0099](0099-cri-fragment-keys.md) from the hub's refusal to the
manage mode's gate.

## Context

The intent refused far more than the cluster's secrets: every free-form
field (files, environments, manifests and their headers, pods, extension
service configuration, untyped configuration objects) whatever it held, a
CRI fragment outside one reviewed key, secret-named keys and their values,
`NAME=value` words, URLs with user information, bootstrap-token-shaped
words, PEM certificates and comments that looked like any of these. Owners
need those fields (a containerd fragment for a registry mirror, an
environment for a proxy, a static file), the rules never proved free text
free of secrets, and each review found another form they missed. What
must never reach the hub is narrower: the secrets of the cluster itself,
which Talos already knows by redacting them, and private keys.

## Decision

- **Refused in every text, as before:** every field Talos's own
  `RedactSecrets` changes, found by loading each document with the Talos
  machinery the hub is built with (also when the text leaves the field
  empty); the documents that exist to carry a secret
  (`RegistryAuthConfig`, `RegistryTLSConfig`), whatever they hold; a
  strategic-merge directive; and the YAML rules and limits of ADR-0057.
- **A private key by its PEM form, anywhere, comments included:** a PEM block whose type is
  not one of the public ones (certificate, trusted certificate, revocation
  list, certificate request, public key, PKCS#7 or CMS, PGP public key
  block or signature), a PEM header the hub cannot read to its end, the
  base64 of either in any alignment and across lines, and a `!!binary`
  scalar. What the hub cannot decide it takes for a key.
- **No longer refused:** free-form fields, secret-named keys and values,
  `NAME=value` words, URLs with credentials, token-shaped words,
  certificates, and the comment scans for them. `EnvironmentConfig` (Talos
  1.14) is the owner's text too. The hub stores any CRI fragment as free
  text: its TOML key list moved to the agent, where it gates what the
  manage mode applies (below).
- **Who reads the text:** the text of an intent, of its layers and of its
  kept versions, their digests (also the one a machine's report names: an
  unkeyed hash lets a reader who knows the rest of a text confirm a guessed
  value) and the values of the history are given only to operators and
  admins of the cluster. A viewer reads the same objects
  without them; paths, states and refused parts stay. A call with no
  principal reads no text. The contract's text fields say "absent for a
  viewer"; they were optional already.
- **Removals:** a removal is refused at a field Talos redacts, above one or
  under one, and in a document that exists to carry a secret; the list it
  is held to (`redactedFields`) is checked against the machinery by filling
  every field of every document that redacts itself. A removal of a field
  that was refused before only as free-form (an environment variable, a file
  list) is taken: it is the owner's field. A CRI fragment's content is still
  never removed (ADR-0099).
- The refusal enum keeps every value; `keyMaterial` now means a private key,
  `secretField` a secret document, and the forms they named before are not
  given by this hub.

## Consequences

- What an owner writes in free-form fields is in the hub's database and its
  kept versions as written; operators and admins of the cluster, and
  whoever holds the database, read it. The documentation says so.
- The fields Talos redacts never reach the hub as fields, and what leaves a
  cluster is unchanged: the agent's allow-list and keyed digests. A key is
  recognised by its PEM header or one level of base64 of it only: a key in
  another encoding (base64 of base64, a kubeconfig's `client-key-data`,
  ssh.com, PuTTY, a WireGuard `PrivateKey` line, hex, raw DER), and a
  redacted value the owner copies into a free-form field (the machine
  token written into a file), are kept as the owner's text. The
  documentation says so.
- What the manage mode applies changes both ways. Values the hub refused
  before by their form (a registry mirror endpoint with credentials in its
  URL, extra arguments of the kubelet or the API server with secret-named
  keys, time servers given as URLs with credentials) are the owner's text
  now, and they are applied as written where the field is live: a
  credential in a mirror URL is stored, compared and applied. Fields that
  were applied before are no longer: the agent's live list refuses, on both
  lines, every field the intent refused before (files,
  environments, pods, a registry's configuration, log destinations, the
  kubelet's credential provider and extra configuration, the runtime spec,
  manifests and their headers, the components' environments and the
  scheduler's and authorizer's configuration), and the 1.14 documents that
  hold the same are not on it. These fields are stored and compared, not
  applied, until each is tried on a stand. A CRI fragment on Talos 1.14 is
  applied only when every key it sets is on the reviewed typed list of
  ADR-0099 (today `discard_unpacked_layers`, a boolean; no comment, array
  or inline table, at most 4 KiB); any other fragment is stored and
  compared, and its apply is refused as not live.
- The names the owner writes are part of paths (environment variable
  names, label keys, header and argument names, document names), and paths
  are read by viewers.
- A removal is also refused at the cluster's identity, which Talos does not
  redact: the CA certificates beside their keys, the accepted authorities,
  the service-account issuer, the cluster's id (also `DiscoveryIdentityConfig`'s),
  name and endpoint (also `KubeClusterConfig`'s), and a machine's type. A
  test walks the machinery for fields it names so and fails on one that is
  not listed.
- An agent built before this change reads the intent with the earlier
  rules: it refuses a text with a field they refused and compares nothing
  against it (it fails closed) until it is updated.
- A private key relabelled as a certificate is not recognised either.
- A `RegistryTLSConfig` that holds only a CA is refused whole, while the
  same CA under `machine.registries.config` is kept.
- The containerd TOML library now parses fragments in the agent only.
