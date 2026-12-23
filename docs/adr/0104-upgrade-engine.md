# 0104. The agent's Talos upgrade engine: the factory's signature checked in the agent, its own machine last

Date: 2026-12-04

## Context

Talos's `LifecycleService.Upgrade` (1.13+) only installs onto the other boot
slot; pulling, the etcd check, drain, reboot, the boot check and uncordon
are the client's. The hub does not know a
machine's schematic and should not vouch for its installer.

## Decision

- Before any change: the step allowed by the machinery's tables, never
  back, every component supported, two control planes only when allowed;
  what cannot be decided refuses.
- The installer comes from the machine's own schematic,
  `factory.talos.dev/<platform>-installer/<schematic>:<version>`; another
  factory, secure boot or no schematic is refused.
- The agent resolves the digest and checks the factory's cosign signature
  offline against its built-in root, for that digest and the machine's
  own installer path; Talos installs by that digest.
- Order: control planes one at a time, a first worker alone, workers in
  batches, the agent's own machine last.
- Per machine: etcd and every control plane's gates before it and again
  before its reboot; install; cordon and drain when asked;
  reboot; a new boot ID and the full target version, else a rollback by
  Talos stops the run; gates; uncordon unless cordoned before.
- "Cordoned" is
  reported before the cordon; a takeover uncordons only what a report said
  the run cordoned.
- A takeover goes on from each machine's last reported state.

## Consequences

- The agent must reach factory.talos.dev; secure boot and mirrors wait.
- A target newer than the agent's machinery is refused.

Later: 2026-12-04, [0107](0107-upgrade-wiring.md): wired; every Reboot waits
for a taken report. [0108](0108-upgrade-schematic.md): a request
may name the schematic.

Later: 2026-12-06: gates are read again after the hub took the reboot
report; an unheard Reboot is never asked again.

Later: 2026-12-07, [0118](0118-apiserver-gate-readyz.md): an API server
passes only on `/readyz`.

Later: 2026-12-07, [0121](0121-own-machine-handed-to-the-standby.md): with a standby pod the agent's own machine
goes in its order, handed to the standby; without one it goes last.

Later: 2026-12-22: the version is part of the gates after a boot, read in
every round: a machine Talos takes back while they are waited for ends
`rolledBackByTalos`.

Later: 2026-12-23: a read the plan misses is made again for up to a minute;
an answer is not.
