# 0066. The agent's manage mode: an apply engine the owner switches on, built from the real configuration, one machine at a time in Talos's try mode

Date: 2026-11-26

Status: accepted. Builds on [ADR-0040](0040-agent-process.md) and
[ADR-0057](0057-cluster-intent.md).

## Context

The agent observes: no call of it changes a machine. The owner's intent
([ADR-0057](0057-cluster-intent.md)) is compared with the machines, and
the next step is to let the agent apply it, where the owner wants that.

What Talos gives, read in its source (v1.13.12 and v1.14.5) and tried on
two stands, one per line:

- No partial apply: `ApplyConfiguration` replaces the whole machine
  configuration, so whoever applies holds the machine's keys and sends
  them back.
- Talos's validation accepts a configuration whose machine document had
  its secrets replaced by the redaction text `REDACTED`: applied, it would
  write that text over the machine's CA key and tokens.
- A dry run's difference, and Talos 1.13's refusal of a change it cannot
  make without a reboot, print the secrets next to the change.
- Talos 1.14 makes every apply without a reboot and says "applied without
  a reboot" also for fields that act only at the next boot (`machine.env`,
  `machine.files` were seen); nothing on the node says a reboot is
  pending. A change of etcd's arguments waits for etcd's next start.
- No optimistic concurrency: a concurrent apply can be lost silently; a
  second apply while one runs is answered `FailedPrecondition`.
- The try mode activates a configuration without keeping it, and takes it
  back when its window ends or the machine restarts (both seen). There is
  no confirm call: a normal apply of the same configuration keeps it.
- Talos orders nothing across machines.

## Decision

- **A mode the owner sets in the cluster, in an image of its own.** The
  image attach installs, `minosd-agent`, is built without the engine: it
  holds no code that applies a configuration, its account may create
  nothing, and it refuses `--mode=manage`. `minosd-agent-manage` is the
  same command built with the tag `manage`, which adds the engine (package
  `apply`); it builds the engine only with `--mode=manage`. The switch is
  `manage.yaml`, written by `minosctl attach --agent-manage-image` and
  applied by the owner: the agent's Deployment with the manage image and
  `--mode=manage`, and a Role and RoleBinding `minosd-agent-manage` that
  allow creating Events in `minosd-system` and nothing else. The way back
  deletes the two and applies `agent.yaml` again; detach removes them by
  name and mark. The hub cannot switch the mode. This version takes no
  apply request: the request, the hub's per-cluster setting and the link
  messages come next.
- **Built from the real configuration.** For each machine the engine reads
  the active configuration and the kept one, refuses a pending try (below),
  patches in the parts of the intent the machine
  does not meet, with Talos's own patcher, in memory, and refuses the
  result if it holds the redaction text anywhere (as text or inside a
  base64 value), if it changes a field outside the line's list of fields
  the engine may change live, if it changes, adds or removes a value that
  Talos's redaction counts as a secret, if it changes nothing, or if the
  comparison of ADR-0057 does not find every path of the intent met in it.
- **What the hub may change.** In the manage mode whoever controls the
  hub can change the cluster's configuration within the live list: that is
  the owner's grant, made in the cluster (the paradigm's P2, revised on
  2026-11-26, says per mode what a compromised minosd can do). Secrets
  never leave the cluster. A strict mode, applying only what the owner
  signed with a key minosd never holds, is planned.
- **The live list.** For both lines: Talos 1.13's own list of fields it
  can change without a reboot, with `cluster` narrowed to the extra
  arguments of the API server, the controller manager and the scheduler,
  less the machine's authorities, the agent's own Talos API access and
  `machine.install`; on 1.14 `machine.env` and `machine.files` by name,
  and of the other documents only `KubeNodeConfig`'s labels, annotations
  and taints. Every other document is refused until tried on a stand. A
  test turns red when the Talos machinery in `go.mod` moves before the
  lists are read again.
- **Refused because Talos refuses them** (`fieldDeniedByTalos`): the extra
  arguments Talos sets itself and will not render (read from Talos
  v1.13.12 and v1.14.5 per component; a test compares them with those
  sources where the module cache holds them). Given one, Talos keeps the
  old static pod and the gates would pass on it.
- **Refused for the cluster's sake** (`fieldLocksOut`): arguments that
  would cut the owner or the agent off or break the cluster's identity,
  not security choices the owner may make: of the API server
  `service-account-issuer`, `api-audiences`, `etcd-prefix`,
  `etcd-servers-overrides`, `service-cluster-ip-range`, `bind-address`,
  `secure-port`, `advertise-address`; of the controller manager and the
  scheduler `bind-address` and `secure-port`.
- **A pending try.** A try writes only the active configuration; after a
  boot Talos has no kept configuration resource until an apply that keeps.
  A machine is taken as keeping what it runs only when the kept
  configuration is there and equal, or, when it is missing, when the
  active resource is at version 1, where a boot leaves it (seen on Talos
  1.13.12 and 1.14.5: 1 after a boot, 2 under a try, 3 after its
  rollback). Otherwise it is refused (`tryPending`), before "no change"
  is judged, and the rollout stops.
- **Order and gates.** Every machine is judged before any is changed;
  then control planes first, then workers, one at a time. Before each
  control plane, and after the last, every control plane passes the gates.
  Each machine: read again right before the apply (give up if it changed),
  apply in try with a window of two minutes, wait 70 seconds (past
  Kubernetes's 50-second node-monitor grace period and one 5-second monitor
  period: a node's Ready read earlier may predate the try), then gates
  three reads in a row (the machine answers; Talos says running and ready,
  the node's Ready condition among it; the kubelet is healthy; on a
  control plane etcd lists every control plane and each member, asked now,
  has no error, a leader and no alarm, and the API server's pod is Ready);
  a static pod the change restarts counts only once its status changed
  after the try; confirm with the same configuration in no-reboot at least
  30 seconds before the window ends, read back what runs and what is kept
  and compare parsed. Before a worker, the worker confirmed before it
  passes the gates again, after the next one's settling time and before
  its confirmation; and one Kubernetes request as the agent's own account
  (its own Lease) must succeed as a gate. A change that restarts a control plane's static
  pod (the API server, the controller manager or the scheduler) gets a try
  of five minutes, gates from 90 seconds and a margin of 60: on a stand
  such a restart passed its gates within two minutes once and not the
  next time. A lock answer starts again from the read. A gate
  that does not pass lets the window run out; the engine reads until it
  sees the old configuration and stops the rollout. No reboot is ever
  asked.
- **Closed states and reasons.** A machine ends `confirmed`, `rolledBack`,
  `refused`, `skipped` or `failed`, with a reason from a fixed list.
  Nothing of a configuration, of a dry run, of Talos's answers or of a
  contained panic leaves the engine: an error keeps only its class.
- **An Event per step**, in `minosd-system`, about the agent's Deployment,
  under the manage mode's Role.

## Consequences

- The observe image holds none of minosd's write code; the Talos client
  library it links for its reads keeps its own `ApplyConfiguration` in the
  binary, uncalled. Tests hold the engine to the manage build, its one
  write to one call in one file, and its gRPC to status codes. The release and the image build gain the manage agent.
- The engine holds the machines' keys in memory while it builds and
  applies; they travel inside the cluster only, over the Talos API.
- The owner's `talosctl` can still race the engine between its last read
  and its apply, and after its read-back; the last apply wins. On Talos
  1.13 any apply other than a try cancels the try's rollback, also one
  Talos then refuses (stated in the agent's limits).
- In the manage mode the agent's account can create Events in its
  namespace: a misbehaving pod could fill it with Events until they
  expire.
- A change whose harm shows after the window is kept.
- In the manage mode a compromised hub can change the cluster's
  configuration within the live list; the strict mode is planned for
  owners who want less.
- Fields Talos can change live and the engine refuses (`cluster.etcd`,
  `machine.install`, the rest of `cluster`, the other 1.14 documents, the
  arguments that lock out) need `talosctl`.
- A machine whose try rolled back since its boot, with no apply that kept
  after it, is refused until such an apply or a boot.
- A cluster attached through a hub's one-time link has no `manage.yaml`
  until `minosctl attach` writes one.

Later: 2026-11-26. A rollout called off while a machine is under its try
(the request canceled, the Lease lost, the process ending) sends nothing
more and reads the machine, with reads only, until its window has taken
the try back: it ends `rolledBack` with the reason `canceled`, or `failed`
as after any window. Before, it ended `failed` `canceled` at once and left
the machine to its window unseen. Apply requests come over the link
([ADR-0067](0067-apply-requests.md)); a step's record carries whether the
machine is a control plane.

Later: 2026-11-27, [ADR-0074](0074-apply-to-chosen-machines.md): a rollout may be
limited to chosen machines; the others are `notChosen`, and the gates still
read every control plane.

Later: 2026-11-27. The 70-second wait was a fixed figure, 20 seconds past
the 50-second `node-monitor-grace-period` Kubernetes 1.35 to 1.37 give by
default, and the flag can be set. The wait is now 30 seconds past the
longest grace period, and longer by as much as the longest
`node-monitor-period` exceeds 5 seconds, of every control plane's
configuration (its `KubeControllerManagerConfig` document or
`cluster.controllerManager.extraArgs`) and of the configuration about to be
sent to a control plane: 80 seconds by default. The short window is two and
a half minutes, and both windows grow by as much as the wait grows. A
control plane whose configuration cannot be read or does not load refuses
the machine before its try, and so does a period above ten minutes (the
new reason `gracePeriodTooLong`; a hub that does not know the reason refuses
the report, and the run stops).

Later: 2026-11-29, [ADR-0080](0080-apply-log-per-machine.md): the engine keeps a
log of its own steps for each machine, words of closed lists with times,
gates and the intent's paths, and the report carries it.

Later: 2026-11-29, [ADR-0085](0085-rollout-speed.md): a change of node labels and annotations only waits for the Node instead of the settling time; workers may go in batches after the first, control planes always alone.

Later: 2026-12-03, [ADR-0096](0096-agent-update.md): the Role
`minosd-agent-manage` also lets the agent get and patch its own Deployment
`minosd-agent`, by its name, for the agent update; the rule covers the whole
Deployment and the agent's code changes only its image, to a signed release
of the manage agent newer than its own. The Decision's "allow creating
Events in `minosd-system` and nothing else" no longer describes this Role.

Later: 2026-12-03. On Talos 1.14 the engine also changes, and may add, a
CRI fragment's content (`CRICustomizationConfig`), whose keys the hub and
the agent hold to a reviewed list: [ADR-0099](0099-cri-fragment-keys.md).

Later: 2026-12-03. The live list refuses on both lines the fields of the
owner's free text the intent refused before (files, environments, pods, a
registry's configuration, log destinations, the kubelet's credential
provider and extra configuration, the runtime spec, manifests and their
headers, the components' environments, the authorizer's and scheduler's
configuration): stored and compared, not applied, until each is tried on a
stand. A CRI fragment is applied only when the agent finds every key on the
reviewed list ([ADR-0101](0101-owner-text.md)).

Later: 2026-12-07. A control plane's API server passes the gates only when
Talos's status of its static pod says Ready and it answers 200 to
`/readyz` at the address the engine names the machine by and the port of
its configuration, asked only once the machine's Node carries the
control-plane role and only of a certificate with the API server's subject
([ADR-0118](0118-apiserver-gate-readyz.md)).
