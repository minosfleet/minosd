# 0131. `minosctl manage on|off` checks the agent image it applies

Date: 2026-12-11

Status: accepted.

## Context

`minosctl manage on` and `off` write the agent's Deployment with the image
given on the command line. That command is pasted from the console, so the
image in it is the hub's choice, and `manage on` grants that image rights
close to cluster-admin. The command checked only that the image was pinned
by digest. Attach by link already checks the image the hub serves (0130).

## Decision

- Before anything of the cluster is read, minosctl checks the image as
  0130 does: signed by this project's release workflow at a release, for
  exactly that digest, as the manage agent's image for `on` and the
  observe agent's for `off`; from a release build, at minosctl's own
  release.
- `--trust-agent-image IMAGE@sha256:...` is the owner's word for an own
  build or a mirror: the image given must be exactly it, and its signature
  is not read. The console never gives it; minosctl prints the image as
"NOT CHECKED" before it reads the cluster.
- The plan names the image and what vouches for it.

## Consequences

- A hub that names another image in its command stops the switch with
  nothing read or changed, unless the pasted command also carries
  `--trust-agent-image`: the owner types that flag, never pastes it.
- Going back to an earlier release's agent after a failed update takes
  minosctl of that release, the flag, or `kubectl rollout undo`; after
  the last, the next update from the console is refused until `minosctl
  manage on` runs, since kubectl then owns the image field.
- `manage off` needs the image's registry, or the flag.
- `manage on` and `off` reach the image's registry over HTTPS, anonymously;
  an air-gapped or mirrored install passes `--trust-agent-image`.
- A hub not built from a release, whose console names development images,
  is switched only with `--trust-agent-image`.
