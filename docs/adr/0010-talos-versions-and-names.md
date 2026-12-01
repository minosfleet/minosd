# 0010. Supported Talos versions, and names

Date: 2026-11-20

## Context

Features minosd relies on change between Talos minor lines. The first users
are companies running Talos in production on roughly 10 to 200 nodes, with
platform teams that want an API close behind. minosd is built for Talos
Linux by people unrelated to its vendor, and its names must not suggest
otherwise.

## Decision

- **Supported Talos versions: the latest two minor lines** (in November
  2026, 1.13 and 1.14). A published skew policy is to say which Talos
  versions and which client versions are supported, and CI is to test both
  ends of it.
- **A minimum patch level** is to be enforced where a known advisory makes
  a feature unsafe (for example GHSA-rjwj-368c-f82r: 1.13.10 on the 1.13
  line, any 1.14).
- **Names:** the project is minosd. The hub is `minosd`, the command-line
  client `minosctl`. The code is to live in the GitHub organisation
  `minosfleet`, and the site and addresses under `minosd.io`.
- minosd is described as "for Talos Linux", with a statement that it is not
  affiliated with Sidero Labs. "Talos", "Sidero" and "Omni" never appear in
  a product or component name.

## Consequences

- What differs between the two supported lines is handled per line.
- Components carry `minosd` in their names.
- Decided, not built yet: the skew policy, its CI tests and the patch-level
  check.

Later: the in-cluster Talos API access turned out to be a field of the
machine configuration on 1.13 and a document of its own from 1.14
([ADR-0013](0013-what-detach-leaves.md)). Decided later: the
agent's allow-list is generated per line
([ADR-0018](0018-allow-list-from-machinery-types.md)), and the agent is
named `minosd-agent` ([ADR-0016](0016-roles-and-scaling-seams.md)).
