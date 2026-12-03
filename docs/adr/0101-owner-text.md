# 0101. The intent refuses only the cluster's own secrets; the owner's text is stored as written and read by operators

Date: 2026-12-03

Status: accepted. Supersedes the refusal classes of
[ADR-0057](0057-cluster-intent.md) and the key list of
[ADR-0099](0099-cri-fragment-keys.md).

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
- **A private key anywhere, comments included:** a PEM block whose type is
  not one of the public ones (certificate, trusted certificate, revocation
  list, certificate request, public key, PKCS#7 or CMS, PGP public key
  block or signature), a PEM header the hub cannot read to its end, the
  base64 of either in any alignment and across lines, and a `!!binary`
  scalar. What the hub cannot decide it takes for a key.
- **No longer refused:** free-form fields, secret-named keys and values,
  `NAME=value` words, URLs with credentials, token-shaped words,
  certificates, and the comment scans for them. `EnvironmentConfig` (Talos
  1.14) is the owner's text too. The CRI fragment's content is free text:
  the TOML key list is gone.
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
- The cluster's own secrets still never reach the hub, and what leaves a
  cluster is unchanged: the agent's allow-list and keyed digests.
- What the manage mode applies is unchanged: the agent's live list decides.
- An agent built before this change reads the intent with the earlier
  rules: it refuses a text with a field they refused and compares nothing
  against it (it fails closed) until it is updated.
- A private key without a PEM header (raw DER in base64, a key in a
  format of its own) is not recognised; a private key relabelled as a
  certificate is not either. Both are the owner's text.
- The containerd TOML library is no longer a direct dependency.
