# 0066. The agent's manage mode: an apply engine the owner switches on, built from the real configuration, one machine at a time in Talos's try mode

Date: 2026-11-26

## Context

The agent only observes; the next step is to let it apply the owner's
intent ([0057](0057-cluster-intent.md)) where the owner wants that. In Talos
1.13 and 1.14 an apply replaces the whole configuration, so whoever applies
holds the machine's keys; `REDACTED` passes validation; there is no
optimistic concurrency; a try is taken back when its window ends.

## Decision

- A mode the owner sets in the cluster, in an image of its own: the observe
  image is built without the engine and refuses `--mode=manage`;
  `minosd-agent-manage` adds it. The hub cannot switch the mode.
- Each machine's configuration is built from the real one in memory with
  Talos's patcher, and refused if it holds the redaction text, changes a
  field outside a narrowed no-reboot list, touches a secret, would lock
  the owner or agent out, or does not meet the intent.
- Every machine is judged first; then control planes, then workers, one at
  a time; each in try mode with a two-minute window, gates read three times
  after the node-monitor grace period, then confirmed and read back. A failed gate lets the window take
  the try back and stops the rollout. No reboot is asked.
- Nothing of a configuration leaves the engine; states and reasons are
  closed lists.

## Consequences

- The observe image holds none of minosd's write code.
- In the manage mode a compromised hub can change the configuration within
  the live list; a strict mode is planned.

Later: chosen machines
([0074](0074-apply-to-chosen-machines.md)); a step log ([0080](0080-apply-log-per-machine.md));
faster rollouts ([0085](0085-rollout-speed.md)); the agent's own Deployment
for updates ([0096](0096-agent-update.md)); CRI fragments
([0099](0099-cri-fragment-keys.md)).

Later: every patch Talos accepts is applied, with named warnings, not a
no-reboot list ([0125](0125-apply-every-patch-with-warnings.md)); the try window is 150 s; an API server passes
its gate on `/readyz` ([0118](0118-apiserver-gate-readyz.md)).
