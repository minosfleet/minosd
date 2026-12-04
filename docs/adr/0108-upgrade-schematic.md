# 0108. The installer's schematic: the machine's own by default, the empty schematic for a stock amd64 machine, and an override of official extensions only that the owner acknowledges

Date: 2026-12-04

Status: accepted. Amends [ADR-0104](0104-upgrade-engine.md).

## Context

The upgrade engine (ADR 0104) names each machine's installer from the
machine's own image factory schematic. A cluster installed from Talos's own
installer (no schematic, no extensions) was refused before any machine
changed (`schematicUnknown`), although `talosctl upgrade` without
`--image` installs the factory's metal installer of the empty schematic on
such a machine. An owner who wants other extensions, or whose machines run
extensions without a schematic, had no way but talosctl.

A factory schematic is not only a set of extensions: it may carry extra
kernel arguments (`talos.experimental.wipe` resets the system disk at
boot), META, an embedded machine configuration, an overlay, a bootloader
and secure boot options, and anyone can register one at the public
factory. The factory's signature of an installer proves only that the
factory built it.

## Decision

- **Automatic by default.** A machine's installer is the factory's
  installer of its own schematic. An amd64 machine with no schematic and no
  system extension at all takes the empty schematic,
  `376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba` (the
  SHA-256 of `customization: {}`, the schematic Talos names its default
  installer with), and the agent logs it. The architecture is the
  machine's own, as its Talos says it. On any other architecture, or one
  that cannot be read, the machine is refused (`stockOtherArch`): an image
  built with an overlay looks the same. A machine with extensions and no
  schematic is refused (`extensionsNoSchematic`); on 1.14 one whose
  extensions cannot be read is refused as before (`schematicUnknown`), on
  1.13 the read fails (`unreachable`).
- **An override of official extensions only.** `schematic` names one
  schematic for every chosen machine. The agent reads its text from the
  factory (bounded in size and time), takes the text only when its SHA-256
  is the id (the factory is not trusted for the id), and only when it
  holds official system extensions and nothing else, decoded strictly:
  anything else, a field it does not know included, is refused before any
  machine changes (`schematicNotExtensionsOnly`). The installer still
  comes from the public factory, resolved to a digest, its signature
  checked under the factory's identity for `/<platform>-installer/<that
  schematic>`. Whoever controls the hub can thereby add official
  extensions, and add no kernel argument, configuration or overlay. On a
  machine whose own schematic the agent can read (a public factory's), it
  cannot remove them either: an own schematic that holds anything but
  official extensions is never replaced, also with the acknowledgement
  (`ownSchematicNotExtensionsOnly`). On a machine with no readable
  schematic (a stock-looking machine that is not amd64, extensions without
  a schematic, another factory's), an acknowledged override installs
  official extensions only and drops whatever else the image carried.
- **Acknowledged where it changes something.** Where the named schematic
  is not a machine's own (another schematic, extensions without one, a
  stock-looking machine that is not amd64, another factory), the
  machine's extensions change: the agent refuses the run before any
  machine changes (`schematicNotAcknowledged`) unless the request carries
  `schematicOverride: true`. A machine whose own schematic cannot be read
  is refused whatever was acknowledged. The API does not expose a
  machine's schematic, so the console warns in general and always asks for
  the acknowledgement when a schematic is named.
- **Only to an agent that takes it.** The agent says `upgrade_schematic`
  in its Hello with `upgrade_requests`; the hub keeps the session it was
  said in. An agent of an earlier release ignores the offer's new fields
  and would install each machine's own schematic, so the hub refuses a
  named schematic unless the cluster's session said it
  (`agentCannotNameSchematic`) and never offers a request that names one,
  or takes one over, in a session that did not.

## Consequences

- A stock amd64 cluster without extensions is upgraded as `talosctl
  upgrade` would upgrade it.
- On amd64 an image the owner built without extensions (an overlay, kernel
  arguments, an own kernel) cannot be told from a stock one: it would get
  the plain installer. A machine with an overlay, its own kernel arguments
  or its own kernel is upgraded with talosctl and its own installer; a
  schematic is named only for a machine without them.
- A machine already at the target is passed over and keeps its schematic.
- The agent's pod must reach `factory.talos.dev` for a named schematic's
  text as for the installer.
