# 0229. Settings written by hand cover no machine until a read adds one

Date: 2026-12-22

## Context

The settings form ([0207](0207-the-settings-form-end-to-end.md)) could be
started in two ways: an import of the cluster, or a description. An owner who
keeps settings in files, or a client such as a Terraform provider, had to
start from the patches form, which names no Talos version and cannot say
what goes back to a default. In settings, what the text does not say is
Talos's default: applied to a machine nobody has read, a short text would
take away its addresses, its disk and whatever else it holds.

## Decision

- Creating an intent takes `contract`, a Talos line the hub knows. With it
  the intent is of the settings form and its text is checked as such.
  Without it nothing changes: the patches form.
- The version covers no machine. An apply, also one that names a machine, is
  refused with `machineNotImported`. A machine is added from its read
  ([0228](0228-a-machine-that-joined-is-added-to-the-settings.md)), which
  puts what it holds otherwise into its own layer, so adding changes nothing
  on it.
- The contract stays with each later version. Creation is the only write of
  an intent that sets it.

## Consequences

- The first apply of settings written by hand is preceded by a read of the
  machines, also where the text is thought complete.
- The console starts settings from an import, as before.
- A replace does not change the contract: raising it is a later change.

Later (2026-12-23): `contract` is required, and the console starts from a text too ([0240](0240-a-configuration-starts-in-settings.md)).
