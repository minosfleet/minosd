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
  one of two words: `kernelArgsConflict`, which says which keys conflict, or
  `installerRefusesConfig`. What Talos says is not passed on: it may quote
  a value. `talosctl validate` of that version gives it to the owner.
- The full validation is asked only when the target is the very release of
  the agent's Talos library: Talos changes its rules between patches, and a
  refusal of what the installer takes would block an upgrade. For any other
  target only the kernel arguments' rule is asked, which every supported
  version has, and the agent's log says so.

## Consequences

- An apply still takes such a configuration: Talos does, and the machine
  runs. The next upgrade says what to delete before it touches anything.
- What only the full validation finds still stops at the installer of
  another target, as before.
- A configuration changed while the upgrade runs is checked again only when
  another session takes the run over.
- For another target, a configuration the agent's Talos library cannot read
  refuses an upgrade of Talos (`configUnread`), as it does one of Kubernetes.
