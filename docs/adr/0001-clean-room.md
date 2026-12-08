# 0001. A clean room towards Sidero Omni

Date: 2026-11-20

## Context

minosd does for Talos Linux clusters what Sidero Omni does, in a different
way. Omni's server is under the Business Source License 1.1, and its EULA
(v1.0, March 2026) binds self-hosted installs and forbids using Omni to
develop competing products. Sidero's discovery service and the
`enterprise/` folder of the Image Factory are BSL too. Talos, its client
libraries, `siderolabs/siderolink` and the open part of the Image Factory
are MPL-2.0, and the Talos libraries are the only supported way to talk to
a node.

## Decision

- Nobody on minosd installs, runs or signs up for Omni, or reads its
  source. Nothing is taken from the Omni repository: no code, schema, test,
  screen, client library or dependency list, and nothing from providers
  built on its client.
- Knowledge of Omni comes only from its public documentation, release
  notes, issue tracker and security advisories.
- The MPL-2.0 code of Talos itself may be read and used; the COSI runtime
  is not taken as minosd's own framework.
- The discovery service and the Image Factory's `enterprise/` folder are
  never embedded or hosted.

## Consequences

- Designs are reasoned from Talos and the problem, not from Omni.
- A dependency licence scan refuses BSL, unlisted licences and any module
  under the Omni repository.
- Set aside: reading Omni's source without running it, and trying Omni in a
  home lab.
