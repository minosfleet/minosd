# 0224. A gate before a change settles, and an upgrade names the one that failed

Date: 2026-12-22

## Context

A rollout reads health gates before it changes a machine. In 0.2.0-alpha.20
one missed look, by a loaded machine or one just changed, ended an upgrade
half-way. An apply already read the control planes again for up to 80
seconds, but not the machine it was about to change. An upgrade's report said only
that a gate did not pass, never which one or on which machine.

## Decision

- Every gate read before a change, in an apply and in an upgrade, settles:
  a look that passes passes; one that does not is read afresh every 5
  seconds and must pass three times in a row within 80 seconds. The look
  right before a control plane's reboot is one of them.
- After such a wait the run's term is asked again and the gates are read
  once more before a machine begins. A call-off ends the wait at once.
- An upgrade's machine names the gate that stopped it and the machine that
  gate read, in the words an apply uses. The hub leaves out a word it does
  not know and keeps the report.

## Consequences

- A machine that is really sick costs up to 80 seconds before the rollout
  stops. Nothing is written to any machine in that time.
- The words cross the link as words of a closed list and an address: no
  text of Talos or Kubernetes.
- With an agent of an earlier release the gate is absent.
