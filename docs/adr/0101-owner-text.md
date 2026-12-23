# 0101. The intent refuses only the cluster's own secrets; the owner's text is stored as written and read by operators

Date: 2026-12-03

## Context

The intent refused far more than the cluster's secrets: every free-form
field, secret-named keys, `NAME=value` words, URLs with credentials,
certificates, and comments that looked like them. Owners need those fields,
and each review found another form the rules missed. What
must never reach the hub is narrower: what Talos itself redacts, and private
keys.

## Decision

- Refused in every text: every field Talos's `RedactSecrets` changes, the documents that exist to
  carry a secret (`RegistryAuthConfig`, `RegistryTLSConfig`), merge
  directives, and the YAML rules of [0057](0057-cluster-intent.md).
- A private key in PEM form anywhere, comments included: any PEM block not
  of a public type, an unreadable PEM header, their base64 in any alignment,
  and `!!binary`. What the hub cannot decide it takes for a key.
- No longer refused: free-form fields and the form scans. The hub stores any
  CRI fragment; its key list moved to the agent.
- Texts are given only to operators and
  admins of the cluster; viewers read paths and states.
- A removal is refused at, above or under a field Talos redacts, and at the
  cluster's identity (CAs, issuer, cluster id, name, endpoint, machine type).

## Consequences

- Free-form text is stored as written and read by operators, admins and
  whoever holds the database; the documentation says so.
- A key in another encoding, or a redacted value copied into a free-form
  field, is kept as owner text.
- The agent's live list refuses every field the intent refused before, on
  both lines: such fields are stored and compared, not applied, until each
  is tried on a stand. A CRI fragment is applied only when every key is on
  the reviewed list of [0099](0099-cri-fragment-keys.md).

Later: 2026-12-13, a CRI fragment that names a registry credential (the
keys of the contract, or a registry's `headers` table) is refused as a
secret field, as `RegistryAuthConfig` is. Other fragments stay owner
text.

Later: 2026-12-09, [0125](0125-apply-every-patch-with-warnings.md): the manage mode applies every patch Talos
accepts, not a live list.

Later: 2026-12-23, `RegistryTLSConfig` is owner text: a certificate and a
switch are no secret. Its `clientIdentity.key`, which Talos redacts, is
refused.
