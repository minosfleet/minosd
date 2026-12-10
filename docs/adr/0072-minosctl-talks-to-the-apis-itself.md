# 0072. minosctl talks to the Kubernetes and Talos APIs itself, and asks before it changes a cluster

Date: 2026-11-27

## Context

`minosctl attach --apply` and `detach` ran the owner's `kubectl` and
`talosctl` ([0026](0026-attach-with-the-owners-tools.md)): every owner
needed both, a `talosctl` of the exact Talos line, and the console's wizard
showed commands whose contexts the owner had to fill in, where a wrong
current context could put the agent into another cluster. The one-time link
([0061](0061-one-time-attach-link.md)) let the hub author what `kubectl`
applied.

## Decision

- No `kubectl` or `talosctl` is started: `minosctl` does attach, detach and
  the mode switch itself through client-go and the Talos client library,
  with both contexts required and no environment or default read. The existing
  tests hold the same behaviour.
- The Talos patch is made in `minosctl` with Talos's patcher; the result,
  with the feature taken out, must equal what the machine runs.
- Plan, then the question: after every read and before the first change,
  print the plan (names only) and ask `[y/N]`; `--yes` for scripts;
  `--dry-run` prints what would be applied.
- `minosctl attach --link URL --pin sha256//...` fetches the link only after
  the yes, refuses anything not byte for byte what it renders itself, shows
  the hub's chosen values and asks again, then applies its own material.
- `minosctl manage on|off` applies or removes the manage Role and binding
  and the right Deployment, the image given per direction.

## Consequences

- An owner needs `minosctl` and the two files; `talosctl` and `kubectl` stay
  as the way by hand.
- The join token and machine configuration pass through `minosctl`'s memory
  on the owner's machine, nothing kept or shown.
- A `minosctl` of another version than the hub refuses its link: owners take
  `minosctl` from the same release.

Later (2026-11-27): the console's wizards give these commands with every
context named.

Later (2026-12-10): the join token file's form is checked before the cluster
is read, and the value applied is read and checked in one open
([0129](0129-the-join-token-is-checked-before-it-leaves.md)).
