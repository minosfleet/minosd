# 0035. The hub's link CA: what it signs, for how long, and where its key lives

Date: 2026-11-22

## Context

[0017](0017-agent-link.md) gives the agent link a CA of the hub, leaving open
what it signs, for how long, what ends a certificate and where the key
lives. Nothing can revoke a certificate; CVE-2026-4740 shows a hub approving
a forged renewal; Go's request parser shows less than a request holds.
siderolabs/crypto, step-ca, cfssl and SPIRE were weighed: each either copies
names from the request or brings a whole server, and comparable projects
(Kubernetes, k3s, Consul, Teleport) write issuing on `crypto/x509`. Their
faults were in the rule above the signing call, never in the call.

## Decision

- One link CA: ECDSA P-256, self-signed, ten years, path length 0, on the
  standard library only.
- The hub's link certificate: server authentication, 30 days, key in memory
  only, new at every start.
- An agent's certificate: client authentication, 7 days, the agent's P-256
  key, one URI `minosd://cluster/<cluster>/binding/<binding>`.
- The binding is 128 random bits made at each attach; renewal keeps it,
  re-attach replaces it, detach ends it. The hub checks dates and binding on
  every call.
- The request decides nothing: the hub writes the expected request bytes
  itself and signs only when they match; an agent chooses only its key.
- The key is one PKCS #8 file, mode 0600, owned by the hub's user, outside
  the database; the pin is the CA certificate.

## Consequences

- Database backups hold nothing of the CA; losing the key means attaching
  every cluster again.
- An agent away more than seven days needs a new join token.
- A restored older database revives ended bindings.

Later: where the files live ([0037](0037-link-ca-on-the-data-volume.md));
enrolment without a client certificate ([0038](0038-enrolment-and-sessions.md));
numeric-looking names never issued (2026-11-23).
