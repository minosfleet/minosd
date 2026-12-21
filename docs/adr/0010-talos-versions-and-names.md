# 0010. Supported Talos versions, and names

Date: 2026-11-20

## Context

Features minosd relies on change between Talos minor lines. The first users
run Talos in production on roughly 10 to 200 nodes. minosd is built for
Talos Linux by people unrelated to its vendor, and its names must not
suggest otherwise.

## Decision

- Supported Talos versions: the latest two minor lines (in November 2026,
  1.13 and 1.14). A published skew policy says which Talos and client
  versions are supported, and CI tests both ends.
- A minimum patch level is enforced where a known advisory makes a feature
  unsafe (GHSA-rjwj-368c-f82r: 1.13.10 on the 1.13 line).
- Names: the project is minosd; the hub `minosd`, the client `minosctl`;
  the code in the GitHub organisation `minosfleet`, the site under
  `minosd.io`.
- minosd is described as "for Talos Linux", with a statement that it is not
  affiliated with Sidero Labs. "Talos", "Sidero" and "Omni" never appear in
  a product or component name.

## Consequences

- What differs between the two lines is handled per line; components carry
  `minosd` in their names.

Later: Talos API access is a configuration field on 1.13 and its own
document from 1.14 ([0013](0013-what-detach-leaves.md)); the allow-list is
generated per line ([0018](0018-allow-list-from-machinery-types.md)); the
agent is named `minosd-agent` ([0016](0016-roles-and-scaling-seams.md)).

Later: the skew policy is not published yet; the limits page says so.
