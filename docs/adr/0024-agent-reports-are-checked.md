# 0024. The hub checks a report of an agent before it stores any of it

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0015](0015-allow-list-and-digests.md) decides in the cluster what
leaves it: a value whose field path is on the agent's allow-list leaves in
clear, every other value as a keyed digest. The hub took a report as it
came. Whether a value was clear or a digest was the sender's word, a value
could carry members beside those of the contract, and a report had no
limit in size. An agent runs in somebody else's cluster, and the hub must
hold no secret of a cluster whatever an agent sends.

## Decision

- **A report is untrusted input.** It is checked whole before anything of
  it is written, and a report that fails is refused whole.
- **Bounds.** A report carries at most 5000 machines, 5000 differences,
  1000 changes and 16 MiB. A field path is at most 512 bytes, a value in
  clear 512 bytes, any other text 1024 bytes.
- **Shape.** An observed value is exactly a clear value or a digest of the
  contract: no other kind, no member besides, a digest of a known algorithm
  with 64 hexadecimal digits.
- **No secret in clear that the hub can recognise.** A value in clear is
  refused at a field path whose last name ends in `key`, `token`, `secret`,
  `password` or `passphrase`. A text anywhere in a report is refused when
  it has the form of key material: a PEM block, or the base64 text of one,
  which is how a machine configuration keeps keys and certificates.
- **A refusal names the rule and the place, never the value**, in the error
  and in the log.
- **The changes kept of one cluster are bounded** at the newest 10000.

## Consequences

- The check is a net under the agent's allow-list, not a second allow-list:
  a secret in clear at a path with another name, in a form that is not a
  key, passes the hub. The allow-list stays where the configuration is.
- A certificate in clear is refused like a key: it has the same form. The
  agent sends certificates as digests.
- An agent whose allow-list holds a field named like a secret has all its
  reports refused until the list is corrected. That is intended.
- Refusing is chosen over replacing the value with a digest made in the
  hub: a digest without the cluster's key can be tested against guesses,
  and a report that carries a secret says the agent is wrong about more
  than one value.

Later (2026-11-23): a snapshot of the agent link is checked against the
agent's own lists before this net sees it. The net lets one path through
that is named like a secret: `adUserPortKey` of a bond, a number of 16
bits that the lists hold in clear. A report that is refused for its size
alone is refused as too large, not as carrying something it may not
([ADR-0039](0039-snapshot-commits.md)).

Later (2026-11-24): a report carries no differences any more, and the
bound of 5000 on them is gone ([ADR-0051](0051-no-comparison-of-machines-of-a-role.md)).
