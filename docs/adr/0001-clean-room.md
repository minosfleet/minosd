# 0001. A clean room towards Sidero Omni

Date: 2026-11-20

## Context

minosd does what Sidero Omni does for Talos Linux clusters, in a different
way. As of November 2026:
- Omni's server is under the Business Source License 1.1. Anything copied
  or adapted from it would put minosd under that licence.
- Omni's EULA (v1.0, effective March 2026) also binds self-hosted installs
  and forbids using Omni "to develop competing products or services"
  (clause 3.1(g)). Since Omni 1.13.0 the server does not start until the
  EULA is accepted.
- Two other Sidero Labs components are under BSL 1.1 as well: the discovery
  service and the `enterprise/` folder of the Image Factory.
- Talos itself, its client libraries, `siderolabs/siderolink` and the open
  part of the Image Factory are under MPL-2.0. The Talos libraries are the
  only supported way to talk to a Talos node.

## Decision

- **No Omni code, and a strict clean room.** Nobody working on minosd
  installs, runs or signs up for Omni, or reads its source. Nothing is taken
  from the Omni repository: no code, schema, test or screen, not even its
  MPL-2.0 client library or a dependency list, and nothing from the
  infrastructure providers built on that client.
- What minosd knows about Omni comes only from its public documentation,
  release notes, issue tracker and security advisories.
- The MPL-2.0 code of Talos itself may be read and used:
  `talos/pkg/machinery`, the Talos client, `siderolabs/siderolink`,
  `cosi-project/runtime` and the open part of the Image Factory. The COSI
  runtime is not taken as minosd's own framework.
- The discovery service and the `enterprise/` folder of the Image Factory
  are never embedded or hosted.

## Consequences

- Where Omni's behaviour matters, it is read from its documents, and a
  design is reasoned from Talos and from the problem, not from Omni.
- Decided, not built yet: a dependency licence scan in CI that refuses BSL
  and unlisted licences and any module path under the Omni repository.
- Set aside: a softer rule that did not run Omni but allowed reading its
  server source or using its MPL-2.0 parts, and trying Omni hands-on in a
  home lab.
