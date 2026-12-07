# 0104. The agent's Talos upgrade engine: the factory's signature checked in the agent, its own machine last

Date: 2026-12-04

Status: accepted. Builds on [ADR-0100](0100-upgrade-requests.md) and
[ADR-0096](0096-agent-update.md).

## Context

Talos's `LifecycleService.Upgrade` (Talos 1.13 and later) only runs an
installer onto a machine's other boot slot. Pulling the installer, checking
etcd, draining the node, rebooting, waiting for the new boot, checking that
the machine runs the version and uncordoning are all done by the client:
`talosctl upgrade` does them, without an etcd check. Talos checks an image's
signature only when the owner's configuration has a rule for it. A machine
that fails before it is ready after the reboot boots its previous version
again, and says so only through its version.

The agent of a manage cluster is to run upgrade requests (ADR 0100) with
the same steps. The hub cannot name a machine's installer (it does not know
the machine's schematic), and should not be the one that vouches for it.

## Decision

- **An engine in the agent, not yet wired.** `internal/agent/upgrade` runs
  one request; no build of the agent holds it yet, and the agent does not
  say that it runs upgrade requests, so the hub keeps refusing them.
- **Everything decided before any machine changes:** each chosen machine
  is a member by its address; its version goes to the target by the Talos
  machinery's compatibility tables, never back, and through the lifecycle
  API (from 1.13); the target supports every kubelet the run installs and
  every control plane's API server, controller manager and scheduler; a
  cluster of two control planes is refused unless the request allows it.
  Anything the engine cannot decide refuses the request.
- **The installer from the machine's own schematic**, named as Talos names
  it: `factory.talos.dev/<platform>-installer/<schematic>:<version>`, the
  schematic from `ImageFactorySchematic` (1.14) or the `schematic` extension
  (1.13). A machine made by another factory, one that does not name its
  factory, one with secure boot, and one without a schematic are refused.
- **The factory's signature checked in the agent, offline.** The agent
  resolves the installer's tag to a digest, reads the image's cosign
  signatures from the registry's referrers (the hub's bounded fetch, now a
  shared package), and checks each against the Sigstore root built into the
  agent: subject exactly
  `image-factory-signing@talos-production.iam.gserviceaccount.com`, issuer
  `https://accounts.google.com`, a statement of an image signature of
  exactly that digest, whose subject's name ends in the machine's own
  `/<platform>-installer/<schematic>`. The version has no signed source:
  the factory names the image without it; the machine's version is read
  after its boot instead. No rule of the agent update applies to an
  installer.
  Talos then pulls and installs by that digest. A registry the agent cannot
  reach refuses the request before any machine changes.
- **Order:** control planes one at a time, a first worker alone (and the
  pause the request asks for), then workers in batches, and the machine the
  agent's pod runs on last of all, whatever its role: draining or
  rebooting it ends the agent's pod.
- **Per machine:** on a control plane every etcd member started, voting and
  healthy with a leader, and every control plane passing its gates, read
  before the machine is begun and again right before its reboot (the pull,
  install and drain between can take long; a gate that fails then leaves
  the machine installed, not rebooted, and stops the run); the version read
  again before the pull (at the target: passed; changed otherwise: the run
  stops); pull and install without a reboot (a non-zero exit code is a
  failure); cordon and drain when asked (a drain past its time leaves the
  node cordoned and the machine installed, not rebooted); reboot (asked
  once more when refused); a new boot ID; the version equal to the target
  in full, else rolled back by Talos and the run stops; the apply engine's
  health gates and the node Ready; uncordon, unless the node was cordoned
  before the run.
- **Reports** are a state of the contract's list and a reason of the
  engine's closed list per machine, never a text of Talos; a machine on a
  build that is not a release is reported without its from-version.
- **Cordon ownership.** "Cordoned" is reported before the cordon is asked
  for, so a session that ends during it leaves a report the next one reads.
  On a takeover a node is uncordoned only when the report said the run
  cordoned it (cordoned, draining, rebooting or checking, in a request that
  drains); never for a machine the report left installed, nor for one that
  turns out to run the version already.
- **Takeover:** a run another session began goes on from each machine's
  last reported state. Machines left in a step are judged first, before
  anything is planned: one that runs the target has its gates waited for;
  one reported rebooting or checking on its old version is a rollback by
  Talos when it booted after its step began (its boot time against the
  step's start, or a boot ID other than this session's first reading of
  it), and otherwise is waited for until it boots (none: the reboot was not
  seen, or the machine is not back when it stopped answering); one installed, cordoned or draining on its old
  version is installed again by the verified digest. A refusal of a
  takeover whose report holds a changed machine ends as a failure, never
  as a refusal: the contract's refusals say that nothing was changed.

## Consequences

- The agent's pod must reach factory.talos.dev. A cluster that pulls only
  through a mirror is refused until a mirror setting exists.
- Machines with secure boot are refused until their installer
  (`-installer-secureboot`) is checked the same way.
- A target newer than the Talos machinery the agent is built with is
  refused: the agent is updated first.
- A node the session taken over reported cordoned is uncordoned; whether
  it was cordoned before that run is not known then. A node cordoned by a
  session whose "cordoned" report never reached the hub stays cordoned.
- At a takeover, a machine that rebooted before this session first read it,
  whose clock puts that boot before its step's start (a skew larger than
  the time from the step's start to the reboot, which holds the pull and
  the install), and that booted its old version again, is waited for and
  ends "reboot not seen" rather than "rolled back by Talos". It stays
  installed and not rebooted in the report; nothing is changed on it.
- Cordon, drain and the node reads are an interface here; their Kubernetes
  implementation, with the rights it needs, comes with the wiring.

Later: 2026-12-04, the engine is wired to the agent link ([ADR-0107](0107-upgrade-wiring.md)): the manage agent runs upgrade requests, every Reboot waits for a taken report that says the machine reboots, and a fence ends what the engine otherwise runs to its end.

Later: 2026-12-04, a machine with no schematic and no system extension (installed from Talos's own installer) is upgraded with the factory's installer of the empty schematic, the one `talosctl upgrade` installs by default, verified as any other; a machine with extensions and no schematic is refused with its own reason, `extensionsNoSchematic`.

Later: 2026-12-04, an upgrade request may name the schematic of every machine's installer, acknowledged where it is not a machine's own ([ADR-0108](0108-upgrade-schematic.md)).

Later: 2026-12-06, a control plane's gates are read again right before its reboot, after the hub took the report that it reboots; a Reboot whose answer was not heard is never asked again (the boot ID decides), only one Talos refused before acting (FailedPrecondition, PermissionDenied, InvalidArgument, Unimplemented); a machine whose every call was refused gets its node back.

Later: 2026-12-07, a control plane's API server passes the gates only when it answers 200 to `/readyz` at the address the agent names the machine by and the port of its configuration, sent only to an API server; Talos's static pod status can only refuse ([ADR-0118](0118-apiserver-gate-readyz.md)).
