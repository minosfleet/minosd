# 0225. An upgrade of Talos makes the installer's check of the configuration first

Date: 2026-12-22

## Context

An upgrade from Talos 1.13 to 1.14 stopped at `installFailed` on a machine
with `machine.install.extraKernelArgs` beside `grubUseUKICmdline: true`,
after the control plane was upgraded. Talos knows the conflict, but leaves
the checks of an installation out when it applies a configuration to an
installed machine. Its installer makes them at every upgrade and writes
nothing when one fails. Such a configuration applies well and blocks each
upgrade after it.

## Decision

- Before any machine changes, the agent makes the installer's check on the
  configuration of every machine it will install, with Talos's own
  validation and for the way the machine runs (metal, cloud).
- A refusal ends the request with nothing changed and names the machine and
  one of two words: `kernelArgsConflict`, which says what key to delete, or
  `installerRefusesConfig`. What Talos says is not passed on: it may quote
  a value. `talosctl validate --mode metal` gives it to the owner.
- The validation is of the minor version of the agent's Talos library. For
  a target of another minor only the kernel arguments' rule is asked, which
  every supported version has, and the agent's log says so.

## Consequences

- An apply still takes such a configuration: Talos does, and the machine
  runs. The next upgrade says what to delete before it touches anything.
- A configuration changed while the upgrade runs is not checked again; the
  installer stops there as before.
