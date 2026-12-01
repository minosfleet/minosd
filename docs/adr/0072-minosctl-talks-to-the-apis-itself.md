# 0072. minosctl talks to the Kubernetes and Talos APIs itself, and asks before it changes a cluster

Date: 2026-11-27

Status: accepted. Supersedes the transport of [ADR-0026](0026-attach-with-the-owners-tools.md);
builds on [ADR-0061](0061-one-time-attach-link.md) and [ADR-0066](0066-agent-apply-engine.md).

## Context

`minosctl attach --apply` and `minosctl detach` ran the owner's `kubectl`
and `talosctl` (ADR-0026). Every owner then needed both tools, a `talosctl`
of the cluster's exact Talos line, and the console's add wizard showed two
or three commands whose contexts the owner had to fill in; a wrong
current context could put the agent into another cluster. The switch of
the agent's mode (ADR-0066) was two `kubectl` commands with a file only
`minosctl attach --agent-manage-image` wrote. The one-time link
(ADR-0061) let the hub author what the owner's `kubectl` applied.

## Decision

- **No `kubectl` and no `talosctl` is started.** `minosctl` does the
  commands of attach, detach and the switch itself: Kubernetes through
  client-go, Talos through the Talos client library (MPL-2.0, already the
  agent's), with the owner's kubeconfig and talosconfig. Both contexts
  are required (`--kube-context`, `--talos-context`); no environment
  variable, default file or current context is read. The code of attach
  and detach keeps saying what it does in the words of `kubectl` and
  `talosctl`; a runner does exactly those commands and refuses any other
  before a request. The tests' model of a cluster answers the same
  commands, and each command it gets must be one the runner takes, so the
  behaviour the existing tests hold (the read-backs, the access reviews,
  the record, detach by name only) is the behaviour of the new transport.
  Objects are applied server-side under the field manager `minosctl`;
  a refused object does not stop the next, as with `kubectl apply`.
- **The Talos patch is made by the library in `minosctl`**, with Talos's
  own patcher, and applied without a reboot. The library must be of the
  cluster's line or newer, so one `minosctl` serves 1.13 and 1.14. The
  patcher writes the whole configuration again; before anything is sent,
  the result is compared with what the machine runs, with the feature
  taken out of both, and is refused unless they are equal.
- **Plan, then the question.** After every read and before the first
  change, attach, detach and the switch print their plan (per machine the
  change of its configuration, per object create, update or delete with
  kind, namespace and name; names only) and ask `Apply these changes?
  [y/N]` on the terminal. `--yes` answers for a script; without a
  terminal and without `--yes` they refuse before reading the cluster;
  `--dry-run` prints the plan and then in full what would be applied (the
  Talos patches, the record, the manifests, the join token Secret with its
  value replaced by a marker) and stops.
- **`minosctl attach --link URL --pin sha256//...`** takes the console's
  link. Order: read the cluster, plan, ask, and only after the yes fetch
  the link once (it is spent by the fetch). A declined plan, a dry run and
  any refusal before it leave the link good. The fetch is checked by the
  pin (or a CA file, or the machine's authorities), follows no redirect
  and names the link in no message. What the hub served is read for its
  values and refused unless it is byte for byte what this `minosctl`
  renders for them; then `minosctl` shows the values the hub chose (the
  hub's link address, the fingerprints of its link CA, the agent's image)
  and asks a second time, `Apply with these? [y/N]`, before the first
  change, and applies its own material. A no, or any refusal after the
  fetch, says that the link is spent and to create a new one. A dry run
  with `--link` cannot show the hub's values without spending the link,
  and says so.
- **`minosctl manage on|off`** applies the manage mode's Role and
  RoleBinding (read back, and the agent's account asked once more that it
  cannot create Secrets or Leases) and the manage Deployment, or deletes
  the two by name and applies the observe Deployment, server-side with
  `--force-conflicts`. The hub's address comes from the running
  Deployment, whose cluster id must be the one given. The image is a flag
  of each direction (`--agent-manage-image`, `--agent-image`) and never
  derived: a digest of one image says nothing about the other's.

## Consequences

- An owner needs `minosctl` and the two files; `talosctl` and `kubectl`
  stay in the documentation as the way by hand, which works without minosd.
- The secrets that passed through `kubectl`'s and `talosctl`'s memory
  now pass through `minosctl`'s, on the same machine: the join token (read
  from its file, sent in one request, in no error), the machine
  configuration (read and patched, nothing of it kept or shown, Talos's
  messages about it not shown), and the Secrets the agent writes into
  (read for the number of their keys only).
- A hub of another version than the `minosctl` in use serves a manifest
  that `attach --link` refuses: the owner takes the `minosctl` the hub
  offers.
- The console's commands still name `minosctl` without `--talos-context`
  until the console is switched to the new command; until then those lines
  are refused with the reason, and change nothing.
- The question needs a terminal on standard input; `--join-token -`
  therefore needs `--yes`.

Later (2026-11-27): the console is switched. Its add and remove wizards
give `minosctl attach --link ... --kube-context ... --talos-context ...`
and `minosctl detach --cluster-id ...` with every context named, and keep
the four fields per cluster in the browser.

Later (2026-11-27): the hub offers no `minosctl` for download, so the
sentence above that the owner takes "the `minosctl` the hub offers" is not
true yet. The owner takes `minosctl` from the archives of the same release
as the hub (`minosctl_<version>_<os>_<arch>.tar.gz`, see
[the release](../release.md)), or builds it from the same commit; the
console's add wizard points there.
