# 0177. The attach wizard asks in the terminal, and the mode is chosen there

Date: 2026-12-16

## Context

The attach line (0175) ends in `minosctl attach --wizard`. The flags of
`minosctl attach` stay for scripts; a person should not have to know
them. The mode is a grant of the cluster's owner, so a hub, a link or a
panel must not be able to choose it.

## Decision

- The wizard needs a terminal, takes the link from `MINOSD_ATTACH_LINK`
  and refuses every flag that names a file, a context, an id or a link.
  It claims the link first (0176).
- It offers the kubeconfig and talosconfig that `kubectl` and `talosctl`
  would read, and lists the contexts of each with their addresses; the
  person picks by number. Nothing is taken unasked.
- It reads the cluster those reach, shows its machines and the control
  plane's Talos line, and asks whether it is the hub's cluster.
- The mode: observe with Enter. Manage only when typed, then a second
  question that names what it grants. The hub's claim answer offers the
  manage image; `minosctl manage on` checks its release signature.
- From there it is the `--link` path unchanged: the plan and a yes, the
  signed fetch, the hub's values and a yes, the same checks and writes.
  In the manage mode `minosctl manage on` follows, with its own plan.
- Each step is reported to the hub (0176); a report that fails is said
  once and changes nothing.

## Consequences

- A stop after the claim leaves the link unusable: the panel makes a new
  one.
- The contexts are listed by name and address; which cluster answers is
  shown only for the one picked.
- The flags path does not take `--manage` yet: scripts run `minosctl
  manage on` after attach.
