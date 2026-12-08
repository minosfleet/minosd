# 0108. The installer's schematic: the machine's own by default, the empty schematic for a stock amd64 machine, and an override of official extensions only that the owner acknowledges

Date: 2026-12-04

## Context

The engine ([0104](0104-upgrade-engine.md)) named each installer from the
machine's own factory schematic, so a stock cluster (no schematic, no
extensions) was refused, though `talosctl upgrade` installs the empty
schematic's installer there. A schematic can also carry kernel arguments
(`talos.experimental.wipe`), an embedded configuration or an overlay, and
anyone can register one; the factory's signature proves only that it built
the image.

## Decision

- By default a machine's installer is its own schematic's. An amd64 machine
  with no schematic and no extension takes the empty schematic
  (`376567988ad3…`, the SHA-256 of `customization: {}`), logged. Another
  architecture is refused (`stockOtherArch`: an overlay looks the same);
  extensions without a schematic are refused (`extensionsNoSchematic`).
- `schematic` may name one schematic for every chosen machine. The agent
  reads its text from the factory, takes it only when its SHA-256 is the id
  and it holds official system extensions and nothing else
  (`schematicNotExtensionsOnly`), and checks the installer's signature as
  before. A hub can thereby add official extensions, never kernel arguments,
  configuration or an overlay; a machine's own schematic holding anything
  else is never replaced.
- Where the named schematic is not a machine's own, the run is refused
  before any change (`schematicNotAcknowledged`) unless the request carries
  `schematicOverride: true`; the console always asks for it.
- The agent says `upgrade_schematic`; the hub refuses a named schematic for
  a session that did not (`agentCannotNameSchematic`).

## Consequences

- A stock amd64 cluster upgrades as `talosctl upgrade` would.
- An amd64 image built without extensions but with an overlay, kernel
  arguments or its own kernel cannot be told from a stock one; such machines
  are upgraded with talosctl.
- A machine already at the target keeps its schematic.
