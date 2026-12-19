# 0024. The hub checks a report of an agent before it stores any of it

Date: 2026-11-22

## Context

[0015](0015-allow-list-and-digests.md) decides in the cluster what leaves
it. The hub took a report as it came: whether a value was clear or a digest
was the sender's word, extra members passed, and size had no limit. An
agent runs in someone else's cluster, and the hub must hold no cluster
secret whatever an agent sends.

## Decision

- A report is untrusted input, checked whole before anything is written and
  refused whole when it fails.
- Bounds on machines, changes, bytes (16 MiB), path and value lengths.
- An observed value is exactly a clear value or a digest of the contract,
  with nothing beside it.
- A clear value is refused at a path whose last name ends in `key`,
  `token`, `secret`, `password` or `passphrase`; any text with the form of
  key material (PEM, or its base64) is refused anywhere.
- A refusal names the rule and the place, never the value.
- The kept changes of one cluster are bounded at the newest 10,000.

## Consequences

- A net under the agent's allow-list, not a second allow-list: a secret in
  clear under another name and form passes the hub.
- Certificates are refused like keys; the agent sends them as digests.
- Refusing is chosen over digesting in the hub: a digest without the
  cluster's key can be tested against guesses.

Later: snapshots are checked against the agent's own lists first, and
`adUserPortKey` (a 16-bit number) passes by name
([0039](0039-snapshot-commits.md)); differences are gone from reports
([0051](0051-no-comparison-of-machines-of-a-role.md)).

Later: 2026-12-20: of a config import's read the hub holds nothing until
it finds that import reading in the agent's session; an id it does not
have is answered unknown at once, and a read that ends too large or
unknown frees what was held ([0155](0155-config-imports.md)).
