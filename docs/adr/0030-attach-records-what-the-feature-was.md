# 0030. Attach records what the Talos feature was, and detach puts back exactly that

Date: 2026-11-22

Status: accepted. Refines [0013](0013-what-detach-leaves.md) and
[0026](0026-attach-with-the-owners-tools.md).

## Context

Attach switches on "Talos API access from Kubernetes" on the control plane
machines ([ADR-0002](0002-agent-in-the-cluster.md)). The first version of
`minosctl` decided what to do from what Talos reports of the feature: on or
off, and for whom. Two reviews reproduced three ways in which that left the
owner's configuration other than it was:

- **An explicit `enabled: false` on Talos 1.13.** Talos reports it exactly
  like an absent field. Attach switched it on, detach removed the field,
  and the owner's `false` was gone.
- **A feature that was on before attach** in the form attach writes.
  Nothing said who had switched it on, and detach switched it off.
- **An upgrade from Talos 1.13 to 1.14 between attach and detach.** Read in
  the Talos source (v1.13.12 and v1.14.5) and tried with `talosctl` of both
  lines on configuration files: Talos 1.14 has a document for the feature
  and still reads the field of 1.13; an upgrade keeps the field and turns
  nothing into a document; a configuration with both is refused, also when
  the field says `enabled: false`.

Detach also stopped at a control plane machine on a Talos line it did not
know, and left the owner with attach's change.

The form of the feature is in the machine configuration only, and the
machine configuration holds the cluster's keys.

## Decision

- **`minosctl attach --apply` reads the form of the feature** on every
  control plane machine: absent, the field (with what it says of `enabled`
  and its lists), or the document. It asks the owner's `talosctl` for the
  machine configuration, on the owner's machine, takes the feature out of
  it and keeps nothing else. Nothing of the configuration is printed,
  written, passed to another command or quoted in an error; a parser's own
  message is never shown.
- **It writes what it found into the cluster before it changes a machine**:
  the ConfigMap `minosd-system/minosd-attach-record`, in the inventory, and
  a copy next to the files it wrote. Nothing of it reaches the hub.
- **A field that is switched off is replaced, not merged into.** Talos
  merges a patch into what is there; attach deletes the field and writes
  its own form in one call of `talosctl`, so that the machine never holds a
  state in between. **A feature that is on is never edited**: if it lets the
  agent in, it is left; if not, attach refuses.
- **`minosctl detach` puts a machine back to what the record says** where
  the machine still holds exactly what attach wrote, in whichever of the
  two forms it finds. A machine that is as it was is left; a machine that
  is anything else was changed since, and is left and named. **Where the
  record says attach wrote nothing**, the machine is left whatever it holds
  now, and never keeps the record in the cluster: attach changed nothing
  there, so there is nothing to wait for.
- **Detach writes back only a feature that was off.** A record can say
  anything: it lies in the cluster. It cannot make detach switch the
  feature on. A record attach cannot have written (nothing written where
  the feature was off or did not let the agent in, or something written
  over a feature that was on) is not used.
- **Without a record detach changes no Talos configuration.** It removes
  what carries the labels of attach, says that the feature is still on
  where it is, prints the patch, and exits with an error. It never switches
  off a feature it cannot prove it switched on.
- **Detach works on every Talos version.** Outside the lines it was tried
  on it says what it could not verify, uses a `talosctl` of the machine's
  line, and reads the result back.
- **The record goes last but one, the namespace last.** While a machine the
  record names is not back as it was (it does not answer, the `talosctl` at
  hand is of another line), the record and the namespace stay, and a second
  run finishes. A record that cannot be used stays while a machine may
  still hold what attach wrote; no run will use it, so detach names the
  command that deletes it.
- **The inventory also holds what the agent's observation needs**: the
  digest key Secret, created empty by attach and filled by the agent, a
  Role that allows `get` and `update` on that one Secret by its name, and
  its RoleBinding.

## Consequences

- The machine configuration passes through `minosctl`, in memory, on the
  owner's machine, when it attaches with `--apply` and when it detaches.
  Before this decision `minosctl` never asked for it.
- `minosctl` links a YAML parser (`go.yaml.in/yaml/v3`) to read it.
- Attach by hand, with the files and `STEPS.md`, has no record. Detaching
  such a cluster with `minosctl` leaves the Talos configuration to the
  owner.
- Whoever may change ConfigMaps in `minosd-system` can make detach leave
  the feature on, or write back a switched-off field with other lists. The
  dry run prints what the record says.
- Detach no longer leaves the feature on because a Talos ServiceAccount of
  someone else exists: what attach writes lets in `minosd-system` alone, so
  such an account was never served by it. Detach names them.
- A configuration `minosctl` cannot write down faithfully (a key of the
  feature it does not know, a value that is not a plain name) is refused at
  attach.

Later ([ADR-0036](0036-detach-needs-the-owners-record.md)): the record in
the cluster alone no longer changes a machine. Detach acts on it only where
the owner's own copy, the file `attach-record.yaml`, says the same.
