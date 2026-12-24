# 0244. The upgrade screens say each thing once, in terms the reader knows

Date: 2026-12-24

## Context

The upgrade screens had grown a sentence for every case met on a cluster. A
running Kubernetes upgrade said "running" for every step, and "waits for its
turn" beside control planes that nothing was wrong with. The machine the agent
runs on goes last when no standby pod is ready to take the upgrade over: the
right order, but the page gave no reason, so a control plane left behind
the others looked forgotten. On a cluster whose network plugin replaces
kube-proxy a step called "kube-proxy version" ran, and a paragraph said why.

## Decision

- A machine at work says its step ("Upgrading controller manager"); one that
  waits is Pending and says what comes next ("Next: kubelet").
- The agent reports the machine it puts off, and the API carries it as
  `putOff`: the page says "Last: the agent runs here". Nothing is decided by
  the mark, and the hub never sends it back: a session that takes the request
  over finds out for itself.
- The order itself stays. Handing the upgrade to a standby first is what the
  agent does already; running its own machine earlier without one would cut
  the upgrade off in the middle.
- Where kube-proxy is off, its step is named `kube-proxy: off`, and what it
  still changes is in the step's tooltip.
- A passing check has no explanation. A step's button says Next. What a
  control or a mark already says is not said again beside it.

## Consequences

- `putOff` is absent from an earlier agent: its machine stays Pending with no
  reason, as before.
- What a person needs once, such as keeping an obsolete object for good, moved
  to the documentation.
