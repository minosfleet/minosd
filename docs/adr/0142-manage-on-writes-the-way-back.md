# 0142. manage on writes the way back

Date: 2026-12-12

## Context

manage-off.yaml takes the manage mode back with one kubectl apply,
without minosctl or the hub. Only `minosctl attach --agent-manage-image`
wrote it. Owners who attached from the console never had it.

## Decision

- `minosctl manage on` takes an optional `--agent-image`, the observe
  image. With it, it renders manage-off.yaml from the running agent's
  hub address before it changes anything. It writes the file into a new
  directory beside attach's after the owner's yes and before the first
  right is applied, and prints at once the kubectl command that applies
  it, so the file is there whatever happens next.
- The observe image is checked as `manage off` checks it, before the
  cluster is read. A `--trust-agent-image` vouches only for the image it
  names, so the owner's own builds switch without the file; the same
  image for both modes is refused.
- The console's command for turning management on names both images of
  the hub's release.

## Consequences

- Every `manage on` leaves a file of the way back that matches the
  agent it installed, so the file follows updates made through
  `manage on`.
- A hub serving the file (rejected) would have the hub write what the
  owner applies blind.

Later (2026-12-13): `manage on` takes `--trust-agent-image` twice, so
the owner's own builds keep the file too.

Later: 2026-12-29, on Talos 1.15 the way back is the patch of
[0255](0255-the-manage-mode-is-a-second-container.md).
