# Changelog

Each release upgrades in place from the previous one. Every version has
**Upgrade notes**, even if they say "None".

## Unreleased

- A Kubernetes upgrade's try that clearly cannot run is now taken back
  before the end of its window (ten minutes on a control plane, five on a
  worker's kubelet), where the agent can still act: the controller
  manager, the scheduler and the kubelet on any cluster, and the API
  server on a cluster with several control planes. On a single control
  plane the API server's change still waits for Talos's window: the agent
  loses its Lease about 20 seconds after the API goes down, before a
  crash can be read, and a fenced agent changes nothing. While a try is
  pending the manage agent reads from Talos a closed list of signals of
  the changed component, each of this try: a static pod's container of
  the target image restarted at least twice, its last exit failed,
  waiting with `CrashLoopBackOff` or `RunContainerError`; one waiting
  with `InvalidImageName` or `ErrImageNeverPull`; the kubelet service
  `Failed` on two reads in a row after its image changed. On one, it
  applies the machine's configuration from before the try without a
  reboot and the machine ends `failed` with the new reason
  `rolledBackEarly` (the request `gateFailed`). When Talos does not take
  that apply, the machine is read again and, if it is not running its
  configuration from before, the try's window is waited out: seen back
  during the wait it ends `tryRolledBack`, otherwise the new reason
  `rollbackUnconfirmed`. A machine read running its configuration from
  before ends `configChanged` when it keeps another one. A signal already
  present at the watch's first read counts only when it grows, so an
  adopted try may wait for the window. Pull errors, a pod that is not
  Ready, or a status Talos stopped refreshing still wait for the window.
  Only the API server on a single control plane (the case not covered) and
  a worker's kubelet were tried on a stand.
- A Kubernetes upgrade request now ends as `talosctl upgrade-k8s` ends:
  once every machine is done, the manage agent syncs the cluster's
  bootstrap manifests (kube-proxy, CoreDNS, flannel, their RBAC, the
  kubelet bootstrap token) from a control plane that runs the target, by
  server-side apply with Talos's field manager and inventory, pruning what
  Talos no longer renders, and waits for them to be ready. A later
  `talosctl upgrade-k8s --to <version>` finds nothing to apply. The
  request shows the step as `manifests`; in step mode it pauses before it
  (`nextStep.part` `manifests`). A sync that fails leaves the machines
  upgraded and ends the request `failed` with the new reason
  `manifestsSyncFailed`; `talosctl upgrade-k8s --to <version>` finishes it.
  The first sync brings everything Talos changed since the last one (a
  newer flannel image, for example, which restarts its pods), takes back
  fields Talos sets that were changed by hand (CoreDNS's replicas), and
  deletes what Talos no longer renders and carries Talos's inventory
  annotation, never a CustomResourceDefinition. An object in the inventory
  without the annotation (Talos itself lists existing objects so on
  clusters born before Talos 1.13) is kept and ends the request with
  `manifestsNotOwned`; `talosctl upgrade-k8s --to <version>` deletes it,
  and keeps it with `--manifests-no-prune`. What a sync
  leaves (Talos's annotation and field manager on the objects it took
  over, the inventory ConfigMap, a kube-proxy image set where it was
  unset) stays after detach, as after `talosctl upgrade-k8s`.
- A control plane whose kube-proxy image is not set in its configuration
  now gets it set to `registry.k8s.io/kube-proxy` at the target, as
  `talosctl upgrade-k8s` sets it (it was left alone, so Talos kept
  rendering kube-proxy at its own default version and the sync could not
  run); a configuration that disables kube-proxy is left alone.
- Before any machine changes, a Kubernetes request is refused when a
  member runs Talos older than 1.13 (`talosTooOld`), when the manifests or
  Talos's inventory hold objects of other kinds or namespaces than the
  sync applies (`manifestsOutsideSync`: an inline manifest of a CNI, for
  one; upgrade such a cluster with `talosctl upgrade-k8s`), when the
  sync would delete a CustomResourceDefinition (also
  `manifestsOutsideSync`), when the control planes render different
  objects (`manifestsDiffer`: one without the Talos API access document,
  for one), and, on a
  minor step, when the target removes flags, admission plugins or API
  versions the cluster uses (`removedFlagsInUse`,
  `removedKubeletFlagsInUse`, `removedApisInUse`), the checks of
  `talosctl upgrade-k8s`. The step from 1.37 to 1.38 is refused
  (`pathRefused`) until the agent's library knows it.
- The manage mode grants what the sync needs and no more: its ClusterRole
  writes ClusterRoles and ClusterRoleBindings (with escalate and bind) and
  CRDs (never deletes one), and a new Role and RoleBinding
  `minosd-agent-manage` in `kube-system` write ConfigMaps, Secrets,
  ServiceAccounts, Services, Deployments and DaemonSets there and update
  Talos's inventory ConfigMap alone. These rights are close to
  cluster-admin; the plan of `minosctl manage on` and the console say so
  before the owner answers. `minosctl manage off` and detach remove all of
  them, the bindings first; a `manage on` whose Deployment fails, cannot
  be read back or reads back otherwise takes back the rights it created
  and puts back those it changed. A detach by an earlier `minosctl` leaves
  the Role and RoleBinding in `kube-system`: `kubectl --context
  KUBE_CONTEXT -n kube-system delete rolebinding,role -l
  app.kubernetes.io/managed-by=minosctl --field-selector
  metadata.name=minosd-agent-manage` removes them.
- API: `UpgradeRequest.manifests` (read-only), the step part `manifests`,
  the reason `manifestsSyncFailed`, and new words for machines and
  refusals; all additions to open enums.

- Upgrade requests can run in steps. Made with `pauseAfterEachStep`, a
  request pauses after every step that ended done and names the next one
  (`nextStep`); `resume` lets exactly one step run. A step is one machine
  for a Talos upgrade; for Kubernetes, one machine's kubelet with its
  drain and uncordon, and, where the control planes' static pods move
  first, one step per control plane for them. Workers go one at a time in
  step mode. `POST .../upgrade-requests/{id}/pause` pauses a running
  request after the step under way, before the next begins, and
  `POST .../upgrade-requests/{id}/run-without-pauses` runs the rest
  without pauses. While paused no node is cordoned by the request and no
  change is under way, and nothing ends a pause by time: a paused request
  no longer fails `agentLost` ten minutes after its agent went quiet; a
  new session of the agent takes it over, still paused. Step mode needs an
  agent of this release (409 `agentCannotStep` otherwise).
- The console upgrades Kubernetes as well as Talos: the upgrade wizard
  asks what to upgrade first, offers the Kubernetes versions the hub
  gives, says which checks the agent runs (removed APIs and flags on a
  minor step, and the images' signatures),
  and leaves out the options of a Talos upgrade. Its Options
  step chooses the pauses: none, after the first worker, or after every
  step. An upgrade's page has Pause after this machine (after this step
  for Kubernetes), Continue, which names the step it runs, and Run the
  rest without pauses; a request paused between steps says that no node is
  cordoned and nothing is under way. A Kubernetes request that ended done
  without the agent's sync of the manifests (an agent of an earlier
  release) shows the `talosctl upgrade-k8s --to` command that syncs them.
  A machine that says `cordonKept` is shown as a node that may be left
  cordoned, with `kubectl get node` and `kubectl uncordon`.
- Changed: a request that pauses after its first worker now ends there
  (the next machine skipped, `unexpected`) when any machine of the
  request keeps a cordon the agent could not give back (`cordonKept`,
  `nodeReplaced`), instead of pausing with the node cordoned: a pause
  holds no cordon. Uncordon the node by hand once checked and make the
  request again.
- Changed: a node an agent finds cordoned after a takeover from a report
  that said `cordoning` (the answer to the earlier cordon was not heard)
  is said `cordonKept`, not `cordonedBefore`, so that a later takeover
  leaves it cordoned and pauses with it nowhere. On a machine found at
  the version and on the only node that takes pods the node is not read,
  and `cordonKept` may name a node that is not cordoned.
- Changed: a new session of the agent that takes a request over now runs
  every machine the earlier session left in a step to its end first,
  before any machine not begun, whatever its place in the order; also in
  requests without pauses. The agent's own machine stays last: when it is
  the one left in a step, a request with pauses ends at its next pause
  (`unexpected`).
- The README, the concepts page, the FAQ, SECURITY.md and the API's own
  description said that minosd runs no Talos upgrade and changes a cluster
  only through an apply. In the manage mode the agent also runs Talos
  upgrade requests, which drain and reboot machines, and updates itself:
  the texts now say so.
- `minosctl detach` said only that a copied agent certificate works for at
  most six hours; it now also says that in that time it can make
  credentials that last much longer, and to treat the cluster as
  compromised.
- Fixes for code scanning: `minosctl attach` writes the join token's
  Secret with the JSON encoder (the bytes are the same for every name it
  is given); a line number in an intent's refusal is bounded; the
  console writes every "%" of a batch size with its space.
- The manage agent reads a control plane's etcd and the other control
  planes again right before it reboots it, after the hub took the report
  that it is rebooting: a member that fell ill during that wait stops the
  machine installed and not rebooted.
- A reboot whose answer was lost is never asked again: the agent waits for
  the machine's new boot. A reboot Talos refused is asked once more, and a
  machine whose every reboot was refused gets its node back.
- The agent numbers its reports of an upgrade request in each session, and
  the hub keeps a report only when its number is higher than every one it
  took: a late copy of an older report no longer moves a machine back (a
  machine `rebooting` back to `installed` would be installed again by the
  session that takes the run over).
- A request the agent refused before any machine changed says why: the
  API gives the agent's word as `refusedBecause` (a read-only field), also
  when the refusal was decided on no machine, and the console says it.
- The agent uncordons only the Kubernetes Node it cordoned, by its UID. A
  Node made again at the machine's address keeps its cordon
  (`nodeReplaced`), and so does one an earlier agent cordoned in a run this
  one takes over (`cordonKept`); the console names the `kubectl uncordon`
  to run once checked.
- A late call of the fence's timer no longer cuts an upgrade run that a
  report taken had just renewed.
- The hub brings its own agent images: a hub of a release hands out
  `ghcr.io/minosfleet/minosd-agent` and `minosd-agent-manage` of its own
  version, by digest, once it has resolved their tags and checked their
  signatures itself with the agent's checks (this project's release
  workflow at that tag, the signed name and version). Until then it makes
  no attach link and offers no agent update, and says why. The settings
  `agent-image` and `agent-manage-image` now override; a new
  `agent-registry` names a mirror. An override of an older release than
  the hub is handed out and warned about in the log and on the console's
  Agent card.
- The chart of a release no longer names the agent images; the new value
  `hub.agentRegistry` names a mirror.
- `GET /api/v1alpha1/agent-images` has a new read-only field,
  `olderSettings`.
- Upgrade requests have a second kind, `kubernetes`: it changes the image
  fields of each machine (the kubelet, and on a control plane the
  apiserver, controller manager and scheduler), installs nothing and
  reboots nothing, and leaves the bootstrap manifests to `talosctl
  upgrade-k8s --to <version>`. The manage agent of this release runs it;
  the hub refuses such a request with the conflict
  `agentCannotUpgradeKubernetes` for an agent that has not said it runs
  them, and never gives one to it. The hub
  judges one from the cluster's view first, with the new rules
  `versionsUnknown`, `wouldDowngrade`, `skipsMinor`, `talosNotSupported`
  and `controlPlanesFirst`, and refuses the options of kind talos for it
  (`talosOnly`).
- `GET .../upgrade-targets?kind=kubernetes` lists at most two Kubernetes
  versions (the newest patch of the next minor and of the running one),
  from the Kubernetes project's release markers (`source: release`) or
  the versions file, with the same checks read for that kind; the answer
  says its `kind`. New words in open enums: `talosOnly` and the rules
  above, `agentCannotUpgradeKubernetes`, `skipsMinor`, `release`,
  `removedApis`, `removedFlags`, `imageSignatures`.
- The link's Hello has a new field, `upgrade_kubernetes`, which the
  manage agent of this release sets.
- The manage agent runs upgrade requests of kind `kubernetes`. It checks
  the whole request first (every machine's Talos supports the version,
  one minor at most from the lowest version any component or kubelet
  runs, no machine runs a newer one, a control plane left out of the
  request already runs it, each image named by a version tag). Then, per
  machine, control planes first and the agent's own machine last, it
  pulls the images and moves the API server, the controller manager, the
  scheduler, the kube-proxy field and the kubelet, each as one change of
  the machine's configuration in the field it holds, keeping the image's
  registry and repository and a kubelet's `-fat` or `-slim`. Each change
  is tried in Talos's try mode and kept only after its static pod, or the
  kubelet and its Node, run the version and every health gate passed; a
  gate that does not pass leaves the change to Talos, which takes it back,
  and the request ends `gateFailed`. New machine states: `pullingImages`,
  `upgradingApiServer`, `upgradingControllerManager`,
  `upgradingScheduler`, `settingKubeProxy`, `upgradingKubelet`; new
  reasons: `controlPlanesFirst`, `configUnread`, `imageNotSet`,
  `imagePinned`, `imageNotBuilt`, `tryPending`, `configChanged`,
  `configLocked`, `applyRefused`, `tryRolledBack`, `rollbackNotSeen`,
  `apiServerBehind`. A machine's `fromVersion` in such a request is its
  lowest Kubernetes version. Objects of APIs the version removes are not
  checked (the upgrade targets' `notChecked` said the agent would). In the
  manage mode whoever controls the hub can now also move a cluster's control-plane static pods, kube-proxy
  field and kubelets to a newer Kubernetes version of the same or the next
  minor, restarting them and draining nodes. A try left pending by a lost
  Lease is judged at its own field: kept by the same pod, waited out and
  made again by another, which refuses a machine that keeps no
  configuration since its boot (`tryPending`). With the drain, a node whose kubelet was tried
  and did not stay stays cordoned, and the agent's log names the
  `kubectl uncordon` command.
- A restart, rollout or drain of the agent's pod no longer leaves the
  cluster without reports for about 90 seconds: a pod that gives up the
  agent's Lease without a goodbye ends its session at the hub with a new
  link call, `HandOver`, and the next pod is granted a session at once.
  It is not a goodbye; the cluster is shown as it was.
- Before any machine changes, the manage agent checks the signature of
  every Kubernetes image a request sets, offline against the Sigstore
  root built into it: kube-apiserver, kube-controller-manager,
  kube-scheduler and kube-proxy from `registry.k8s.io` signed by the
  Kubernetes project's release identity, the kubelet from
  `ghcr.io/siderolabs/kubelet` signed by Sidero Labs, each resolved to its
  digest and the signature tied to that digest. An image of another
  repository (a mirror's path or a private registry in the machine's
  configuration) is refused `imageRepositoryNotChecked`; a tag the
  registry does not have `imageNotFound`; a registry that does not answer
  within a minute `imageRegistryUnreachable`; and a signature that is
  missing, does not verify, is another identity's or names another image
  `imageSignatureMissing`, `imageSignatureInvalid`, `imageSignerOther` or
  `imageSignatureOtherImage`, which end the request `signatureRefused`.
  Every distinct image the plan names is checked, also a field already at
  the target, and so is the kube-proxy image of every control plane the
  manifests sync may read (one the request leaves out, one done before a
  takeover, and each of a request that only syncs); a field's change
  applies only an image the check passed, and the sync refuses a rendered
  kube-proxy image the check did not pass (`imageRepositoryNotChecked`,
  a new value of the sync's reasons). A call-off during the check ends
  the request `canceled`; every answer of a registry is cut at 128 KiB
  whatever size it says. There is no override; `talosctl upgrade-k8s`
  upgrades such a cluster. The seven words are new values of the machine
  reasons' open enum. Two limits follow: a
  request with a machine already at the target whose image is of another
  repository (a mirror's path) is refused whole, and a request that only
  syncs the manifests (every machine at the target) needs the registries
  too. What this proves: the request names only the five upstream
  repositories and each tag resolves upstream to a digest signed by the
  Kubernetes release or Sidero Labs. It does not tie
  what a machine pulls to that digest: the machine pulls the tag, through
  its configuration's registry mirrors (which an apply request in the
  manage mode can change) and Talos's `ImageVerificationConfig`, off by
  default. A signature binds a digest, not a version, so an older signed
  image served under the new tag passes, and the static pods' gates read
  only the image's name. Every takeover checks again: a registry or its
  signatures away then ends a half-done rollout `machineFailed` (a
  machine not begun is skipped, the one the word is on with the word,
  the others `halted`; a worker in its kubelet step ends failed `halted`;
  the word reaches `refusedBecause` only when nothing had changed, and is
  otherwise in the agent's log). The upgrade targets' `notChecked`
  `imageSignatures` is now the agent's.
- The gates of an upgrade request no longer take a control plane's API
  server as up because Talos's status of its static pod says Ready:
  Talos keeps that status when it cannot read a new one, which happens
  while the API server is down. The manage agent now asks the API server
  itself, `GET /readyz` at the address it names the machine by and the
  port of its configuration, with its service account token and the
  cluster CA; only a 200 passes, and the status can still refuse. The
  token goes only to a machine whose Node carries the label
  `node-role.kubernetes.io/control-plane` and to a certificate with the
  API server's subject (`CN=kube-apiserver, O=kube-master`), both
  checked before anything is sent. Its log names the class of an answer
  that is not ready, never what the server sent: `refused` (nothing
  listens), `timeout` (no answer in time), `unreachable` (any other
  failure to connect, such as a host-unreachable or administratively
  prohibited ICMP message; a port-unreachable reject or a reset gives
  `refused`), `tls` (the certificate does not chain to the cluster CA or
  does not name the address, or the peer speaks no TLS), `notAPIServer` (a certificate of
  the cluster CA for the address whose subject is not the API server's),
  `notControlPlaneNode` (no Node with the control-plane role has the
  address as its InternalIP, or the Nodes could not be read),
  `status <code>` (any answer but 200), `portUnread`, `canceled`,
  `address` and `unknown`.
- The gates of an apply request now read a control plane's API server
  the same way: Talos's status of its static pod Ready and `GET /readyz`
  answering 200 at the address the agent names the machine by and the
  port of its configuration, the Node's control-plane role read first and
  the certificate's subject checked, with the same classes in the log
  (`apply:` instead of `upgrade:`). A failure keeps its gate,
  `apiServerNotReady`.
- The agent reaches Talos while the cluster's DNS is down. Each of its
  pods, whether or not it holds the Lease, reads the API servers'
  addresses from Talos at its start and every three minutes (the
  resource `Endpoints.kubernetes.talos.dev` `kube-apiserver` only, never
  the members, which are each machine's own words), and every Talos
  client of the agent dials them beside `talos.default`, at port 50000,
  and spreads its calls over all that answer; the agent's client verifies
  each against the Talos CA of its credential, by the address dialled.
  They stay in the pod's memory; a read that fails keeps them; a stopped
  agent reads none.
  Before, a cluster whose CoreDNS pods were all on one unreachable machine
  showed its agent stale although every control plane answered. A pod that
  starts while DNS is already down still waits for it.
- After a Busy answer the agent says Hello again within 10 seconds, not
  30: a pod that took the Lease from one that stopped hard gets its
  session sooner after the old one ends.
- The agent runs as two pods of one identity: the one that holds the
  agent's Lease reports, the other stands by and reads only the API
  servers' addresses from Talos. When the holder ends, the next pod to ask
  takes the Lease, so the agent keeps reporting through a reboot or a
  drain of one machine. The Deployment updates with a rolling update (a
  new pod before an old one goes) instead of Recreate, prefers to put the
  two pods on different machines and on control planes, and tolerates a
  control plane's taint `node-role.kubernetes.io/control-plane` in both
  modes. These are preferences read when a pod is placed: nothing spreads
  the pods again later, and both can end on one machine. There is no
  PodDisruptionBudget, so the agent never blocks a drain. An apply request
  whose pod ends does not survive the hand-over: it fails, and you ask
  again. A stopped agent (revoked, its certificate ended) stops both pods.
- An agent says the image of its own pod in its Hello, not the image of
  its Deployment: during a rolling update an old pod that takes the Lease
  says the old image, so an agent update ends `done` only when a pod of
  the new image reports.
- A new agent pod counts as available after it has run for 30 seconds
  (`minReadySeconds`), so an image that ends soon after its start leaves
  the old pods running.
- A manage agent whose Deployment no longer runs the manage mode
  (`minosctl manage off`, or `agent.yaml` applied by hand) stops acting in
  that mode within about 30 seconds: it takes no request, ends its runs as
  at a stop, and gives the agent's Lease up to a pod of the new template.
  The pod that made an agent update does the same once it has reported.
- `minosctl manage on` and `manage off` wait, at most five minutes, until
  every agent pod runs the template they wrote and no pod of an earlier one
  is left, and say the switch is done only then; otherwise they fail,
  naming what is left and the `kubectl` commands to look and to wait.
- An agent update is refused `deploymentChanged` when the agent's
  Deployment names another image than the agent's own pod runs (a rollout
  under way, or a change of yours).
- After an update that failed because no agent of the new image came back,
  the console shows the command that puts the previous image back also
  when the cluster is connected: the old pods run on and report.

### Upgrade notes

- An attached cluster keeps one agent pod until its Deployment is applied
  again: run `minosctl attach` again on a cluster in the observe mode, or
  `minosctl manage on` on one in the manage mode (or apply `agent.yaml` or
  `manage.yaml` again with `kubectl apply --server-side
  --field-manager=minosctl`). An agent update from the console changes
  only the image and keeps one pod.
- A manage agent reads its own pod to say its image, by the pod's name
  and UID that its Deployment gives it, on the manage ClusterRole's right
  to list pods. On a cluster switched to the manage mode before that
  ClusterRole or those names existed, the agent says no image and an
  agent update from the console is refused `imageUnknown` until
  `minosctl manage on` is run again.
- Run `minosctl manage on` with this release's `minosctl` before you
  update a manage agent from the console to this release. A Deployment
  switched to the manage mode by an earlier `minosctl` lacks the pod's
  name and UID (or the ClusterRole's right to list pods): the new agent
  then says no image, and the update ends `failed` (`notBack`) although
  its pods run the new image.
- "Apply `agent.yaml` or `manage.yaml` again" means the files this
  release's `minosctl attach` writes, with this release's images. An
  earlier agent image written into the new manifest runs earlier code as
  two pods, which that code was not made for.
- The agent now also connects to the API servers' addresses on port
  50000, beside the Service `talos.default` (whose backends Talos takes
  from the same resource). An egress rule of your own for the agent's pods that allows
  only the Service must allow these too; otherwise the agent works as
  before and still needs the cluster's DNS.

- The manage agent's pod must reach every control plane, at the address
  the agent names it by, on the API server's port (6443 unless the
  configuration says otherwise) for its upgrade and apply gates, and each
  control plane's Node must carry the label
  `node-role.kubernetes.io/control-plane`; otherwise every upgrade and
  apply request stops before any machine changes, and the agent's log
  names the class (a firewall that rejects gives `unreachable` or
  `refused`, one that drops `timeout`). An upgrade request, or an apply
  request with a control plane to change, ends its first machine
  `notHealthyBefore` (an apply with the gate `apiServerNotReady`); an
  apply request with only workers to change skips them
  `controlPlanesUnhealthy`.
- A cluster switched to the manage mode before the ClusterRole
  `minosd-agent-manage` existed, whose agent was then updated from the
  hub, has no right to list Nodes: with this release every apply request
  stops before any machine changes, and the agent's log says
  `notControlPlaneNode`. Run `minosctl manage on` again (or apply the
  manage manifest again).
- The manage agent's pod must reach `registry.k8s.io` (which redirects
  to Google's Artifact Registry) and `ghcr.io` anonymously over HTTPS for
  a Kubernetes upgrade request; an egress list that does not allow them
  refuses every such request `imageRegistryUnreachable`.
- The manage agent of this release needs `minosctl manage on` again (or
  the manage manifest applied again) for its wider ClusterRole before it
  runs a Kubernetes upgrade request; until then such a request is refused
  `rightsMissing` before any machine changes. Talos upgrades do not need
  it. Update the hub before the agent: a hub of an earlier release refuses
  the agent's reports that carry the manifests step.
- The store's schema moves to version 35 at the hub's start (the table of
  upgrade requests gains the manifests step and two words, which SQLite
  does by copying the table).
- The store's schema moves to version 34 at the hub's start (two columns
  of upgrade requests; the kind of an upgrade request may be `kubernetes`,
  which SQLite does by copying the table of upgrade requests; a column of
  clusters; then four columns of upgrade requests for step mode and a
  column of clusters).
- A hub process of an earlier release on schema 34 knows nothing of step
  mode: a request it gives to the agent runs without the step mode's
  pauses, and it ends a paused request `agentLost` ten minutes after its
  agent went quiet. Run every hub process of one store on this release
  before you use step mode.
- Update every hub process before the agent: this release's manage agent
  runs upgrades of Kubernetes, and a hub of an earlier release refuses its
  reports that name the new states and reasons. A hub process of an earlier release on schema 33
  fails every apply poll of a cluster while a request of kind
  `kubernetes` is pending or sent there.
- The hub reads `https://dl.k8s.io/release/stable-1.N.txt` (HTTPS) when
  someone reads the Kubernetes upgrade targets: an egress rule of your own
  must let it, or set `--kubernetes-release-url` to a mirror, or give the
  hub `--talos-versions-file` as an object with a `kubernetes` list.
  `--talos-versions-file` as a plain array still works and gives no
  Kubernetes targets.
- Update the hub before the agent. A hub of an earlier release refuses a
  report of this agent that names a machine `nodeReplaced` or `cordonKept`:
  the agent then calls the run off, no further machine is begun, and the
  request ends `agentLost`. This hub takes the reports of an earlier agent
  in the order they come, as before. A node an earlier agent cordoned in a run that an
  agent of this release takes over stays cordoned (`cordonKept`).
- An agent of this release talking to a hub of an earlier one: the hub
  does not know the hand-over, and the next pod waits for its session
  timeout, as before. Update the hub first.
- Leave `hub.agentImage` and `hub.agentManageImage` (or `agent-image` and
  `agent-manage-image`) empty to hand out the images of the hub's release.
  An upgrade with `--reuse-values` keeps the values of an earlier chart,
  which named the agent images of its own release: the hub then hands out
  those older images and warns. Upgrade with `--reset-then-reuse-values`,
  and clear the two values if you set them yourself.
- The hub now reads `ghcr.io` at its start (HTTPS): an egress rule of
  your own must let it, or name a mirror with `hub.agentRegistry`, or set
  the two images.

## 0.2.0-alpha.7

A pre-release that lets the manage agent upgrade machines installed
without the image factory: a stock amd64 machine with no extension takes
the factory's installer of the empty schematic, signature-checked. An
upgrade request may also name a schematic of official extensions, which
the agent checks against the factory's text, with an acknowledgement.
The contract's breaking-change check against 0.2.0-alpha.6 finds no
break.

### API

- An upgrade request may name the image factory schematic of every chosen
  machine's installer (`schematic`) and acknowledge that machines whose own
  schematic differs change their extensions (`schematicOverride`). The
  agent reads the schematic from the factory, checks its content against
  the id and takes only official system extensions
  (`schematicNotExtensionsOnly` otherwise: no kernel arguments, META,
  embedded configuration or overlay). The installer still comes from the
  factory, its signature checked for that schematic. Without the
  acknowledgement the agent refuses such a machine before any machine
  changes (`schematicNotAcknowledged`). A machine's own schematic that
  holds more than official extensions is never replaced
  (`ownSchematicNotExtensionsOnly`). Machines already at the target keep
  theirs. New words: the
  rules `notASchematic` and `overrideWithoutSchematic`, the conflict
  `agentCannotNameSchematic` (an agent of an earlier release, which the hub
  never gives a named schematic).

### Console

- The upgrade wizard's Options choose the installer's schematic:
  Automatic, or one named and confirmed. Review and the request's page say
  it.

### Fixed

- An upgrade request is no longer refused with `schematicUnknown` on
  machines installed without the image factory and without extensions
  (Talos's own installer or image): the agent upgrades them with the
  factory's installer of the empty schematic, as `talosctl upgrade` does
  by default on metal, its signature checked as any other, on amd64 only
  (another architecture is refused, `stockOtherArch`: an image with an
  overlay looks the same). A machine with extensions and no schematic is
  refused with its own reason, `extensionsNoSchematic`, which the console
  says in words.
- The upgrade wizard told the owner of an agent that does not run upgrades
  to update it; it now says to run `minosctl manage on` with this release,
  which is what gives the agent its own pod's name and the drain's rights.

### Upgrade notes

- The store's schema moves to version 31 at the hub's start (two columns of
  upgrade requests, one of clusters).
- A request that names a schematic needs an agent of this release: an
  earlier agent is refused with `agentCannotNameSchematic` until it is
  updated. Requests without a schematic work with either.
- Update the agent from the console (the hub offers its own manage image).
  A hub whose settings name the agent's images (`--agent-image`,
  `--agent-manage-image`, or the chart's `hub.agentImage` and
  `hub.agentManageImage`) keeps handing out those: set them to this
  release's digests, or leave them unset with the chart, before you update
  the agents.

## 0.2.0-alpha.6

A pre-release in which a cluster in the manage mode can be upgraded to a
newer Talos from the hub: an upgrade request, run by the cluster's own
agent machine by machine, with the installer's signature checked in the
agent, the etcd gate read right before each control plane's reboot, and a
drain by eviction. The console gains a wizard and an upgrade's page. The
manage mode gains a ClusterRole for the drain and a toleration of a
cordoned node: run `minosctl manage on` again (see the upgrade notes).
The API gains the resources `upgrade-requests` and `upgrade-targets`; the
contract's breaking-change check against 0.2.0-alpha.5 finds no break,
and what a viewer may read changes (see the upgrade notes).

### API

- The intent refuses only the cluster's own secrets: fields Talos redacts,
  the `RegistryAuthConfig` and `RegistryTLSConfig` documents, and a private
  key anywhere in the text (a PEM block that is not a certificate, a
  request, a revocation list, a public key or a signature, its base64, a
  binary scalar). Free-form fields (files, environments, manifests,
  untyped configuration, any CRI fragment), secret-named keys, URLs with
  credentials and certificates are stored as written. The refusal reasons
  keep their names; `keyMaterial` now means a private key and
  `secretField` a secret document.
- A viewer of a cluster reads its intent, layers and kept versions without
  their text and digest, and its history without values; operators and
  admins read them.
- The manage mode does not apply the owner's free-form fields: files,
  environments, pods, a registry's configuration, log destinations, the
  kubelet's credential provider and extra configuration, manifests and the
  1.14 documents that hold them are stored and compared, and an apply that
  changes one is refused (`fieldNotLive`). A registry's configuration and
  log destinations are no longer settings.
- A revert never removes a CA certificate, an accepted authority, the
  service-account issuer, the cluster's id, name or endpoint, or a
  machine's type.
- Upgrade requests, the hub's side: `POST/GET
  /clusters/{clusterId}/upgrade-requests`, with cancel and resume, for an
  upgrade of Talos on a cluster's machines; one of an upgrade request, an
  apply request and an agent update is open on a cluster at a time (the
  new conflict `upgradeOpen` of the other two). The hub refuses them with
  the conflict `agentCannotUpgrade` until the cluster's agent says that it
  runs them.
- Upgrade targets: `GET /clusters/{clusterId}/upgrade-targets` lists the
  stable Talos versions newer than the oldest one a machine runs, newest
  first, each with its relation and checks (the step from each machine's
  version and the running Kubernetes by Talos's own tables, etcd, the
  agent, what is open) and what only the agent checks. The hub reads the
  list from the image factory (`--talos-factory-url`, at the first read,
  kept an hour) or from a file (`--talos-versions-file`), and answers 502
  with `versionList` when it has none. A target older than a machine's
  version fails its path (`wouldDowngrade`); while the agent does not
  report, the checks of the view are `unknown` (`viewNotCurrent`).
- Import from the cluster: `GET /clusters/{clusterId}/intent/import-proposal`
  proposes the intent's first version from the agent's last report of the
  settings, the fields the manage mode may change (values equal on every
  machine as the text, on a role as a role layer, the rest as one
  machine's layer, at most 100 layers; settings held only as digests and
  the kubelet's image left out and listed), for operators; it stores
  nothing, and a 409 says why in `conflict`. The console's page of that
  name saves the ticked parts with the existing create operations.
- Upgrade requests over the agent link, the hub's side: the agent says in
  its Hello whether it runs them (recorded at every Hello), the hub gives
  one in the reply of the agent's poll, and the agent reports each machine
  (state, reason word, the version it ran, times, the installer's digest),
  its pause and its end. A machine of a request shows `installedDigest`,
  and the machine state `alreadyAt` (it ran the version already) joins the
  list; `skipped` now means only that the run stopped before the machine.
  The reason `notTaken` joins the closed list: a request still pending
  after thirty minutes, or whose agent says in a new session, before it was
  given the request, that it no longer runs them, ends with it. A request
  the agent was given ends `agentLost` when the agent says nothing of it
  for ten minutes, says in a new session that it no longer runs them, is
  asked for it from another session before it said it runs it (at once),
  or does not report the end of a canceled one within its drain timeout and
  ten minutes. While an upgrade request is open the hub gives no apply
  request and no agent update, also ones a hub of an earlier version made.
  The manage agent of this release runs them (Manage mode, below).
- Upgrade requests are taken over by the agent's next session: a request
  that runs or is paused when its agent's session ends (its pod restarted,
  or the machine it ran on rebooted) and was not heard of for two minutes
  is given to the cluster's next session that runs upgrade requests, with
  the last step of each machine and whether its pause was resumed, before
  its ten minutes run out; reports of the earlier session are refused from
  then on. A paused request nobody resumed stays paused across a takeover,
  and a report that moves any machine before the resume is refused; the
  agent's engine pauses before it changes any machine on such a takeover.
  A request of every machine is given for the machines of the cluster's
  view at that moment: a machine that joins later is `notChosen`, and the
  request is `done` when every machine of that list is; a view of more
  than 256 machines, or with a machine named by no address, ends it
  `refused` at once. A request the hub ended (`agentLost`) after the agent
  began it holds the cluster, until the agent reports its end or for its
  drain timeout and ten minutes: no apply request, agent update or other
  upgrade request is given meanwhile. A machine's reason must be a word of
  the agent's list; a report that names no machine, an end included, keeps
  the machines.

### Manage mode

- The manage agent runs Talos upgrade requests. It checks the path, the
  Kubernetes version and the image factory's signature of each machine's
  installer before it changes any machine, then takes the control planes
  one at a time, a first worker alone, the workers in batches and the
  machine it runs on last: install, cordon and drain when asked, reboot,
  the version read in full, the gates, uncordon. It says in its Hello that
  it runs upgrade requests only when its own pod is named to it (the
  Downward API of this release's manage Deployment) and its account has
  every right of the manage mode's ClusterRole, asked of the cluster by a
  SelfSubjectAccessReview at every Hello; otherwise it says why once in
  its log and the hub refuses requests with `agentCannotUpgrade`. A
  machine is rebooted only after the hub took the report that says it
  reboots. A run whose reports the hub has not taken for 90 seconds, or
  whose session or Lease is lost, changes no machine from then on and
  reports no end; after 90 seconds of silence the agent also starts a new
  session, and the hub's takeover gives it the request, as when the
  agent's own machine reboots under it. The only node of a cluster that
  takes pods is neither cordoned nor drained (`notDrainedOnlyNode`); a
  run whose rights are gone when it begins is refused (the agent's log says
  `rightsMissing`). A review of the rights the cluster does not answer is
  asked again three times before the Hello goes out without
  `upgrade_requests`. A fresh request fenced before the hub took any of its
  reports keeps the session and is run again when the hub gives it again. The manage mode's Deployment
  tolerates a cordoned node (`node.kubernetes.io/unschedulable`,
  `NoSchedule`), so that the agent's pod comes back to its own machine
  after that machine's upgrade; `manage off` removes the toleration. The
  observe image holds none of this code.
- `minosctl manage on` also applies the ClusterRole and
  ClusterRoleBinding `minosd-agent-manage` (of no namespace): list and
  patch of Nodes, list of Pods, create of `pods/eviction`, for upgrades
  (the node's Ready, and the drain: cordon by `spec.unschedulable`,
  eviction through the Eviction API, uncordon; DaemonSet pods, mirror pods
  and the agent's own pod, named by the Downward API, are left). The
  roles are applied and checked before their bindings, and a switch that
  fails asks to delete what it created. `manage off` and detach delete
  them, also when the hub is gone; attach asks the cluster that the
  agent's account may neither patch Nodes nor evict Pods and refuses when
  it may; `manage off` asks the same after the observe agent runs and ends
  with an error when it may; attach refuses to go on over them. They are in the attach inventory. The code
  that uses them is in the manage build only.

- On Talos 1.14 the manage mode applies a CRI fragment
  (`CRICustomizationConfig`) of reviewed keys (today Spegel's
  `discard_unpacked_layers`), and adds the document where a machine has
  none; containerd restarts, the machine does not reboot (seen with
  talosctl on a 1.14 stand; the engine's own try was not run there). A
  fragment replaces a machine's fragment of the same name whole. minosd
  never removes a fragment: use `talosctl`.

### Console

- Talos upgrades from the console, on a cluster in the manage mode that
  takes requests: **Upgrades** in the cluster's tree lists its upgrade
  requests, and **Upgrade Talos…** opens a wizard at its own address
  (`/clusters/<id>/upgrades/new`), one step per screen: what (Talos;
  Kubernetes is not offered yet), the version (from the upgrade targets,
  a version whose checks fail cannot be picked), the checks (the hub's
  five, and the installer's signature and disruption budgets said as the
  agent's), the options (machines, drain and its timeout, workers at
  once, a pause after the first worker, two control planes only when
  allowed) and the review (every machine in the order the agent takes
  it), then Start. An upgrade's page (`/clusters/<id>/upgrades/<id>`)
  follows it live: each machine's step, version and time, Stop after
  this machine and Resume, and what a stopped upgrade left (a version
  installed and not rebooted, one Talos rolled back, a cordon) with the
  `talosctl` or `kubectl` command that finishes it. Stop is not a
  rollback.
- On a cluster that manages, the cluster's tree has ten pages: the digits
  open the first nine, and Attachment is reached by `]` or the tree.

### Install

- The chart takes the Talos versions the upgrade wizard offers:
  `hub.talos.factoryURL` (the hub's default, `https://factory.talos.dev`;
  empty for none) and `hub.talos.versionsConfigMap` (a list in a
  ConfigMap, for a hub with no way to the factory).
- A hub on one machine with systemd: `docs/install.md` gains "One
  machine" (download and verify a release, a system user, the settings,
  the unit, TLS at a proxy in front, the agent link's port beside it, the
  first admin, backup and upgrade), and `deploy/systemd` holds the unit,
  sandboxed to its state directory with no capabilities, and the example
  settings. `make vm-test` runs that installation under systemd in a
  container.
- Correction: the notes of 0.2.0-alpha.4 listed this
  installation, but it was not in that release nor in 0.2.0-alpha.5; it
  is in this one.

### Fixed

- `minosctl intent format` and `minosctl intent rewrite` say the hub's
  own reason for a 503: a validation that took longer than the hub allows
  was reported as a token the hub could not check.

### Upgrade notes

- A cluster switched to the manage mode by an earlier minosctl lacks the
  manage mode's ClusterRole, and its agent's Deployment does not name the
  agent's own pod: run `minosctl manage on` again with this release before
  asking it for any upgrade (every upgrade reads the nodes' Ready, not
  only one with a drain). Until then the agent does not say that it runs
  upgrade requests, and its log says why. Detach and `manage off` of
  this release's minosctl remove the ClusterRole; an earlier minosctl
  does not know it: its `manage off` leaves the agent's account able to
  patch Nodes and evict Pods, and its detach leaves the two objects.
  Delete them by hand (`kubectl delete clusterrolebinding,clusterrole
  -l app.kubernetes.io/managed-by=minosctl
  --field-selector metadata.name=minosd-agent-manage`); this
  release's attach refuses while the account holds those rights, and its
  `manage off` switches the agent to the observe image and then ends with
  an error that names the grant.
- An agent of an earlier release reads the intent with the earlier rules:
  it compares nothing against a text that holds a field they refused until
  it is updated.
- Viewers no longer read the text of an intent: grant operator to whoever
  needs it.
- These are no longer settings, and the manage mode no longer changes
  them: a registry's configuration (`machine.registries.config`, its auth
  and TLS), `machine.pods`, `machine.logging` (its destinations),
  `machine.kubelet.extraConfig` and `machine.kubelet.credentialProviderConfig`.
  An updated agent leaves them out of the Settings tab; the hub still takes
  them from an agent of an earlier release.

## 0.2.0-alpha.5

A pre-release in which the agent of a cluster in the manage mode can be
updated from the hub, and checks the update's signature itself: only a
release of this project's manage agent, newer than the one that runs, is
taken. The API gains the resource
`agent-updates`, the field `agentImage` of a cluster's attachment, the
event kind `agentUpdate` and the conflict `agentUpdateOpen` of an apply
request; no existing operation changes.

### Upgrade notes

- An agent of 0.2.0-alpha.4 or earlier in the manage mode takes no update
  from the hub: it holds no signature check, says no image, and its Role
  lacks the rule. Run `minosctl manage on` once with this release's manage
  image; it writes the Role with the new rule and the agent that checks
  signatures. Agents in the observe mode are updated by `minosctl attach`
  as before.
- The store gains two tables, `agent_images` (a cache, said again at every
  agent's session) and `agent_updates`.
- The hub reads the signature of its `agent-manage-image` from the image's
  registry at its start and, when that failed, when an update is asked
  for: an anonymous pull of the image's
  OCI referrers, or of the tag `sha256-<hex>` where the registry has no
  referrers API. A hub that cannot reach the registry, or a registry that
  serves no referrers or needs credentials, takes the signature as a file:
  `agent-manage-image-bundle-file`. Without either, agent updates are
  refused and everything else works as before.
- While an agent update of a cluster is open, an apply request of it is
  refused (409, `agentUpdateOpen`) and none is offered to the agent.

### Management

- `POST /clusters/{id}/agent-updates` asks the agent of a cluster in the
  manage mode to change the image of its own container to the hub's
  `agent-manage-image`; `GET` lists and reads them. States `requested`,
  `sent`, `done`, `refused` and `failed`, each with a reason from a closed
  list. The console's Attachment tab offers "Update agent" when the agent
  runs another image of the same repository, and shows the owner's command
  that puts the previous image back when an update failed because the
  agent did not come back and the cluster is disconnected
  ([ADR-0096](docs/adr/0096-agent-update.md)).
- The agent takes the update only when the image's signature, relayed by
  the hub and checked by the agent offline against a Sigstore trusted root
  built into it, shows a release of the manage agent made by this
  project's release workflow at a release tag, for exactly that digest, of
  a version higher than the agent's own. It changes only the image, by a
  server-side apply under the field manager `minosctl` at the version of
  the Deployment it read, after a dry run that must change nothing else
  and an Event naming both images; the ways back (`minosctl manage on`,
  `kubectl apply --server-side --field-manager=minosctl`) meet no conflict.
- The manage mode's Role `minosd-agent-manage` gains `get` and `patch` of
  the agent's own Deployment `minosd-agent`, by its name. The attach
  inventory says so.
- New dependencies: `github.com/sigstore/sigstore-go` v1.4.0 in the manage
  agent only, and `github.com/google/go-containerregistry` raised to
  v0.22.1 in the hub ([dependencies](docs/dependencies.md)).

## 0.2.0-alpha.4

A pre-release that names machines by their host names, says which etcd
members are healthy, and adds a bell and the running applies to the
console's top bar. It also documents installing the hub on one machine
under systemd. The API is still `v1alpha1`; it gains operations and no
existing one changes.

### Upgrade notes

- `helm upgrade` from 0.2.0-alpha.3 keeps the store and the link CA. The
  store gains two tables, `notifications` and `notification_read_marks`;
  the bell starts empty.
- A cluster whose agent is of an earlier release keeps showing its machines
  by address and its etcd members as "unknown" until its agent is updated
  (`minosctl attach` again, or `minosctl manage on` in the manage mode).
- An agent of this release sends host names in clear and etcd's member
  status only to a hub that says it takes them, decided when its session
  begins. After rolling the hub back to an earlier release, restart the
  agents' pods (`kubectl rollout restart deployment/minosd-agent -n
  minosd-system`) so that they report to it again.

### Observation

- Machines are named by their host names. The agent sends the host name of
  a member and of an etcd member in clear when it has the strict form of a
  DNS name (lower-case labels of letters, digits and inner `-`, at most 253
  characters, a last label that is not all digits) and as a digest
  otherwise; the hub refuses any other text there. `Machine.hostname` holds
  that name, or the machine's address when the agent sent a digest; the
  address stays first in `addresses`. The console shows the name with the
  addresses beside it
  ([ADR-0094](docs/adr/0094-member-host-names-in-clear.md)).
- The etcd members table says whether each member is healthy and which
  machine runs it. Each control plane's etcd reports its own member id, the
  number of its errors (never their text) and whether it knows a leader; a
  member whose etcd reports no error, knows a leader, and whose Talos
  service is running and healthy is shown healthy; otherwise not healthy,
  or unknown when it could not be told.

### API

- `GET /apply-requests` lists the apply requests of every cluster the
  caller may read, by the rule of the list of clusters, filtered by state
  ([ADR-0093](docs/adr/0093-fleet-apply-requests.md)).
- `GET /notifications` lists the newest notifications of the clusters the
  caller may read: an apply request ended (with its outcome), a cluster went
  disconnected or came back, an agent said goodbye. Each holds ids, a kind
  and an outcome, nothing from the cluster; the hub keeps the newest 100 of
  each cluster and 1,000 in all. `GET` and `PUT /notifications/read-mark`
  read and move the caller's read mark, which only moves forward and is
  held at the newest notification, with the count of what is newer. The
  event stream gains the kind `notification`
  ([ADR-0095](docs/adr/0095-notifications.md)).

### Console

- The top bar shows the applies that run in the fleet ("1 running · v8 on
  prod-us-gw"; several open as a list) and a bell with the count of unread
  notifications, their list, and Mark all read.
- Each row of a machine list has a menu (the ⋮ button, or Shift F10 and the
  context-menu key on the chosen row): open the machine, patch it, the
  cluster's Activity, copy its address, and copy a `talosctl -n <address>
  version` command that uses your own talosconfig.

### Install

- `docs/install.md` gains "One machine": download and verify a release, a
  system user, the settings file, a sandboxed systemd unit
  (`deploy/systemd/minosd.service`), TLS in front with the agent link passed
  through untouched, the first admin, backup and upgrade. `make vm-test`
  runs the documented install under systemd in a container.

### Fixed

- A cluster's overview said "0 of N members healthy" for etcd, in red, on
  every cluster. The row now counts the control planes whose etcd service
  Talos reports running and healthy, and says "unknown" when Talos did not
  answer.

## 0.2.0-alpha.3

A pre-release that makes the Helm chart the main way to install the hub:
the chart now takes your own PostgreSQL, and with it runs the hub's roles
as separate Deployments. The API is still `v1alpha1` and unchanged.

### Upgrade notes

None. `helm upgrade` from 0.2.0-alpha.2 keeps the SQLite store and the link
CA on the volume; the store gains the link CA certificate beside its
fingerprint, recorded at the first start of this version that serves the
agent link. A SQLite release stays on SQLite: moving its data into
PostgreSQL is not offered.

### Install

- The chart takes your own PostgreSQL: `store.type: postgres` with
  `store.postgres` (host, port, database, user, an existing Secret with the
  password and, by `userKey`, the user, `sslMode` with `verify-full` by
  default, the server's CA from a Secret or a ConfigMap key, other libpq
  parameters). No password is a value: the chart mounts only the chosen
  keys of the Secret as files and writes a connection string without a
  password into a ConfigMap. With it, the roles run as separate
  Deployments with more replicas of `api` and `worker`; `all` and `gateway`
  stay at one, and only a pod that serves the agent link gets the data
  volume. A changed password takes a `kubectl rollout restart`. Moving a
  SQLite store into PostgreSQL is not offered. `store.postgres.host` is
  one host name or address, and `params` refuses what the chart sets
  itself, `dbname`'s alias `database` included.
- The hub takes `--store-password-file` and `--store-user-file`
  (`MINOSD_STORE_PASSWORD_FILE`, `MINOSD_STORE_USER_FILE`) beside
  `--store-dsn-file`: the password and the user from files of their own,
  never through the text of the connection string. A password file next to
  a string that gives a password is refused.
- A process without the agent link (`--role=api`) takes the link CA
  certificate for attach links and `GET /link-ca` from the store at each
  use, checked against the recorded fingerprint, and needs no file of the
  gateway's volume; after the link CA is started over it serves the new
  one, and a file of the old one given to it is refused, not served. The
  chart gives such a pod `hub.link.publicAddress`, which every attach link
  names. A certificate file given to it must be the recorded CA's and one
  plain certificate, or it does not start: a bundle or text in that file
  used to pass the start and fail every read of the link CA with a 500.

## 0.2.0-alpha.2

A pre-release that fixes what installing alpha.1 from its chart showed, a
layout shift of the console, and updates the Talos client library. The API
is still `v1alpha1`; this release only adds to it.

### Upgrade notes

None. `helm upgrade` from 0.2.0-alpha.1 keeps the store and the link CA on
the volume; attached clusters reconnect on their own. Agents already in
clusters keep running the alpha.1 agent image, and the hub accepts them.
To move a cluster to the alpha.2 agent, detach it, remove it from the hub
and attach it again: a cluster whose agent was bound gets no new attach
link, so its record and the history the hub kept for it go
([limits](docs/limits.md)). (Corrected after the release: the notes at
the tag said "until they are attached again".)

### Attach

- `GET /link-ca` reads the hub's link CA certificate and its SHA-256
  fingerprint (never the key), for any person who can view something.
  `minosctl link-ca --out FILE` saves it and prints the fingerprint to
  compare with the hub's log: the file for `attach --apply --hub-ca-file`
  on a chart install, where the certificate was only on the hub's volume.
- `minosctl attach --link-file FILE` (mode 0600 or stricter) and
  `--link -` (standard input) take the one-time attach link without putting
  it in shell history or the process list; `--link URL` still works and
  says so.
- The chart's notes say that `minosctl attach --link` fetches from the
  hub's public address (and honours `HTTPS_PROXY`), and hint at the scope
  `groups` when the configured scopes lack it.

### Console

- A cluster's overview is drawn once all of its reads have answered, so
  nothing moves when the machines answer last.

### Dependencies

- Talos machinery v1.14.6 (the client library; `minosctl version` shows
  it), pgx v5.13.0, golang.org/x/crypto v0.59.0, oapi-codegen runtime
  v1.9.0. goose and gRPC stay where they were: see docs/dependencies.md.
  The release build and CI use actions/setup-go v7.1.0; the API's lint uses
  @redocly/cli 2.79.0.

## 0.2.0-alpha.1 (first public release)

The first public release of minosd, an alpha. It observes clusters by
default, and manages them where their owner switches the manage mode on in
the cluster. The manage mode is experimental: do not switch it on in
production yet ([limits](docs/limits.md#the-manage-mode-experimental)).
The API is `v1alpha1` and may change between pre-releases.

### Attach and detach

- `minosctl attach` adds the agent to a Talos cluster (Talos 1.13 from
  1.13.10, and 1.14) and `minosctl detach` removes it, also when the hub
  is gone. Both talk to the Kubernetes and Talos APIs themselves, print
  their plan and ask before they change anything; `--dry-run` only prints
  it.
- Attach records in which form each control plane held the Talos feature
  it switches on, in the cluster and in a file on the owner's machine;
  detach puts every machine back to exactly that.
- Everything attach adds is listed in one inventory, generated from the
  code ([attach](docs/attach.md)). Detach removes it, apart from the
  objects Talos itself creates for its feature, which the inventory names.
- The console attaches a cluster with a one-time link the hub serves once.

### Observation

- The agent dials out to the hub and sends whole snapshots: machines,
  Talos and Kubernetes versions, health, etcd, the kubelet, the control
  plane's static pods, and the Deployments and DaemonSets of
  `kube-system`.
- Secrets are removed in the cluster with Talos's own redaction; other
  values leave in clear only on a reviewed allow-list generated from the
  Talos machinery's types, and otherwise as keyed digests whose key stays
  in the cluster ([how minosd works](docs/concepts.md)).
- The hub checks every report and refuses one that holds key material. It
  keeps the history of changes of each cluster, and shows a silent agent as
  stale after two minutes and disconnected after three.
- The agent reports the fields of the configuration that the manage mode
  may change, with a value only where it is safe by type
  ([ADR-0084](docs/adr/0084-cluster-settings.md)).

### The owner's intent

- A cluster can have an intent: Talos patches that say what its machines
  should hold, with targeted layers for a role, for node labels or for one
  machine ([ADR-0057](docs/adr/0057-cluster-intent.md),
  [ADR-0076](docs/adr/0076-targeted-intent-layers.md)).
- The hub refuses key material and the places where secrets usually live,
  validates the text against each supported Talos line, keeps the newest
  100 versions, and lays a text out or rewrites it for Talos 1.14 on
  request (`minosctl intent format`, `minosctl intent rewrite`).
- The agent compares every machine with the intent and reports per path
  `matches`, `differs`, `absent` or `invalid`, never a value.

### The manage mode (experimental)

- The owner switches it on and off in the cluster, with `minosctl manage
  on` and `off` or with `manage.yaml`; the hub cannot. It runs a separate
  agent image; the observe image holds no code that applies a
  configuration ([the manage mode](docs/agent.md#the-manage-mode)).
- An apply request applies the current intent to every machine or to
  chosen ones, when the cluster's setting `apply` is `onRequest`. The agent
  builds each configuration from the one the machine holds, applies it in
  Talos's try mode behind health gates on every control plane, and keeps
  it only when they pass. Control planes go one at a time, workers in
  batches after the first.
- Each machine reports its steps as they happen; an apply can be called
  off. The revert of an apply makes a new version of the intent that takes
  it back ([ADR-0082](docs/adr/0082-revert-of-an-apply.md)).
- Nothing of a configuration, of the intent or of Talos's answers leaves
  the agent: reports, Events and logs carry addresses, paths, states and
  reasons from closed lists.

### Access

- Sign-in with OpenID Connect at your own identity provider; tested with
  Dex and Keycloak.
- Three roles, viewer, operator and admin, bound to people or groups for
  the whole fleet, for chosen clusters or for clusters by label. Who
  reaches a cluster, and through which grant, is an API read.
- Tokens issued by the hub, which never grant more than their creator
  holds; `minosctl login`, `whoami` and `token`. An append-only audit log.

### The hub and the console

- One static binary with the API, the console and the background jobs,
  and its own store: SQLite, or PostgreSQL with several API replicas. A
  Helm chart.
- The console is built into the binary and calls only the public API.
  Lists are searched, sorted and paged by the hub.
- Structured logs, Prometheus metrics, health endpoints and optional
  trace export over OTLP.

### Releases

- What a release holds and how to verify it is in
  [docs/release.md](docs/release.md).

### Upgrade notes

None: the first public release.
