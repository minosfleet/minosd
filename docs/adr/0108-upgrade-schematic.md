# 0108. The installer's schematic: the machine's own by default, the empty schematic for a stock machine, and an override the owner acknowledges

Date: 2026-12-04

Status: accepted. Amends [ADR-0104](0104-upgrade-engine.md).

## Context

The upgrade engine (ADR 0104) names each machine's installer from the
machine's own image factory schematic. A cluster installed from Talos's own
installer (no schematic, no extensions) was refused before any machine
changed (`schematicUnknown`), although `talosctl upgrade` without
`--image` installs the factory's installer of the empty schematic on such a
machine. An owner who wants other extensions, or whose machines run
extensions without a schematic, had no way but talosctl.

## Decision

- **Automatic by default.** A machine's installer is the factory's
  installer of its own schematic. A machine with no schematic and no system
  extension at all takes the empty schematic,
  `376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba` (the
  SHA-256 of `customization: {}`, the schematic Talos names its default
  installer with). A machine with extensions and no schematic is refused
  (`extensionsNoSchematic`); one whose extensions cannot be read, as
  before (`schematicUnknown`).
- **An override in the request.** `schematic` names one schematic for
  every chosen machine. The installer still comes from the public factory,
  resolved to a digest, its signature checked under the factory's identity,
  and the signed subject must name `/<platform>-installer/<that
  schematic>`: the owner chooses a schematic, never an image or a factory.
- **Acknowledged where it changes something.** Where the named schematic
  is not a machine's own (another schematic, extensions without one,
  another factory), the machine's extensions change: the agent refuses the
  run before any machine changes (`schematicNotAcknowledged`) unless the
  request carries `schematicOverride: true`. A machine whose own schematic
  cannot be read is refused whatever was acknowledged. The console asks for
  the acknowledgement whenever a schematic is named.
- **Only to an agent that takes it.** The agent says
  `upgrade_schematic` in its Hello with `upgrade_requests`. An agent of an
  earlier release ignores the offer's new fields and would install each
  machine's own schematic, so the hub refuses a named schematic while the
  cluster's agent has not said it (`agentCannotNameSchematic`) and never
  offers a request that names one to such a session.

## Consequences

- A stock cluster without extensions is upgraded as `talosctl upgrade`
  would upgrade it.
- An image built by the owner with an overlay (a single-board computer)
  and no extension cannot be told from a stock one: it would get the plain
  installer. Such machines are upgraded with talosctl and their own
  installer.
- The request and its view carry `schematic` and `schematicOverride`;
  nothing of an existing operation changes.
