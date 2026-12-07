# Limits

Every limit of minosd stated so far, in one place. Each line links to the
page or decision record that states it, which has the detail. A limit is
here because it is true, not because it is planned away: where a later
release is meant to lift one, the line says so.

minosd is in alpha. The first three sections are what this version leaves
out, what the experimental manage mode does not do, and what is not built
yet. The rest are limits of the design, which stay true once everything is
built.

## What this version does not do

- **The hub changes nothing in a cluster unless its owner switches the
  manage mode on**, in the cluster. In the default observe mode the hub
  delivers no configuration and the agent changes no machine
  ([the agent](agent.md#what-it-may-do)).
- **Kubernetes upgrades sync only what Talos renders.** The manage agent
  moves the components' and kubelets' images, then syncs the bootstrap
  manifests as `talosctl upgrade-k8s` does
  ([upgrades of Kubernetes](agent.md#upgrades-of-kubernetes)). A cluster
  whose inline or extra manifests hold another kind, or a namespaced
  object outside `kube-system` (a CNI installed that way, a Namespace), is
  refused before any machine changes: upgrade it with `talosctl
  upgrade-k8s`. Talos 1.12 and older are refused. A step from 1.37 to
  1.38 is refused until the library the agent uses knows it. Objects of
  APIs the version removes and flags it removes are checked on a minor
  step only. A component's image
  pinned by digest, or not set in the configuration, refuses the request,
  but kube-proxy's: a kube-proxy field that is not set is set to
  `registry.k8s.io/kube-proxy` at the target, as `talosctl upgrade-k8s`
  sets it, and left alone where the configuration disables kube-proxy.
  A control plane's change waits on its static pod; workloads are not
  read; the sync waits for what it changed to be ready. The sync deletes
  only what carries Talos's inventory annotation, which `talosctl
  upgrade-k8s` does not require: a stale object of the inventory without
  it is kept and ends the request `manifestsNotOwned`; delete it, or run
  `talosctl upgrade-k8s`, which deletes it. What a sync leaves (the
  annotation, the field manager `talos`, the inventory ConfigMap, a
  kube-proxy image set where it was unset) stays after detach.
- **A Kubernetes upgrade moves only to images whose signatures the agent
  checks, and checks the upstream registry, not what the machine pulls.**
  Every image a request sets, and the kube-proxy image of every control
  plane the manifests sync may read, must be of `registry.k8s.io` (the API
  server, controller manager, scheduler and kube-proxy) or
  `ghcr.io/siderolabs/kubelet`, signed by the Kubernetes release's or
  Sidero Labs' release identity; anything else is refused before any
  machine changes, with no override
  ([the images' signatures](agent.md#upgrades-of-kubernetes)). A cluster
  whose images come from a private repository or another registry's path
  is upgraded with `talosctl upgrade-k8s`, also when only one machine
  already at the version names such an image, or the kube-proxy image of
  a control plane the request leaves out does; a request that only syncs the manifests needs the
  registries too. Every takeover of a running
  request checks the images again, so a registry or its signatures away
  then ends a rollout that is half done (`machineFailed`); the word reaches the API
  (`refusedBecause`) only when the request ends refused. A signature binds
  a digest, not a version: an older signed image served upstream under
  the new tag passes, and the static pods' gates read only the image's
  name. The agent's pod must reach
  registry.k8s.io (and the Artifact Registry it sends signatures to) and
  ghcr.io. The agent checks the digest the tag names in the upstream
  registry; the machine pulls the tag itself, possibly through a registry
  mirror of its configuration, and nothing ties the two digests: the
  guard on the machine is Talos's own `ImageVerificationConfig`, off by
  default. The images the bootstrap manifests name (CoreDNS, flannel) are
  Talos's rendering and are not checked. The trusted root is the one built
  into the agent: a signature made with a key Sigstore adds after it is
  refused until the agent is updated. The kubelet's signature names no
  repository, so it binds the digest, not the name.
- **Upgrades through the manage mode only.** The manage mode applies
  only what Talos changes on a running machine without a reboot
  ([the manage mode](agent.md#the-manage-mode)). Talos upgrades, with their
  reboots, run only as upgrade requests, which the manage agent runs one
  machine at a time ([upgrade requests](agent.md#upgrade-requests)); its
  pod must reach the image factory's registry. A machine is upgraded only
  with a factory installer: from its own schematic, or, when it has no
  schematic and no extension on amd64, from the factory's empty schematic,
  or from a schematic of official extensions only that the request names
  and the owner acknowledges where it is not the machine's own; one with
  extensions and no schematic, or with neither on another architecture
  (unless a schematic is named), and one with secure boot, are refused.
  On amd64 an image you built yourself without extensions (an overlay,
  kernel arguments, your own kernel) cannot be told from a stock one
  ([which installer](agent.md#upgrade-requests)).
- **A node an upgrade request cordoned is uncordoned only when it is the
  same Kubernetes Node, by its UID.** A Node made again at the machine's
  address keeps its cordon (`nodeReplaced`), and so does a cordon the
  request cannot prove its own (`cordonKept`): one an agent of an earlier
  release made in a run this release takes over, or one whose answer an
  earlier session did not hear. Where the node is not read (a machine
  found at the version, the only node that takes pods) `cordonKept` may
  name a node that is not cordoned. Check it, and uncordon it with
  `kubectl uncordon` if it is
  ([upgrade requests](agent.md#upgrade-requests)). In a Kubernetes
  upgrade with the drain, a machine whose kubelet was tried and did not
  end done (`tryRolledBack`, `rolledBackEarly`, `rollbackUnconfirmed`,
  `rollbackNotSeen`) keeps its node cordoned
  too: the kubelet is not known to be healthy
  ([upgrades of Kubernetes](agent.md#upgrades-of-kubernetes)). Reports of an agent of
  an earlier release carry no number, and the hub takes them in the order
  they come, as that release did. A step-mode Kubernetes request taken
  over by a new agent session once every machine is done pauses before
  the manifests sync and shows it `pending`, though the earlier session
  may have begun it: the resume runs the sync again.
- **No early rollback of the API server on a single control plane.** The
  agent loses its Lease about 20 seconds after the cluster's only API
  server goes down, and a fenced agent changes nothing, so a crashing API
  server's change there is taken back by Talos at the end of its
  ten-minute window, as before
  ([upgrades of Kubernetes](agent.md#upgrades-of-kubernetes)).
- **An early rollback sees only a closed list of signals.** A Kubernetes
  upgrade's try is taken back before its window ends only when Talos
  shows the changed component crashing on the target image, an image that
  cannot be started, or the kubelet service failed. Anything else waits
  for the window, ten minutes on a control plane: a component that fails
  another way, and a static pod's status that Talos stopped refreshing,
  which happens while a single API server is down (the kubelet answers
  Talos only through it). A signal already present at the watch's first
  read counts only when it grows (a crash at its next restart; the
  kubelet's or an image signal never), so a try the agent adopts, or makes
  again after a takeover, may wait for Talos's window. On Talos 1.13 and 1.14.0 a refused apply of the
  configuration from before also ends Talos's own timer, and the machine
  keeps the failed change: it ends `rollbackUnconfirmed`; set the image
  field the request changed back to the image it ran before the request
  with `talosctl patch machineconfig`.
  That path is held by tests only, not tried on a stand
  ([upgrades of Kubernetes](agent.md#upgrades-of-kubernetes)).
- **The upgrade and apply gates ask each control plane's API server
  where it runs.** The agent asks `/readyz` at the address it names the
  machine by and the API server's port of the machine's configuration
  ([upgrade requests](agent.md#upgrade-requests)). Each of the causes
  below makes every control plane fail its gates (gate
  `apiServerNotReady` on an apply), and a new request stops before any
  machine changes:
  - an upgrade request, and an apply request with a control plane to
    change, end their first machine `notHealthyBefore`; an apply records
    the gate `apiServerNotReady` and the control plane that failed it in
    that machine's log, and skips the rest (`halted`);
  - an apply request with no control plane to change (only workers
    chosen, or the control planes already at the intent) skips every
    worker `controlPlanesUnhealthy`, and no machine records a gate;
  - a request already running stops at its next gate (an apply's try then
    goes back at the end of its window).

  The causes:
  - an egress policy or a host firewall that keeps the agent's pod from
    that port (the log says `timeout` for one that drops, `unreachable`
    or `refused` for one that rejects);
  - an API server bound, through its extra arguments (`bind-address`,
    `secure-port`), to another address or port;
  - a control plane whose Node does not carry the label
    `node-role.kubernetes.io/control-plane`, or whose InternalIP is not
    that address (`notControlPlaneNode`);
  - an API server certificate whose subject is not Talos's
    `CN=kube-apiserver, O=kube-master` (`notAPIServer`);
  - a cluster whose binding of `system:public-info-viewer` was removed:
    `/readyz` then answers `status 403` for ever.

  The address checked is the one the agent names the machine by; a
  virtual IP or another address among the machine's own is not checked.
  The other classes the log can say are `tls`, `status <code>`,
  `portUnread`, `canceled`, `address` and `unknown`. A manage agent
  updated from the hub on a cluster whose manage mode was switched on
  before the ClusterRole `minosd-agent-manage` existed cannot list Nodes:
  its gates fail `notControlPlaneNode` until `minosctl manage on` is run
  again.
- **No cluster creation and no SideroLink.** Both come later
  ([ADR-0009](adr/0009-first-release-observes.md),
  [ADR-0011](adr/0011-sidero-link.md)).
- **No Terraform provider.** The API is shaped so that one can be built
  on it later ([ADR-0005](adr/0005-api-first.md)).
- **No workload dashboard.** Kubernetes workloads are for Headlamp or k9s
  ([ADR-0008](adr/0008-web-interface.md),
  [ADR-0009](adr/0009-first-release-observes.md)).

## The manage mode (experimental)

The manage mode is new in this version and has not run on real fleets. Do
not switch it on in production yet.

- **Whoever controls the hub can change a cluster in the manage mode**,
  within the fields below, as with any management system: that is what the
  owner grants by switching it on. A compromised hub can then change the
  cluster's configuration, and through an upgrade request change a
  machine's Talos version and add official extensions (by naming a
  schematic of official extensions); it can add no kernel argument,
  configuration or overlay. On a machine whose own schematic the agent can
  read it cannot remove them either; on a machine without one (a
  stock-looking machine, amd64 or not, extensions without a schematic), an
  acknowledged override installs official extensions only and drops
  whatever else the image carried. Through an upgrade request of kind
  kubernetes it can move the control planes' static pods (API server,
  controller manager, scheduler), the kube-proxy field and every kubelet
  to another Kubernetes version, of the same or the next minor and never a
  lower one, restarting them and draining nodes, and apply the bootstrap
  manifests Talos renders. **For that sync the manage mode holds rights
  close to cluster-admin** (it may write ClusterRoles and their bindings
  with escalate and bind, and read and write Secrets, workloads and
  ConfigMaps in `kube-system`). That the
  agent uses them only to apply what Talos renders is held by its code
  (and by the signature check of any update), not by the cluster. A
  Kubernetes upgrade request names only the five upstream repositories
  and is refused unless each tag resolves upstream to a digest the
  Kubernetes release or Sidero Labs signed; what a machine then pulls is
  governed by the tag, by the registry mirrors of its configuration
  (which an apply request in the manage mode can change, as it can
  `machine.kubelet.image`) and by Talos's `ImageVerificationConfig`. The
  cluster's secrets still never leave it.
  `minosctl manage off`, or deleting the Roles and RoleBindings
  `minosd-agent-manage` (in `minosd-system` and in `kube-system`) and the
  ClusterRole and ClusterRoleBinding of that name and applying `agent.yaml`
  again, takes the grant
  back, also when the hub is gone. With these rights a compromised hub can
  also take attach's mark off those six objects or add others of its
  own; `minosctl manage off` and detach then leave them, because they
  delete only what carries the mark: after a compromise, delete the six
  by name and look for other bindings to the agent's ServiceAccount. A strict mode, in which the agent
  applies only what the owner signed with a key the hub never holds, is
  planned and not built ([the manage mode](agent.md#the-manage-mode)).
- **Whoever controls the hub can update the agent of a cluster in the
  manage mode**, to the hub's manage image, and the agent then runs that
  image with `os:admin`. The agent takes only an image whose signature it
  checks itself: this project's release of the manage agent, signed by its
  release workflow at a release tag, of a higher version than its own. A
  compromised hub can therefore not move the agent back or to code of its
  own; whoever can make the release workflow sign can. The `patch` right
  the manage mode's Role grants covers the whole Deployment `minosd-agent`;
  that only its image changes is held by the agent's code, not by the
  cluster ([the agent](agent.md#the-manage-mode)).
- **A hub of a release needs its registry (or a mirror) at its start.**
  It hands out the agent images of its own version only once it has
  resolved their tags and checked their signatures; until then it makes
  no attach link and offers no agent update, and says why. A hub with no
  way to the registry or a mirror is given both images as settings.
- **An agent update fails closed in several ways that need the owner.**
  The agent's built-in Sigstore root refuses a signature made with a key
  Sigstore adds later; a registry without OCI referrers needs the bundle
  as a file on the hub (`agent-manage-image-bundle-file`); a private
  registry needs that file too (the hub reads anonymously), and the chart
  has no value for that file yet, so a chart install needs a registry the
  hub can read; an agent you
  built yourself, without a release version, takes no update; an image
  last set by `kubectl apply` without `--server-side` or by an edit is not
  taken over. In each case `minosctl manage on` updates the agent. A new
  pod counts as started only after it has run for 30 seconds; an image
  that crashes later than that is taken as started, and the rollout goes
  on. If the new image does not start, the rollout stops and the old pod
  that did not make the change runs on and reports (the pod that made it
  gives the agent's Lease up for good and waits to be replaced); the
  update fails and the owner puts the previous image back. While the
  rollout stands stopped, one pod serves: the loss of its machine stops
  the agent until the owner acts.
- **The update is not tested end to end on a stand.** Its parts are: the
  check against the real signatures of the v0.2.0-alpha.4 images, the
  server-side apply against a Kubernetes API server (by hand, on a kind
  cluster), the hub's read against a registry in memory serving the real
  referrers. A stand cannot sign a release, so no test runs an update from
  one signed release to the next.
- **It was seen on stands of two virtual machines only.** `make
  stand-e2e-apply` switches the mode on, applies a node label that must be
  kept and a network change that cuts the worker off, which must roll
  back, and switches the mode off again. It runs by hand, not in CI.
  Clusters of more machines, batches of workers and the other fields were
  seen in tests only.
- **What it may change is a fixed list**, read from Talos v1.13.12 and
  v1.14.6: the fields Talos changes on a running machine without a
  reboot, with `cluster` narrowed to the extra arguments of the API
  server, the controller manager and the scheduler. It refuses the
  machine's CAs, the agent's own access, `machine.install`, any value Talos
  counts as a secret, the arguments Talos sets itself, and arguments that
  would cut the owner or the agent off. Of the documents other than the
  machine configuration, only the labels, annotations and taints of
  `KubeNodeConfig` and a CRI fragment of reviewed keys on Talos 1.14
  ([the manage mode](agent.md#the-manage-mode)).
- **It cannot take a CRI fragment back.** A removal of a fragment's content
  is refused and a revert leaves the document: remove it with `talosctl`.
  A fragment's name decides its place in containerd's merge (by name), so
  a fragment named to sort last wins over the same key set by hand. A
  fragment of the intent replaces a machine's fragment of the same name
  whole, whatever the machine's held, and a revert cannot bring that back;
  a fragment of another name is added beside it.
- **It cannot hold off the owner's own `talosctl`.** Talos has no
  optimistic concurrency: an apply replaces the whole configuration and
  the last one wins. A `talosctl apply-config` that lands inside the
  engine's window can be overwritten, or overwrite the engine's change
  ([the agent](agent.md#limits)).
- **The health gates see only what Talos and Kubernetes report within the
  try's window.** Harm that shows after the confirmation, and what a label
  or annotation does to workloads, are not seen
  ([the agent](agent.md#limits)).
- **A request the hub stops hearing of is failed at the hub, not in the
  cluster**: after ten minutes without a report the hub shows it
  `agentLost`, also when the rollout went on well
  ([the agent](agent.md#limits)).
- **The agent holds the machines' secrets in its memory** while it builds
  and applies a configuration: Talos has no partial apply, so the whole
  configuration goes from the agent to the machine, inside the cluster
  ([the agent](agent.md#limits)).
- **A revert does not undo an apply on the machines by itself.** It makes a
  new version of the intent: values the earlier version named come back,
  and a field only the reverted version set is removed only when it is a
  scalar and no machine held it before the apply; otherwise it is left and
  said so. The new version is applied like any other
  ([the revert of an apply](hub.md#the-revert-of-an-apply)).
- **An apply request does not survive a hand-over between the agent's
  pods.** When the pod that runs it stops in the middle (its machine
  rebooted, the pod deleted or evicted), the request ends `failed`; the
  pod that takes the Lease next does not take it over. Ask again. Upgrade
  requests are taken over.

## Not built yet

In this version:

- **The agent ran on a stand up to its first snapshot.** `make stand-e2e`
  runs the hub and the agent's own image on a cluster of two machines (one
  control plane, one worker) and sees the first snapshot in the API.
  `make stand-wipe` repeats it with the hub's store lost twice (seen on
  Talos 1.14), and `make stand-e2e-apply` adds the manage mode. A restart
  of the pod, a renewal of the certificate and a cluster of more machines
  were seen in tests only ([the agent](agent.md#limits),
  [attach](attach.md#how-this-is-checked)).
- **A rewrite for Talos 1.14 only proposes, and removes nothing from the
  machines.** It moves six fields to `KubeNodeConfig` in the text, and is
  refused where the agent is not connected, or its settings report does
  not show that no machine has the old fields in its own configuration
  (control planes first configured on 1.13 do) and that every control plane
  holds its role label in a `KubeNodeConfig` (one without it gets the label
  and the NoSchedule taint from Talos itself, which a rewrite would lose).
  The report cannot show a false boolean or an empty map or struct
  (`registerWithFQDN: false`, `skipNodeRegistration: false`, `nodeIP: {}`,
  `nodeLabels: {}`), nor `cluster.allowSchedulingOnControlPlanes`, all of
  which Talos refuses beside `KubeNodeConfig`; a lost role label Talos only
  warns of, and a lost taint it does not check
  ([format and rewrite](hub.md#format-and-rewrite-of-an-intents-text)).
- **CI runs the stand test on Talos 1.14 only**, in Docker, when started
  by hand. Talos 1.13, the upgrade from 1.13 to 1.14 and the lost store
  run by hand on virtual machines
  ([the stand test in CI](design/stand-ci.md#limits)). None of the stand
  tests is part of `make check`.
- **Full snapshots only.** No deltas and no heartbeats: the hub's view is
  as old as the agent's period, and a change that came and went between
  two reports is not seen ([the agent](agent.md#limits)).
- **What the hub shows of a snapshot is coarse.** A machine is named by
  its host name only when that has the strict form of a DNS name, and by
  its address otherwise, or when its agent is of an earlier release.
  Machines are not compared with each other: the comparison of the
  machines of a role was removed
  ([ADR-0051](adr/0051-no-comparison-of-machines-of-a-role.md)). The
  configuration is compared only with an intent the owner declared through
  the API, in the agent, and only paths and states leave the cluster
  ([ADR-0057](adr/0057-cluster-intent.md)). A change is
  recorded only for a machine that is in two views
  in a row. Gap markers (where the view jumped, and why) are recorded and
  not shown by the API ([ADR-0039](adr/0039-snapshot-commits.md)).
- **What you write in free-form fields of an intent is stored by the hub
  as written.** The hub refuses only the fields Talos redacts, the registry
  credential documents and a private key it recognises. Files,
  environments, manifests, arguments and a CRI fragment are kept in the
  hub's database and its kept versions as you wrote them, with whatever
  they hold; operators and admins of the cluster read them back, viewers do
  not ([ADR-0101](adr/0101-owner-text.md)).
- **A private key is recognised by its PEM header only**, or by one level of
  base64 of a PEM block. A key in another encoding is kept as your text:
  base64 of base64, a kubeconfig's `client-key-data`, ssh.com and PuTTY
  keys, a WireGuard `PrivateKey` line, hex, raw DER. So is a value of a
  field Talos redacts copied into a free-form field (the machine token
  written into a file, for instance): only the field itself is refused.
- **The names you write are read by viewers.** An intent's paths name the
  keys of its maps and its document names as you wrote them: environment
  variable names, label and annotation keys, header names, argument names,
  `kind/name` of a named document. Paths and their states are read by every
  viewer of the cluster; only the values are kept from them.
- **A `RegistryTLSConfig` is refused whole, also when it holds only a CA.**
  The same CA under `machine.registries.config` is kept. Write a
  registry's CA there on Talos 1.13, and set the document with `talosctl`
  on 1.14.
- **The manage mode applies what you write where the field is live, as
  written.** A credential in a registry mirror's URL, an extra argument with
  a secret-named key, a time server URL with user information are stored,
  compared and applied as you wrote them.
- **The manage mode does not apply the owner's free-form fields.** Files,
  environments, pods, a registry's configuration, log destinations, the
  kubelet's credential provider and extra configuration, manifests and the
  1.14 documents that hold them are stored and compared, and an apply that
  changes one is refused until each is tried on a stand. A CRI fragment is
  applied on Talos 1.14 only when every key it sets is on the reviewed list;
  any other fragment is stored and compared, not applied.
- **A cluster of more than 256 machines, or with more than 50000 fields of
  configuration over all its machines, is refused for its size.** The
  bounds keep the worst snapshot inside the memory the chart gives the hub
  ([ADR-0039](adr/0039-snapshot-commits.md)).
- **An agent whose lists know a configuration path that the hub's do not
  has its snapshots refused**: upgrade the hub first
  ([ADR-0039](adr/0039-snapshot-commits.md)).
- **Kubernetes itself is barely read.** Node conditions are not in the
  snapshot; of the cluster's own objects the agent reads only the Tables of `kube-system`'s
  Deployments and DaemonSets. The versions of the kubelet and of Kubernetes
  on a machine are the tags of the images the machine configuration names
  ([what the agent observes](design/agent-observe.md#limits),
  [the hub](hub.md#limits)).
- **The agent link has no limit of rate.** At most eight enrolments are
  at work at once (a request that has not sent its body is not counted and
  holds a connection for at most 15 seconds); beyond that nothing limits how often a source
  address tries to enrol, or how often an agent that holds a certificate
  says `Hello` or renews. Each granted `Hello` is a synced write
  ([ADR-0038](adr/0038-enrolment-and-sessions.md)).
- **A hand-over is remembered only by the hub process that took it.** A
  pod that gives up the agent's Lease hands its session over, and the hub
  answers every later call of that session `Fenced`, so a call of the old
  pod that comes late cannot keep the next pod out. A hub that starts
  again between the hand-over and such a call has forgotten the hand-over:
  the call is taken, and the next pod waits up to the session timeout of
  90 seconds ([the protocol](design/README-link-protocol.md)).
- **A report the old pod sends after its hand-over is not kept**, also
  when it is true: it is answered `Fenced`. The hub shows the apply or
  upgrade request as the last report it took left it. The next agent
  session takes an upgrade request over from there and reads the machines
  again; an apply request ends `agentLost`, also when its rollout went
  well ([the protocol](design/README-link-protocol.md)).
- **A join token replaces a cluster's agent when it is used.** Whoever
  holds a join token that still counts enrols as the agent of its cluster,
  and the agent before it is refused from then on. An enrolment revokes
  the cluster's other unused join tokens, so a token left lying cannot do
  that later; a token issued after the enrolment can, until it is used,
  revoked or ended (at most 24 hours)
  ([ADR-0038](adr/0038-enrolment-and-sessions.md)).
- **Enrolment and renewal are not in the audit log.** They are in the
  hub's log, with the cluster, the binding and the id of the join token.
- **The agent images are published by releases only.** `make
  agent-image-build` and `make agent-manage-image-build` build them into a
  local OCI layout and check them; a release publishes the same builds
  ([releases](release.md#what-a-release-publishes)). `make stand-check`
  still runs a pause image in the agent's place ([attach](attach.md#limits)).
- **`minosctl` has eight commands besides `version`: `attach`, `detach`,
  `manage`, `login`, `whoami`, `token`, `intent` and `link-ca`.** `attach`, `detach`
  and `manage` talk to the cluster's Kubernetes and Talos APIs themselves,
  with your kubeconfig and talosconfig, and not to the hub
  ([attach](attach.md), [the manage mode](agent.md#the-manage-mode));
  `login` signs you in to the hub, `whoami` asks it who a token is,
  `token` lists, creates and revokes tokens, `intent` formats or
  rewrites an intent's file through the hub, and `link-ca` saves the hub's
  link CA certificate for `attach --hub-ca-file`. Everything else on the hub's
  side (join tokens, users and role bindings, intents, apply requests, and
  the hub's side of detach, which forgets a cluster and deletes its join
  tokens) is a call of the hub's API or the console, with no `minosctl`
  command yet.
- **`minosctl login` needs a browser on the same computer.** The address it
  prints must be opened on the machine where it runs: its answer comes back
  to `127.0.0.1`. There is no device-code sign-in for a machine without a
  browser, and no `minosctl logout`: revoke the login token with
  `minosctl token revoke`, or let it end. A sign-in code is held in the
  memory of one hub process: with several replicas, the exchange must reach
  the process that showed the page, or it is refused. `minosctl` commands
  that need a credential do not work on Windows: `login` refuses to run,
  and a `--token-file` is refused because Windows reports every file as
  readable by others.
- **On a shared machine, the page's click is the only barrier.** Another
  user of the machine can start a sign-in of their own, send you its link
  and listen on its port: if you sign in and click **Continue**, they get a
  token that acts as you. Follow the link to `minosctl` only from a
  `minosctl login` you started yourself; the page names its port.
- **The API does not return the hub's CA certificate**, which `minosctl
  attach` needs as a file
  ([ADR-0026, attach with the owner's tools](adr/0026-attach-with-the-owners-tools.md)).
- **Refreshing a cluster does not work yet.** `POST
  /api/v1alpha1/clusters/{clusterId}/refresh` is in the contract, but the
  agent link has no call that asks an agent for a report: every refresh
  operation ends failed (503, or 409 when the cluster is not connected).
  The agent reports on its own period. Neither the console nor `minosctl`
  offers it.
- **Some API operations have no screen or command:** renaming and labelling
  a cluster (`replaceCluster`), refreshing it, reading operations
  (`listOperations`, `getOperation`) and creating a user.
- **The console does not create users.** A user is recorded at their
  first sign-in, or before it through the API (`POST
  /api/v1alpha1/users`); role bindings are made on the Access screen
  ([install](install.md#the-first-admin)).
- **A hub built with a plain `go build`** carries a page that says the
  interface is not built in, instead of the interface. Release binaries,
  the image and `make build` carry it, and their checks fail otherwise.
- **Unsigned while private.** Releases publish binaries, three images and
  the chart; until the repository is public none of them is signed or
  carries attestations, and the images' SBOMs are not attached
  ([releases](release.md#limits), [ADR-0089](adr/0089-published-images-and-chart.md)).
- **No published skew policy** ([ADR-0010](adr/0010-talos-versions-and-names.md)).
- **The safe Talos patch level is checked only where `minosctl` reads the
  nodes.** Given your cluster files, `minosctl attach` refuses a node below
  1.13.10. With `--talos-line` alone it does not see the nodes, and files
  applied by hand are not checked at all ([attach](attach.md)).

## What the hub sees of a cluster

- **Supported Talos lines: 1.13 (from 1.13.10) and 1.14.** Below 1.13.10 the
  feature the agent relies on is unsafe (GHSA-rjwj-368c-f82r). A line
  without an allow-list has its configuration sent as digests and withheld
  fields only ([ADR-0010](adr/0010-talos-versions-and-names.md),
  [what the agent observes](design/agent-observe.md#limits)).
- **A machine newer than the agent** may have a configuration the agent
  cannot decode. Then nothing of that configuration is sent; there is no
  fallback that reads the raw text
  ([what the agent observes](design/agent-observe.md#limits)).
- **For a free-form field the hub shows that machines differ, not how.**
  Look at the value in the cluster with `talosctl`
  ([ADR-0015](adr/0015-allow-list-and-digests.md)).
- **The hub cannot tell that a secret changed**, only that the field is set
  ([ADR-0025](adr/0025-agent-observation.md)).
- **Digests of two clusters cannot be compared**: each cluster has its own
  key ([ADR-0015](adr/0015-allow-list-and-digests.md)). Digests of two
  generations of one cluster's key cannot be compared either
  ([what the agent observes](design/agent-observe.md#the-digest-key)).
- **A CA's public certificate is not shown**: Talos keeps it in one value
  with its key, which is withheld
  ([ADR-0025](adr/0025-agent-observation.md)).
- **Host names are digests in the configuration.** The hub tells machines
  apart by address, and sees a digest where a registry's name or a kernel
  module's name of the legacy document would be
  ([ADR-0025](adr/0025-agent-observation.md)). The host name Talos reports
  of a member leaves in clear only in the strict form of a DNS name
  ([ADR-0094](adr/0094-member-host-names-in-clear.md)); out of that form
  the console names the machine by its address.
  The agent reads a machine at its node IP, the node's `InternalIP`; a
  kubelet given its own `node-ip` argument is not followed, and a machine
  whose node IP has not been read since the agent started is shown by its
  lowest address. That happens with a failure: when the node running the
  agent dies, the new agent starts with nothing kept and cannot read that
  very machine, so on a machine with several networks it shows under its
  lowest address, as a new machine without versions, until it answers.
  Two members at one address show as one machine with the problem
  `too-many`
  ([ADR-0068](adr/0068-machine-named-by-node-ip.md)).
- **A word outside a closed list** shows as a digest until the list is
  extended on review ([ADR-0025](adr/0025-agent-observation.md)).

## What leaves a cluster

- **The owner's text leaves where it has an allowed form**: a document's
  name, an image reference, an address, a machine's host name in the form
  of a DNS name. A secret written as an image tag
  leaves with the image reference
  ([what the agent observes](design/agent-observe.md#what-this-does-not-hide)).
- **A secret that Talos does not treat as one is a digest, not withheld**:
  for example the URL of a `SideroLinkConfig`, a registry mirror URL, a KMS
  endpoint. The digest key stays in the cluster, so a digest tells equal
  from different and nothing else
  ([what the agent observes](design/agent-observe.md#what-this-does-not-hide)).
- **The hub sees structure**: which paths are set, how long lists are, that
  a value changed, and which machines of one cluster have equal values
  ([what the agent observes](design/agent-observe.md#what-this-does-not-hide)).
- **The hub's check of a report is a net, not a rule.** A secret in clear
  at a path with another name, in a form that is not a key, passes it.
  What may leave is decided by the agent's allow-list
  ([ADR-0024](adr/0024-agent-reports-are-checked.md)).
- **The names and images of `kube-system`'s workloads leave in clear.**
  A secret written into the name of a Deployment or DaemonSet there, or
  into an image tag, leaves with it. Their pod templates and environment
  do not reach the agent: it asks only for the Table form without the
  objects, and refuses an answer that carries them
  ([ADR-0063](adr/0063-system-components.md)).
- **That bound is the agent's request, not the cluster's.** The Role lets
  the agent's ServiceAccount `list` the Deployments and DaemonSets of
  `kube-system`, and Kubernetes cannot limit a `list` to some fields:
  whoever holds that account's token can list them whole, the values of
  their environment included
  ([ADR-0063](adr/0063-system-components.md)).
- **How much of the components is shown**: at most 256 Deployments and 256
  DaemonSets of `kube-system` (more is said, and the first 256 are shown),
  at most 16 images of one workload or static pod sent, at most 8 distinct
  images of one component shown (more is said of that component)
  ([ADR-0063](adr/0063-system-components.md)).
- **System components outside `kube-system` are not shown**: a CNI or
  metrics-server installed in a namespace of its own is not in the list
  ([ADR-0063](adr/0063-system-components.md)).
- **A cluster attached with an earlier `minosctl` runs the agent image it
  was attached with**, which sends no components: the hub shows only etcd
  and the kubelet, from Talos's services, and the console says that the
  agent is older than the hub. Attaching again updates the image and adds
  the Role. An agent of this version on a cluster without the Role shows
  the control plane, etcd and the kubelet, and says that `kube-system` is
  not readable ([ADR-0063](adr/0063-system-components.md)).
- **`minosctl` of an earlier version (v0.1.0) does not know the Role in
  `kube-system`**: its detach leaves that Role and its RoleBinding and says
  Detached all the same. Detach with this version, or delete the two by hand
  ([detach by hand](attach.md#detach-by-hand)).
- **The marker test ends at the agent's snapshot.** That no planted marker
  reaches the bytes the link sends is to be shown where the link builds its
  messages ([what the agent observes](design/agent-observe.md#limits)).

## The agent's credential

- **The agent holds `os:admin`.** The cluster grants admin to the agent;
  what the agent does with it is held by its code, not by Talos's roles
  ([ADR-0012](adr/0012-agent-holds-os-admin.md)).
- **A leaked copy of the agent's Talos certificate is a compromise of the
  cluster.** The certificate itself works for up to six hours, from
  anywhere that reaches the nodes, also after detach, and Talos cannot
  revoke it. Within those hours `os:admin` can make credentials that
  outlive it: it reads the machine configuration with the cluster's CA
  keys, and Talos's Kubeconfig call hands it a Kubernetes client
  certificate in `system:masters`, valid for a year by default, which
  Kubernetes cannot revoke. After a leak, rotate the Talos and Kubernetes
  CAs (`talosctl rotate-ca`)
  ([ADR-0012](adr/0012-agent-holds-os-admin.md)).
- **Whoever can read Secrets in `minosd-system` can take that copy.** The
  certificate and its key are in the agent's pod and in the Secret
  `minosd-system/minosd-agent-talos-secrets`, which Talos creates and keeps
  for it ([attach](attach.md#what-stays-and-why)). Grant reading Secrets in
  that namespace as you would grant `os:admin`.
- **A pod of the agent that starts while the cluster's DNS is down cannot
  reach Talos until DNS is back.** The credential names Talos by the
  Service `talos.default`; the agent dials the API servers' addresses
  beside it only once it has read them from Talos, and keeps them in
  memory, so a pod that has not read them yet has no other way in. A
  control plane reached through an address that its API certificate does
  not name is refused by the agent's client, as the Service's name would
  be. With an egress policy of your own, the agent's pods must reach port
  50000 of the API servers' addresses as well as `talos.default`;
  otherwise they need the cluster's DNS as before
  ([the agent](agent.md#what-it-may-do),
  [ADR-0119](adr/0119-talos-without-cluster-dns.md)). The standby pod has
  learned the addresses before it takes over; what remains is both pods
  starting while DNS is down.

## Attach and detach

- **Detach leaves what Talos itself creates** for its feature: the
  CustomResourceDefinition `serviceaccounts.talos.dev` and its APIService,
  the Service `default/talos` with its EndpointSlices and IPAddress, and a
  key in the ConfigMap `kube-system/talos-bootstrap-manifests-inventory`.
  Nothing uses them once the feature is off
  ([ADR-0013](adr/0013-what-detach-leaves.md), [the inventory](attach.md)).
  `talosctl upgrade-k8s` run while the feature is off deletes the
  CustomResourceDefinition together with its key in Talos's record (seen
  on Talos 1.14.6 with Kubernetes 1.37.2), so Talos's record stays true,
  unlike after a deletion by hand.
- **Do not delete the CustomResourceDefinition `serviceaccounts.talos.dev`
  by hand.** Talos records that it created it and never creates it again
  while that record is there, so switching the feature on afterwards does
  not bring it back: the feature is then unusable, for attach and for
  anything else. `minosctl attach --apply` refuses such a cluster; the
  repair, which edits Talos's own ConfigMap, is on
  [the attach page](attach.md#what-stays-and-why)
  ([ADR-0026, attach with the owner's tools](adr/0026-attach-with-the-owners-tools.md)).
- **Attach rewrites the stored machine configuration**: comments are lost
  and empty lists may change. The configuration itself is the same; restore
  the comments by hand if you want them
  ([ADR-0013](adr/0013-what-detach-leaves.md)).
- **Deleting a cluster in the hub changes nothing in the cluster.** The hub
  forgets the cluster, deletes its join tokens and its record of the
  agent's binding; an agent that still holds a certificate is answered
  `unknown` by the hub from then on ([the hub](hub.md#the-agent-link)).
  The agent, its namespace and the Talos change stay until you run
  `minosctl detach` or detach by hand ([attach](attach.md)).
- **Attach by hand writes no record**, so `minosctl detach` then leaves the
  Talos configuration to you ([ADR-0030](adr/0030-attach-records-what-the-feature-was.md)).
- **Without the files `attach-record.yaml` detach changes no machine**: the
  record in the cluster can be edited there, so `minosctl detach` acts on
  it only where the files attach wrote on your machine say the same. Keep
  the file of every `attach --apply` and give them all
  ([ADR-0036](adr/0036-detach-needs-the-owners-record.md)).
- **An attach link is spent by whatever fetches it first**: a chat that
  previews the address, a proxy or a scanner burns it, and the owner gets
  the same 404 as for a link that never existed and makes another. Until it
  is used, the link is a secret in shell history and in the console's page.
  The attach from a link records nothing of the Talos feature, like any
  attach by hand ([ADR-0061](adr/0061-one-time-attach-link.md)).
- **With an attach link the hub writes what the owner's `kubectl`
  applies**, with the owner's rights in the cluster. A hub that works as it
  should serves the inventory and nothing else; a hub someone else controls
  could serve more. Save and read the manifest before applying it, or use
  `minosctl attach`, which renders it on the owner's machine
  ([ADR-0061](adr/0061-one-time-attach-link.md)).
- **A printed attach command stops working when the pin changes**: a new
  key of the certificate at the hub's public address (the hub's, or a
  proxy's) makes curl refuse the hub. Nothing is fetched; a new link carries
  the new pin ([the hub](hub.md#attach-links)).
- **A cluster whose agent is bound to the hub gets no attach link**, also
  after the agent said goodbye: the binding stays until the cluster is
  removed from the hub. Remove it, then attach again.
- **curl checks the pin of an attach link only with some TLS libraries**;
  elsewhere the owner fetches with the hub's certificate authority
  (`--cacert`) ([attach](attach.md#from-the-console-a-one-time-link)).
- **Fetches of attach links are limited per address as the hub sees it**
  (an IPv6 address by its /64): behind a proxy that does not keep the
  client's address, all fetches share one limit (five at once, then one
  every six seconds)
  ([the hub](hub.md#attach-links)).
- **Used and expired attach links stay in the store**, like join tokens,
  until their cluster is deleted.
- **Further limits of attach and detach** are on [the attach page](attach.md#limits).
- **The agent's two pods can end on one machine.** They are placed apart
  and on control planes first only as preferences, read when a pod is
  placed; after a reboot, a drain or a deleted pod both may run on one
  machine, and nothing spreads them again. That machine's loss stops both
  until Kubernetes makes new pods. `kubectl rollout restart` places them
  anew. No PodDisruptionBudget: the agent never holds a drain.

## The hub's data

- **History is lost with the hub's database.** The current state of every
  cluster is read again from the cluster; the changes recorded before are
  not. The same holds for users, role bindings, tokens, join tokens, the
  intents with their versions, apply requests and the audit log ([the hub](hub.md#limits),
  [ADR-0023](adr/0023-hub-process.md)).
- **The hub keeps the newest 10000 changes of a cluster** and deletes older
  ones ([the hub](hub.md#what-the-hub-takes-from-an-agent)).
- **The audit log grows without a limit**, and a filtered list of it that
  matches little reads far ([the hub](hub.md#limits)).
- **Nothing limits how many** tokens a person, join tokens a cluster or
  operations a fleet has; expired tokens and used or expired join tokens
  are not deleted ([the hub](hub.md#limits)).
- **Lists read their whole collection** from the store and are filtered,
  searched, sorted and paged in the hub. That fits fleets of some thousands
  of machines ([the hub](hub.md#limits)). A search ignores case by
  Unicode's simple folding only: `ß` does not find `ss`
  ([the hub](hub.md#search-in-lists)).
- **A committed write survives a power loss only as far as the storage
  keeps its word.** The hub syncs every commit before it answers
  ([the hub](hub.md#what-is-in-the-store)); a drive or a network volume
  that reports a sync it has not done can still lose the last commits. A
  test reads the setting back from every kind of connection; the test that
  cuts the power under the store, dropping what was not synced, is not
  written yet.
- **No backup or restore command.** The store is one SQLite file; how to
  copy it is on [install](install.md#the-store-and-its-backup). A restore
  has not been tested by the project.
- **An import of a cluster's configuration takes only its settings**: the
  fields the manage mode may change, and of them only values safe by type.
  Free text, lists and every other field of a machine's configuration stay
  with the owner. An intent holds at most 100 layers, so a proposal holds
  at most 100: past it the layers of one machine are not proposed. The hub
  keeps what an import needs only within bounds: 4096 settings, 32,768
  settings set over all machines (128 a machine on 256 machines) and 1 MiB
  of values in clear; a cluster past any of them gets 409 `tooMany`, and
  the hub then keeps none of it
  ([the hub](hub.md#import-from-the-cluster)).
- **The key of the hub's link CA is a file outside the store**, so a
  backup of the store holds nothing of it. When that key is lost, every
  cluster is attached again; the clusters lose nothing
  ([the link's certificates](design/link-certificates.md#where-the-ca-key-is),
  [ADR-0035](adr/0035-link-ca.md)).

## Sign-in and access

- **Groups can be up to an hour old, or up to 12 hours.** A person who
  leaves a group at the provider keeps its access until their groups are
  read again: at their next request after `--groups-refresh` (1 hour by
  default) while the hub runs and the provider gives it a refresh token.
  That can take longer, never past `--groups-max-age`: a provider slower
  than three seconds (the next request after its answer), one that cannot
  be reached (a pause of up to 15 minutes after each failure), one that
  answers a refresh without an ID token, or, with
  `--oidc-offline-access=false`, a refused refresh token (the hub stops
  refreshing for the person). Otherwise (after a restart of the hub, on
  another replica, with a provider that gives no refresh token) the groups
  are read at the next sign-in, and count at most `--groups-max-age`
  (12 hours by default) after they were last read. So do their tokens and their open sessions
  ([the hub](hub.md#limits), [ADR-0055](adr/0055-groups-read-again.md)).
- **A token for automation** whose owner has access only through a group
  stops working when the owner's groups have not been read for that time. Bind the
  role to the owner directly ([ADR-0022, permissions](adr/0022-permissions.md)).
- **A token for automation cannot create a token**: only a signed-in
  person can (a browser session, or the token of `minosctl login`), so a
  Terraform provider cannot manage tokens yet
  ([ADR-0022, permissions](adr/0022-permissions.md)).
- **Nobody can disable or delete their own user, and the bootstrap admin's
  user cannot be disabled** (409). Removing or demoting the last fleet
  admin's role binding is allowed; setting the bootstrap admin and
  restarting is the way back ([install](install.md#the-way-back)).
- **A deleted user can come back** with the access of their groups if the
  provider still signs them in. To keep a person out, disable them
  ([the hub](hub.md#limits)).
- **An audit entry is written after its call.** If that write fails, the
  call may have taken effect; the caller is answered 500 and the failure is
  logged and counted ([the hub](hub.md#limits)).
- **Some calls are not in the audit log.** A call without an accepted
  credential (401), and a refused or failed call of a person or a token
  that is granted nothing, are only in the hub's log and its counters. A
  token is granted nothing when its creator no longer holds anything it
  covers, for example after leaving a group or after `--groups-max-age`
  has passed. Look for refused attempts in the hub's log ("credential
  refused", "call denied") and in `minosd_auth_refused_total` and
  `minosd_auth_denied_total` ([the hub](hub.md#what-it-tells-you)).
- **The audit log names the address of the connection**, which behind a
  proxy is the proxy's ([the hub](hub.md#limits)).
- **Sign-out reaches the provider only when its sign-out endpoint is on
  the issuer's host.** Otherwise the person is signed out of the hub only,
  and the page says so. From their published configuration, not tried:
  Entra ID v1 issuers and Amazon Cognito
  ([the hub](hub.md#sign-out), [ADR-0046](adr/0046-console-sign-in.md)).
- **A federated sign-out stops after the first hop.** A provider that
  sends the browser on to a third origin is stopped there by Chromium; the
  upstream provider's session may not end
  ([the hub](hub.md#sign-out)).
- **An issuer given as an IPv6 address**, and maybe an IPv4 one, gets a
  local sign-out in effect. Give the issuer a DNS name
  ([the hub](hub.md#sign-out)).
- **The console does not name the identity provider** before sign-in: the
  API does not say which it is ([the hub](hub.md#in-the-console)).

## Running the hub

- **PostgreSQL through the chart is not run on a stand yet.** The hub runs
  on PostgreSQL when `--store-dsn-file` names a connection string file, and
  the chart takes one by host and Secret; tested against PostgreSQL 18
  alone ([the hub](hub.md#postgresql), [install](install.md#postgresql)).
  Nothing moves a SQLite store into PostgreSQL.
- **On PostgreSQL, several replicas share the API and the jobs, not the
  agent link.** The link is served by one process, and the link port goes
  to that one only. All replicas run one version, with no rolling upgrade
  across a change of the schema; PgBouncer in transaction mode is not
  supported ([the hub](hub.md#several-replicas)).
- **Capacity was measured on one machine.** With 10 to 200 clusters the
  hub took about 225 to 310 snapshots a second on Linux; runs differ by
  about a third. The first limit is the queue of publications
  ([the hub](hub.md#capacity)).
- **Commits are not grouped.** Every write is committed and synced on its
  own ([the hub](hub.md#capacity)).
- **No high availability of the agent link.** With SQLite the hub runs as
  one process, and the chart refuses more than one pod; with PostgreSQL it
  refuses more than one replica of the link. A node drain or an
  upgrade stops the hub until the new pod is ready. With PostgreSQL the API
  can have several replicas, the link still one
  ([install](install.md#limits), [ADR-0016](adr/0016-roles-and-scaling-seams.md)).
- **The event stream is served by one process.** With the roles in separate
  processes, an event made in one is not sent to the streams of another
  ([the hub](hub.md#limits)).
- **The ops listener has no authentication** and listens on every
  interface by default. Keep `/metrics` off networks that are not yours
  ([the hub](hub.md#limits)).
- **Without a TLS certificate the hub speaks plain HTTP**, for a proxy in
  front that ends TLS. The browser accepts the session cookie only over
  TLS, and tokens must not cross a network in clear
  ([the hub](hub.md#limits)).
- **No rate limit** on the API; nothing limits how many event streams a
  caller holds open ([the hub](hub.md#limits)).
- **The trace exporter takes no credentials**; reach a collector that needs
  them through a local one ([the hub](hub.md#limits)).
- **The replicas' clocks must agree** to within a few seconds, for the lease
  of the background jobs ([the hub](hub.md#limits)).
- **The NetworkPolicy of the chart is not tested on a cluster**, and a
  network plugin that does not enforce NetworkPolicy, such as Flannel,
  ignores it ([install](install.md#limits)).
- **The image carries no licence files** of the modules linked into the
  binary yet ([install](install.md#limits)).

## Decided for later releases

These concern capabilities that are not built yet. They are
stated now because they shape the design.

- **While a cluster is being created through minosd**, whoever controls the
  hub at that moment can see that cluster's keys. They pass through the
  hub's memory and are not stored
  ([ADR-0004](adr/0004-secrets-of-created-clusters.md)).
- **A machine that carries the SideroLink setting and has no
  configuration** (fresh, or reset) can be configured only through minosd;
  without it, the machine is re-imaged
  ([ADR-0011](adr/0011-sidero-link.md)).
