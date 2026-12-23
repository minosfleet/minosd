# 0233. A machine keeps what it runs before its first try after a boot

Date: 2026-12-23

Status: accepted

## Context

A change is applied in Talos's try mode, and Talos takes it back unless it
is kept. Before a try the agent makes sure that none is pending: the
configuration the machine keeps must be the one it runs. After a boot
Talos (1.13 and 1.14) has no resource of the kept configuration until an
apply keeps one, so the agent took such a machine as clean only while its
active configuration was at its first version.

A try and its rollback raise that version by two. After one try taken back
(a cancel, a failed gate) every later apply and Kubernetes upgrade was
refused `tryPending` until a reboot or an apply by hand. Every Talos
upgrade reboots machines, so this was common. No resource of Talos says
whether its rollback timer runs.

## Decision

- Before the first try after a boot the agent applies to the machine the
  configuration it runs, in the mode that keeps and does not reboot. It is
  what the machine's disk holds, so no value changes.
- It is sent only while the version proves that nothing was applied since
  the boot, read again right before; a configuration changed meanwhile
  refuses the machine.
- A machine that refuses it is tried as before.
- The apply of an intent and the Kubernetes upgrade both do it.

Weighed and left out: remembering the rollback in the agent (lost with its
pod), an age after which a try counts as over (an owner may give a try any
window), and keeping only after a rollback (a write after a cancel, and
none when the agent ends first).

## Consequences

- One more apply per machine after a boot. The agent's log says it; the
  request's log does not.
- A machine refused right after it has had its own configuration kept, and
  nothing else.
- A run lost under such a try is judged by the kept configuration, as on
  any other machine.
- A machine shut by an earlier agent, or by a try of the owner's taken
  back since the boot, stays refused until a reboot or an apply that
  keeps.
