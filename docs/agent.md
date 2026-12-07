# The agent

`minosd-agent` is the program that `minosctl attach` puts into a cluster. It
connects outward to the hub, reads the cluster's machines through the Talos
API and sends what it read as snapshots. This page says what it does, what
it does on each answer of the hub, and what it writes.

**Where it stands.** The command and its image are built. It was run
against the hub's own link listener in tests, with a Talos API and a
Kubernetes API that answer from memory. In a cluster it has run only in the stand tests
([how this is checked](attach.md#how-this-is-checked)): `make stand-e2e`
on two stands of two virtual machines each (one control plane, one
worker), one on Talos 1.13 and one on 1.14, from its enrolment to its
first snapshot, and `make stand-wipe` and `make stand-faults` on the 1.14
stand. CI runs `make stand-e2e` on Talos 1.14 in Docker when started by
hand ([the stand test in CI](design/stand-ci.md)). Each release
publishes both images ([releases](release.md#what-a-release-publishes)).

## What it may do

- **It observes, unless you switch it to the manage mode.** The image
  attach installs is built without the manage mode's engine: no call of it
  changes a machine. Only the package that reads the cluster can call the
  Talos API; a test holds that package to reads
  (`TestObserveMakesNoWriteCall`), a test of the command holds every other
  package of the binary to no Talos client at all
  (`TestTheAgentReachesTalosOnlyThroughObserve`), and a test reads the
  built binary's symbols for the engine (`TestTheObserveBinaryLinksNoWriteCall`;
  the Talos library's own `ApplyConfiguration` is linked, and never
  called). The manage mode is a second
  image; see [the manage mode](#the-manage-mode).
- **It compares the machines with the owner's intent**, when the cluster
  has one in the hub: once a period, after a snapshot the hub published, it
  reads the intent over its link, reads each machine's version and
  configuration through the Talos API, removes the secrets from the
  configuration at once with the Talos machinery's own redaction, and sends
  per machine a state for each field path the intent names (`matches`,
  `differs`, `absent`, `invalid`), never a value. Each machine is held to
  the intent's text and to the targeted layers that reach it (see
  [targeted layers](#targeted-layers)); each path names the layer whose
  value the machine is held to. The intent stays in its memory; nothing is
  written to the cluster or to a machine. The code of the
  comparison is held to a list of what it may import and call
  (`TestTheComparisonWritesNothing`), and the leak probe
  (`TestNoValueOfTheMachineLeavesInAReport`) searches the encoded reports
  for every value the redaction changes and for markers planted in the
  owner's own fields. A machine of a Talos line older than 1.13, or whose
  configuration this agent cannot load, gets no report and stays "not
  compared".
- **In Kubernetes it reads and updates three objects that attach created**,
  by their names, and nothing else: the Secret `minosd-agent-link` (its key
  and certificate for the hub), the Secret `minosd-agent-digest-key`, and
  the Lease `minosd-agent`. It also reads its own Deployment
  `minosd-agent`, by name, once, when it is told to end (below). In the
  observe mode it creates nothing, lists nothing, deletes nothing and
  records no Event, and its Roles allow no create; in the manage mode, under
  the Role `minosd-agent-manage` that `manage.yaml` adds, it creates one
  Event in `minosd-system` for each step of an apply on a machine and for
  each agent update, reads its own Deployment for its image at every
  session, and changes that image in an agent update (below), and nothing
  else. When one of
  the three is missing it says so and waits; applying `agent.yaml` again is
  the repair.
- **It says goodbye when it is removed.** Told to end (SIGTERM), the pod
  that reports reads its own Deployment. Gone, or being deleted, as at
  `minosctl detach`: it sends the hub one goodbye in its session, within
  two seconds, never again, and the hub shows the cluster as detached by
  its owner. Any other answer, Forbidden or an error included, sends
  nothing: a restart, a rollout or a drain says no goodbye. Detach never
  waits for it; a goodbye that is lost leaves the hub to show the cluster
  disconnected after its silence ([ADR-0047](adr/0047-agent-goodbye.md)).
  Two limits: a Deployment deleted with `--cascade=orphan` is gone while
  its pods run on, so a pod ended later says goodbye, and a pod made again
  for it (by a Deployment applied anew) says Hello and shows the cluster
  joined again; and of the agent's two pods, the one that is not
  reporting holds no session and says nothing, while the one that reports
  says goodbye for both; the other pod, told to end later, may take the
  Lease in between and say Hello, which shows the cluster connected again
  until its own goodbye or the silence.
- **It hands its session over when it gives up the Lease.** A pod that
  stops while its Deployment stays (a restart, a rollout, a drain), and a
  pod that lost the Lease to another or could not renew it, ends its
  session at the hub with one hand-over before it gives the Lease up,
  within two seconds, never again. It is not a goodbye: the hub shows the
  cluster as it was, and the next pod's Hello is granted at once instead
  of being refused as busy until the hub's session timeout of 90 seconds
  ([ADR-0112](adr/0112-the-session-goes-with-the-lease.md)). A hub of an
  earlier release does not know the call; the next pod then waits for the
  timeout, as before. A pod that stops dead (its machine lost power or
  hangs) hands nothing over: the next pod takes the Lease after 30 seconds
  and the session after the hub's 90.
- **It runs as two pods; one reports.** The Deployment runs two pods of
  the same image and identity. The one that holds the Lease reports; the
  other stands by, sends nothing, reads only the API servers' addresses
  from Talos, and takes the Lease when the first stops. Most often a pod
  the Deployment makes new takes it first: it asks at its start, the
  standby every 4 seconds. A rolling update starts a new pod before an old
  one goes; the Lease, not the strategy, keeps one agent at a time. No
  PodDisruptionBudget holds them: a drain evicts the agent's pods as it
  evicts any other.
  - **Where the pods run.** The scheduler is asked to put them on
    different machines and on control planes first (the Deployment
    tolerates a control plane's taint in both modes). Both are
    preferences, read only when a pod is placed: after a reboot, a drain or
    a deleted pod both may end on one machine, and nothing spreads them
    again later. The loss of that machine then stops both until Kubernetes
    makes new pods elsewhere. `kubectl rollout restart deployment/minosd-agent
    -n minosd-system` (with an explicit `--context`) places them anew.
  - **A stopped agent stays stopped.** An agent the hub answered `revoked`
    or `unknown` keeps the Lease, so the standby never takes over from it;
    and both pods hold the same identity, from the same Secret, so the
    standby would be answered the same. Both say in their log why.
  - **The standby already knows where Talos is.** It learned the API
    servers' addresses while it stood by, so it reaches Talos when the
    cluster's DNS is down. A pod that starts while DNS is down, and has
    not learned them yet, waits for DNS
    ([limits](limits.md#the-agents-credential)); that remains when both
    pods start during an outage.
  - **An apply request does not survive a hand-over.** A run of an apply
    request belongs to the pod that took it: when that pod stops in the
    middle (its machine rebooted, the pod deleted), the request ends
    `failed` and the next pod does not take it over; ask again. Upgrade
    requests are taken over by the next pod
    ([upgrade requests](#upgrade-requests)).
  - **Two holders of the same credentials.** Each pod holds the agent's
    credentials in its memory: the Talos certificate the cluster issues to
    it and the agent's key for the hub. The second pod is a second holder
    of them inside the cluster; nothing more leaves the cluster, and the
    standby sends nothing to the hub.
  - **A pod of an earlier template serves no more.** In the manage mode
    the pod that holds the Lease reads its own Deployment before it asks
    the hub for anything and every 30 seconds. Once the Deployment no
    longer runs the manage mode (`minosctl manage off`, or your own
    `kubectl apply` of `agent.yaml`), the pod takes no offer, ends a run
    of its own as at a stop, hands its session over and gives the Lease up
    for good, so that a pod of the Deployment's current template serves;
    it waits to be replaced. A Deployment it cannot read stops it asking
    the hub for anything until it can. The pod that made an agent update
    does the same once its report is sent.
- **It reads one list outside its namespace**: the Deployments and
  DaemonSets of `kube-system`, only as Tables without the objects, through
  the Role attach creates there. An agent of this version without that Role
  has the lists refused and the snapshot says so; the rest is reported. A
  cluster attached with an earlier `minosctl` runs the earlier agent image,
  which reads no components at all: the hub then shows only etcd and the
  kubelet, and says the agent is older than the hub
  ([ADR-0063](adr/0063-system-components.md)).
- **It reaches Talos without the cluster's DNS once it has learned
  where the API servers are.** The credential Talos mounts into the pod
  names the Talos API by the Service `talos.default`, which only the
  cluster's DNS resolves. Each pod of the agent, whether or not it holds
  the Lease, reads the API servers' addresses from Talos at its start and
  every three minutes (every 30 seconds while it knows none): the one
  resource `Endpoints.kubernetes.talos.dev` `kube-apiserver` in the
  namespace `controlplane`, which Talos fills from the
  `default/kubernetes` EndpointSlices the API servers keep, and from which
  it also takes the backends of `talos.default`. The members Talos lists
  are not read for this: each machine says itself there that it is a
  control plane. Every Talos client of the agent then dials
  `talos.default` and those addresses (at most 32) at port 50000, and
  spreads its calls over every one that answers, also while DNS works.
  The agent's client verifies each as it does the Service's name: the
  certificate must chain to the Talos CA in the credential and name the
  address dialled (Talos puts a machine's addresses into its API
  certificate). A read that fails or finds none keeps what was learned.
  The addresses stay in the pod's memory: nothing is written, the
  credential's Secret least of all (Talos rewrites it when its endpoints
  differ). This needs no new right and sends nothing new; the agent's
  reads stay reads. While the agent is stopped (revoked, unknown,
  certificate refused) its process reads nothing, these addresses
  included ([ADR-0119](adr/0119-talos-without-cluster-dns.md)). A pod that
  starts while the cluster's DNS is already down knows no address yet and
  waits for DNS, as before.
- **It reports etcd's own status** on each control plane: its version,
  its member id, how many errors it reports (a count, never their text)
  and whether it knows a leader. The hub shows a member healthy from these
  and the etcd service of the same machine
  ([ADR-0063](adr/0063-system-components.md)).
- **It reports the cluster's settings** to a hub that takes them, in the
  observe mode as in the manage mode (it is a read): per
  machine, each field the manage mode may change on the machine's Talos
  line that is set (a CRI fragment's content left out: it is free text), by its path, its kind by type, and its value only for
  the kinds safe by type (a boolean, a number, a word of a Talos type, a
  duration, an address or a prefix, a node label or taint); every other
  value as the keyed digest of the snapshot, a secret Talos redacts as
  withheld, and a map key in clear only when it has the form of a name.
  They are made from the configuration it reads for the snapshot, so it
  reads nothing new. A value or a key that looks like key material, and a
  value the hub's rule of its place would refuse, leaves as a digest. The
  leak test (`TestSettingsLetNoMarkerOut`) plants a marker in every place
  that takes a string and finds none outside such a key and a node label's
  or taint's value at its own place
  ([ADR-0084](adr/0084-cluster-settings.md)).
- **It listens on nothing**, and writes no file: the pod has no volume it
  can write.
- **What leaves the cluster** is the snapshot, in the form
  [what the agent observes](design/agent-observe.md) describes (each
  machine's host name in clear when it has the strict form of a DNS name,
  lower-case labels of letters, digits and inner `-`, at most 253
  characters, and as a digest otherwise:
  [ADR-0094](adr/0094-member-host-names-in-clear.md)), with the
  settings above, the
  agent's own version, the certificate request of its own key, and the
  join token: always to the
  pinned hub and nowhere else, and more than once (see "The join token"
  below). The Talos
  certificate, the machine configuration as the machine holds it, the
  digest key and the agent's own key never leave the pod.
- **The hub cannot command it.** An answer of the hub makes the agent send
  a snapshot, wait, or stop reporting. Nothing else. The hub's answer to a
  goodbye asks for nothing. In the manage mode, and only there, the hub
  offers apply requests and agent updates the owner asked for through the
  API, and the agent checks each before it acts (below).

## The manage mode

The agent changes machines only when you, the cluster's owner, switch it
to the manage mode, in the cluster. The hub cannot switch it: it has no
right to change anything in the cluster, and the agent takes no mode from
the hub.

**Two images.** `minosd-agent`, which attach installs, observes: it is
built without the apply engine: none of minosd's code that applies a
configuration is in it (`TestTheObserveBinaryLinksNoWriteCall` reads the
symbols of its build), and it refuses `--mode=manage`. It links the Talos
client library for its reads, and the Go linker keeps that library's
`ApplyConfiguration` in the binary although nothing of the agent calls it;
the tests that hold the agent's calls say so. Its Kubernetes
account may create nothing. `minosd-agent-manage` is the same command
built with the tag `manage`, which adds the engine; it builds the engine
only with `--mode=manage`.

**The switch** is one command, run by you with your kubeconfig, which
talks to the Kubernetes API itself (no `kubectl`):

```sh
minosctl manage on --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-manage-image REGISTRY/minosd-agent-manage@sha256:DIGEST
minosctl manage off --cluster-id ID --kubeconfig FILE --kube-context NAME \
  --agent-image REGISTRY/minosd-agent@sha256:DIGEST
```

- `on` applies the Role and then the RoleBinding `minosd-agent-manage`,
  which let the agent create Events in `minosd-system`, and get and patch
  its own Deployment `minosd-agent` by its name (the agent update, below),
  and nothing else. The rule covers the whole Deployment; the agent's code
  changes only its image,
  reads them back (each must hold what `manage.yaml` says and nothing
  else); then the ClusterRole and ClusterRoleBinding
  `minosd-agent-manage`, of no namespace, which let the agent list and
  patch Nodes, list Pods in every namespace and create evictions of Pods
  ([the drain of an upgrade](#the-drain-of-an-upgrade); the gates of
  applies and upgrades list Nodes for a control plane's role), and get, list,
  create, patch and delete ClusterRoles and ClusterRoleBindings, escalate
  and bind ClusterRoles, get, list, create and patch
  CustomResourceDefinitions, get the namespace `kube-system`, and list the
  objects of API versions a minor step removes; then the Role and
  RoleBinding `minosd-agent-manage` in `kube-system`, which let the agent
  get, create, patch and delete ConfigMaps, Secrets, ServiceAccounts,
  Services, Deployments and DaemonSets there, list ServiceAccounts,
  Services, Deployments, DaemonSets and ReplicaSets there, and update the
  ConfigMap `talos-bootstrap-manifests-inventory` alone (the sync of the
  bootstrap manifests, [ADR-0115](adr/0115-kubernetes-manifests-sync.md)).
  **These rights are close to cluster-admin**: an account that may write
  ClusterRoles and their bindings with escalate and bind can grant itself
  any right; the plan says so before the owner answers. It then asks the
  cluster that the agent's account still may not create Secrets or Leases
  in `minosd-system`.
  The three roles are applied and read back first, their bindings after, so
  that no binding names a role that holds more than `manage.yaml` says;
  when anything fails, the agent's Deployment included, what the run
  created is deleted again. Then the
  agent's Deployment with the manage image, `--mode=manage` and its own
  pod's name, namespace and UID from the Downward API, otherwise as
  `agent.yaml` writes it. Between the roles and the Deployment, for the
  seconds the switch takes, the observe agent's account holds the rights
  already; its code has no call that uses them.
- `off` deletes that RoleBinding and that Role, then that
  ClusterRoleBinding, the RoleBinding in `kube-system`, that ClusterRole
  and the Role in `kube-system`, by their names (only with
  attach's mark; one of their names without it stops the switch), waits
  until they are gone, applies the Deployment as `agent.yaml` writes it,
  with the observe image, waits for its rollout (below), then asks the
  cluster that the agent's account
  may now not patch Nodes, evict Pods or create ClusterRoleBindings: a grant of someone else's
  ends the switch with an error that says how to find it (the agent's
  Deployment is written for the observe mode by then). When a delete is refused, it stops before the
  Deployment: the agent stays in the manage mode, and running `off` again
  goes on.
- Each applies server-side under the field manager `minosctl` and takes
  the fields it writes from whoever wrote them before (`--force-conflicts`),
  then reads the Deployment back: its image and mode must be the ones asked.
- Each then waits, at most five minutes, for the rollout: until the
  Deployment controller has seen the change, every replica runs the new
  template and is available (a pod counts as available after it has run
  for 30 seconds), and no pod of an earlier template is left, not even
  one that is stopping. Only then does it say the switch is done. When the
  five minutes pass it fails, naming what is left (the pods of an earlier
  template by name, or how many pods run the new one) and the `kubectl`
  commands to look at the pods and to wait for the rest; the rights stay
  as the switch set them. A pod of the manage mode left after `off` holds
  none of its rights, and an agent of this release in it stops acting in
  the manage mode within about 30 seconds (above, "A pod of an earlier
  template serves no more").
- **Where the values come from.** The hub's address is read from the
  running Deployment (`--hub-url=`), and its `--cluster-id=` must be the one
  given: a kube context of another cluster is refused. The image is never
  guessed: it is pinned by digest, and one mode's digest cannot be told from
  the other's, so `on` needs `--agent-manage-image` and `off` needs
  `--agent-image`. The console shows both images the hub hands out.
- It prints its plan (per object `create`, `update` or `delete`, with kind,
  namespace and name) and asks `Apply these changes? [y/N]` before it
  changes anything; `--yes` skips the question, `--dry-run` only prints it.
  No Talos configuration is changed, and the hub has no part in it.

The same by hand, with `manage.yaml`, which `minosctl attach` writes when it
is given `--agent-manage-image` (attach never applies it):

```sh
kubectl --kubeconfig <kubeconfig> --context <context> \
  apply --server-side --field-manager=minosctl -f manage.yaml
```

The way back to the observe mode:

```sh
kubectl --kubeconfig <kubeconfig> --context <context> \
  -n minosd-system delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig <kubeconfig> --context <context> \
  -n kube-system delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig <kubeconfig> --context <context> \
  delete clusterrolebinding,clusterrole -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
kubectl --kubeconfig <kubeconfig> --context <context> \
  apply --server-side --field-manager=minosctl -f agent.yaml
```

All six objects (two Roles, two RoleBindings, the ClusterRole and the
ClusterRoleBinding) are listed in the attach inventory as "only in the manage mode",
and detach removes them by their names and attach's label, also when the
hub and the namespace are gone. A cluster attached
through a hub's one-time link has no `manage.yaml`: `minosctl manage`
needs none.

### The drain of an upgrade

An upgrade request that asks for a drain cordons and drains the node of
each machine before its reboot, and uncordons it after the machine's
checks. The manage build holds this code (`internal/agent/nodes`); the
observe build does not reach it (`TestTheObserveBuildNeverReachesTheNodes`),
and its calls of the Kubernetes API are a reviewed list
(`TestTheNodesUseTheListedKubernetesCalls`). What it does, on the
ClusterRole `minosd-agent-manage`:

- **The node** of a machine is the one Node whose `InternalIP` is the
  machine's address (the node IP Talos gives the kubelet). No such node,
  or two, refuses the step: the node is never guessed by its name.
- **Cordon** sets `spec.unschedulable` and nothing else, as `kubectl
  cordon` does, by a merge patch that carries the `resourceVersion` and
  the `uid` of the Node it decided on: a node someone else changed
  meanwhile is read again. A Node whose UID is not of the form Kubernetes
  gives is not cordoned (`cordonFailed`). No
  annotation is written; Talos's own cordon marks (`talos.dev/cordoned`,
  `talos.dev/client-cordoned`) are left to Talos. A node that was
  cordoned before the request is left cordoned after it, also when the
  machine fails.
- **Who cordoned, in the report.** The machine's step says it from the
  cordon to the machine's end: `cordoning` before the call (the answer
  not heard yet), then `cordonedByRun` or `cordonedBefore`. With
  `cordonedByRun` the step also carries the UID of the Node the request
  cordoned, which the hub keeps. A takeover by the next agent session
  uncordons a node only when the word is `cordonedByRun` and the step
  names the Node's UID; after `cordoning` it cannot tell, and leaves the
  node cordoned (`kubectl uncordon NODE` when it was yours to give back);
  the machine then says `cordonKept`, also when the node was not read (a
  machine found at the version, or the only node that takes pods), so
  that the next takeover keeps it too.
- **Only the Node it cordoned.** An uncordon, by the run, by the give-back
  when a machine ends before its reboot, or after a takeover, goes only to
  a Node of the UID the request cordoned. When the Node at the machine's
  address has another UID (it was deleted and made again, and someone
  cordoned the new one), its cordon stays and the machine says
  `nodeReplaced`; a new Node that is schedulable is left as it is, with
  nothing to say. A step that says `cordonedByRun` without a UID (written
  by an agent of an earlier release) keeps its cordon too, and the
  machine says `cordonKept`. Either word is on the machine when it ends
  done; a machine that ends before its reboot keeps its own reason, and
  the agent's log says that the cordon stays, with the command
  `kubectl uncordon NODE` to run once you have checked the node.
- **Drain** works as `kubectl drain --ignore-daemonsets
  --delete-emptydir-data` without `--force`: every pod of the node is
  evicted through the Eviction API (`policy/v1`), so every
  PodDisruptionBudget holds; a refused eviction is asked again every five
  seconds; no pod is ever deleted by the agent. It leaves DaemonSet pods,
  the mirror pods of static pods, and the agent's own pod, known by its
  namespace, name and UID from the Downward API (not by its labels) and
  found in the cluster before anything is evicted: on the agent's own
  machine the pod ends with the machine's reboot, and the next agent pod
  takes the request over. The pods it evicts are those of its first
  listing, by UID: a pod that lands on the node afterwards is not
  evicted, and a pod counts as gone only when a later listing no longer
  holds it. A pod that no controller would make again (no controller, and
  not finished) stops the drain before anything is evicted, as `kubectl
  drain` does without `--force`: delete it or run the request without a
  drain. A drain that has not ended within the request's drain timeout
  while a disruption budget refuses an eviction stops the request with
  `drainBlocked`; one that ended for another reason (the API did not
  answer, pods did not go) with `drainFailed`. Either way the machine is
  installed and not rebooted, and the node the request cordoned is
  uncordoned again when the run ends (it still runs its old version), as
  for any machine that ends before its reboot; the machine keeps its
  reason, and an uncordon that fails is said in the agent's log only, the
  node staying cordoned.
- **What the list of Pods reads.** Listing Pods returns whole pod objects,
  their environment values included, into the agent's memory; the agent
  uses their names, owners and phase, and nothing of them leaves it.
- **Uncordon** sets `spec.unschedulable` back to false, only on a node the
  request cordoned, of the UID it cordoned.
- **Limits.** The rule lets the agent patch every field of every Node; that
  it changes only `spec.unschedulable` of the machine it upgrades is held
  by its code, not by the cluster. `minosctl manage off` during a drain
  takes the right away: the drain fails, and the node stays cordoned until
  you uncordon it (`kubectl uncordon NODE`).

### Upgrade requests

The manage agent runs the Talos upgrade requests made through the API
([upgrade requests](hub.md#upgrade-requests)), one at a time, with the
engine of `internal/agent/upgrade` ([ADR-0104](adr/0104-upgrade-engine.md))
and the drain above. The observe image holds none of it
(`TestTheEngineIsOnlyInTheManageBuild`, `TestTheObserveBinaryLinksNoWriteCall`).

- **When it says that it runs them.** In every Hello, only when it runs
  the manage image with `--mode=manage`, its container is given its own
  pod's name, namespace and UID (the Deployment that `minosctl manage on`
  of this release writes), and the cluster answers, to one
  SelfSubjectAccessReview each, that its account may list and patch Nodes,
  list Pods and create `pods/eviction` in every namespace. Every account
  may ask the cluster this about itself; no right is added for it. When
  anything is missing it says nothing of upgrade requests, the hub refuses
  them with `agentCannotUpgrade`, and the agent's log says why, once,
  and again when the reason changes. A review the cluster refuses is a
  no; one that gets no answer (a timeout, a server error) is asked again,
  three times ten seconds apart, and then the Hello goes out without
  `upgrade_requests`; the next session asks again. At the start of a run
  the rights are asked once more the same way, and a run without them is
  refused before any machine changes (the request ends `refused`, or
  `machineFailed` when it took over a run that had changed a machine; the
  agent's log says `rightsMissing`). A Kubernetes request also needs the
  rights of the sync of the bootstrap manifests (above), asked at its
  start only, the same way, one review each: without them it is refused
  `rightsMissing` before any machine changes, while Talos requests still
  run. An agent switched to the manage mode by an earlier release needs
  `minosctl manage on` again.
- **Why a request was refused.** A run refused before any machine
  changed (`pathRefused`, `signatureRefused`, `refused`) sends the one
  word that refused it, also when it was decided on no machine
  (`chosenMachineGone`, `rightsMissing`, `busy` and the rest of the
  refusals of the whole request); the hub shows it as the request's
  `refusedBecause`.
- **Numbered reports.** Each report of a request has a number of its own
  in the session, from 1, one higher for every report sent, a report sent
  again included; a request given again in the same session goes on with
  the numbers of the run before. The hub takes a report only when its
  number is higher than every one it took in that session, so that a late
  copy of an older report never moves a machine back. A takeover's
  session counts from 1 again.
- **A control plane's API server is asked, not read from Talos**
  ([ADR-0118](adr/0118-apiserver-gate-readyz.md)). Wherever a request
  reads the gates of a control plane (before a machine is begun, right
  before its reboot, after it, and in a Kubernetes upgrade before a change
  is kept; the gates of an apply request the same way), its API server
  passes only when it answers `200` to
  `GET /readyz`, asked then at the address the agent names the machine by
  and at the API server's port in the machine's configuration (`apiPort`
  of `KubeAPIServerConfig` on Talos 1.14,
  `cluster.controlPlane.localAPIServerPort` before, 6443 when neither is
  set). The request carries the agent's service account token
  (Kubernetes lets every signed-in account read `/readyz`; no right is
  added), so it goes only where both of these hold, checked before any
  byte of it is sent:
  - the machine's Node, the one whose InternalIP is that address, carries
    the label `node-role.kubernetes.io/control-plane`, which a kubelet
    cannot set on itself (a machine's own word that it is a control plane
    is not enough);
  - the server's certificate chains to the cluster CA the pod mounts,
    names the address, and has the subject Talos gives the API server's
    certificate, `CN=kube-apiserver, O=kube-master` (a kubelet's serving
    certificate, which some clusters sign with the same CA, does not).

  It never goes to the cluster's endpoint, a virtual IP or the
  `kubernetes` Service, which can answer from another machine's API
  server, never through a proxy, keeps no connection, and does not follow
  a redirect. Every other outcome fails the gate. Talos's status of the
  API server's static pod must still say Ready, but alone it passes
  nothing: Talos keeps the last status it read when it cannot read a new
  one, and it reads it through the kubelet, which asks the API server, so
  the status can stay Ready over an API server that is down. The agent's
  log says the class of an answer that is not ready when it changes, and
  when the API server answers ready again; never what the server sent.
  The classes: `refused` (nothing listens), `timeout` (no answer in time),
  `unreachable` (any other failure to connect, such as a host-unreachable
  or administratively prohibited ICMP message; a port-unreachable reject
  or a reset gives `refused`), `tls` (the certificate does not chain to
  the cluster CA or does not name the address, or the peer speaks no
  TLS),
  `notAPIServer` (a certificate of the cluster CA for the address whose
  subject is not the API server's), `notControlPlaneNode` (no Node with
  the control-plane role has the address as its InternalIP, or the Nodes
  could not be read), `status <code>` (any answer but 200), `portUnread`,
  `canceled`, `address` and `unknown`.
- **One run.** A request given in the reply of the agent's poll starts one
  run; the same request given again while it runs (an answer that was
  lost) is that run. Its own machine, the one its pod runs on, is the
  node address of its pod (`status.hostIP`), read once: a pod never moves.
  The pod that holds the Lease is not always on the same machine: when
  another pod takes the request over, its own machine goes last in its
  run, and a machine the earlier pod left in a step goes first.
- **Nothing changes before the hub follows.** Before each machine (and
  each batch of workers) the run waits until a report of it, made after
  that moment, was taken by the hub in the session the request was given
  in, without a stop. Every change is reported, and the last report is
  sent again every 15 seconds while nothing changes, also while the run is
  paused. A report the hub answers with a stop (a
  cancel through the API) ends the run after the machine it is on: up to
  its reboot the machine ends where it stands, installed and not
  rebooted, its node given back; from its reboot it runs to its end.
- **A reboot only after its report was taken.** Every machine is reported
  `rebooting`, and the Reboot call waits until the hub took that report;
  a stop and the fence below are read again right before each call. On
  the agent's own machine the pod ends with the reboot, and the next
  agent session takes the request over from `rebooting` (judged by the
  machine's boot time against the step's start). The manage Deployment
  tolerates a cordoned node (`node.kubernetes.io/unschedulable`,
  `NoSchedule`, as a DaemonSet pod does), so that the next pod can come
  back to that machine while the request still holds its node cordoned;
  the observe Deployment tolerates no cordon. With two pods the standby
  on another machine can take the request over meanwhile. The toleration
  lets the agent's pod land on any cordoned node, also one you are
  draining yourself: the drain of `kubectl drain` evicts it like any pod,
  and the scheduler may place its replacement there again.
- **The resume** of a pause comes in the reply of the agent's poll, which
  the agent sends every 30 seconds while it runs a request; a resume that
  comes before the run reaches its pause is kept for it. A paused report
  names the step that waits (its machine, and `machine`,
  `controlPlaneImages` or `kubelet`); the hub gives it back in the resume,
  and the agent takes a resume only for the step it waits before.
- **Steps.** The manage agent says in its Hello that it runs upgrade
  requests in steps. Where the run pauses is the hub's word, in the offer
  and in the answer to each report it takes; the agent reads it at each
  step's boundary. In step mode it pauses after every step that ended
  done, before the next, and takes workers one at a time. A step is a
  machine whole (Talos), a machine's kubelet with its drain and uncordon
  (Kubernetes), or, where a Kubernetes request moves every control plane's
  static pods before any kubelet, one control plane's static pods and
  kube-proxy field. The agent pauses only when no try of a configuration
  is pending, no node it cordoned is still cordoned (nor one whose cordon
  it could not give back, `nodeReplaced` or `cordonKept`, nor one found
  cordoned after a takeover from `cordoning`, whose origin it cannot tell)
  and no machine is
  in a step, a control plane between its static pods and its kubelet
  excepted; otherwise the next machine is skipped (`unexpected`) and the
  request ends. A pause asked while a step runs lets it end whole. Nothing
  in the agent ends a pause by time; a new session that takes a paused
  request over pauses again before its first step, after finishing one it
  finds under way. A session that takes over, in step mode, a Kubernetes
  request whose machines are all done pauses before the manifests sync
  and shows it `pending`, even when the session taken over had begun it;
  the resume runs it again from the start.
- **The fence.** A run changes no machine from 90 seconds after the last
  report the hub took was sent, until the hub takes another; at once when
  the session the request was given in is over, or this pod loses the
  agent's Lease or is told to end. What it was waiting for (the boot, the
  gates, an install begun) is cut there, and no call that changes a
  machine or a node begins after it. A fenced run reports no end. A fresh
  request fenced before the hub took any report of it changed nothing: it
  is dropped and run again when the hub gives it again, in the same
  session (should the hub have taken its first report and the answer been
  lost, the request ends `agentLost` after ten minutes). One cut by its
  silence after a report was taken, or a takeover, ends its session: the agent says Hello again, and the
  hub, once it heard nothing of the request for two minutes, gives it to
  that new session, which goes on from the last report the hub took and
  gives back the node the run cordoned. The same holds after a lost
  session, Lease or pod. Only when no later session takes the request
  over does it end `agentLost`, and a node the run cordoned stays
  cordoned. The reports and the fence's clock run on their own, never
  behind the agent's reads of the cluster. The 30 seconds between the two
  bounds are for the calls the fence cuts to end on the agent's side.
  A report taken and the fence's expiry are decided under one lock: the
  timer of a deadline a later report moved does nothing when it fires
  late, so a renewed run is never cut by an earlier deadline.
- **The only node that takes pods is not drained.** A machine whose node
  is the cluster's only one that is Ready and not cordoned (a one-node
  cluster) is neither cordoned nor drained, and reboots as in a request
  without a drain; its step says `notDrainedOnlyNode`. A drain there would
  leave the cluster's DNS and every workload Pending behind a cordon. A
  control plane's taint is not read: on a cluster of one tainted control
  plane and one worker, the worker is drained and its pods that do not
  tolerate the control plane stay Pending until it is back. The rule
  applies whenever every other node is cordoned or NotReady, and it skips
  the disruption budgets of the pods on that node, as a request without a
  drain does.
- **A hub inside the cluster it upgrades.** A drain evicts the hub like any
  pod. When the hub cannot start on another node (one replica, a volume
  bound to that node, every other node tainted for it), it stays Pending
  while its node is cordoned: the agent cannot report, its run is fenced,
  and no session takes the request over while the hub is down, so the node
  stays cordoned with the hub Pending until you uncordon it (`kubectl
  uncordon NODE`). Upgrade such a machine with a request without a drain,
  or give the hub a second replica that can run elsewhere.
- **Which installer.** Each machine is upgraded with the image factory's
  installer for its own platform and schematic,
  `factory.talos.dev/<platform>-installer/<schematic>:<version>`, resolved
  to a digest whose signature by the factory the agent checks. The
  schematic is the machine's own (`talosctl get imagefactoryschematics` on
  Talos 1.14, the `schematic` entry of `talosctl get extensions` on 1.13).
  An amd64 machine with no schematic and no system extension at all
  (installed from Talos's own installer or image, not from the factory)
  gets the installer of the factory's empty schematic,
  `376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba`, the
  one `talosctl upgrade` installs on metal when no `--image` is given; the
  agent's log says so for each such machine. The same machine on another
  architecture is refused (`stockOtherArch`): an image built with an
  overlay (a single-board computer) has neither a schematic nor an
  extension either. On amd64 any image you built yourself without
  extensions (with an overlay, extra kernel arguments or your own kernel)
  looks stock too and would get the plain installer. A machine with an
  overlay, its own kernel arguments or its own kernel is upgraded with
  talosctl and its own installer; name a schematic only for a machine
  without them. A machine with extensions and no schematic is refused
  before any machine changes (`extensionsNoSchematic`): its extensions
  cannot be named from the machine. This includes a 1.14 machine whose
  `talosctl get extensions` lists a `schematic` entry with an empty
  version and `talosctl get imagefactoryschematics` lists nothing. Make a
  schematic with the same extensions at the factory and upgrade it with
  talosctl (`talosctl upgrade --nodes NODE --image
  factory.talos.dev/<platform>-installer/<schematic>:<version>`), or, when
  the machine carries official extensions only, name that schematic in the
  request; from then on it carries its schematic.
  Machines with secure boot are refused.
- **A named schematic.** A request may name one schematic for every
  chosen machine (`schematic`). The agent reads it from the factory
  (`GET https://factory.talos.dev/schematics/<id>`, at most 64 KiB, within
  the registry's time bound), checks that the SHA-256 of the text is the
  id, as the factory computes it, and takes only a schematic of official
  system extensions: one with extra kernel arguments, META, an embedded
  machine configuration, an overlay, a bootloader, secure boot or disk
  image options, an owner, or any field the agent does not know, is
  refused before any machine changes (`schematicNotExtensionsOnly`). The
  installer comes from the factory and is verified the same way, for that
  schematic. Where it is not a machine's own (another schematic,
  extensions without one, a stock-looking machine that is not amd64,
  another factory), the machine's extensions change, and the agent
  refuses the run before any machine changes (`schematicNotAcknowledged`)
  unless the request acknowledges it (`schematicOverride`); a machine
  whose own cannot be read is refused whatever was acknowledged. A
  machine's own schematic of a public factory is read and checked the
  same way, once per schematic: one that holds anything but official
  extensions is never replaced, also with the acknowledgement
  (`ownSchematicNotExtensionsOnly`), so a named schematic cannot take an
  overlay or kernel arguments away. A machine with no readable schematic
  (a stock-looking machine, amd64 or not, extensions without one) that is
  acknowledged gets official extensions only: whatever else its image
  carried is dropped. A machine already at the target is passed over and
  keeps its schematic.
  The agent says in its Hello that it takes a named schematic
  (`upgrade_schematic`); the hub gives such a request to no other agent.
- **Limits.** An install that the fence cuts may go on inside Talos: the
  next session installs the same verified digest again, which Talos may
  refuse while the first one runs (the machine then fails, and the request
  with it); nothing reboots before a report says so. The agent's pod must
  reach the image factory's registry (`factory.talos.dev`) for the
  installer's digest and signature. A machine a stopped request left
  `installedNotRebooted` boots the new version at its next reboot, whoever
  reboots it: the installer made that slot the one to boot. `talosctl
  rollback --nodes NODE` sets the running slot back and reboots the machine
  now; `talosctl upgrade` takes it to the version you choose
  ([the attach inventory](attach.md) says it too).

**Updating the agent.** An agent in the observe mode is updated by
running `minosctl attach` again with the new image. An agent in the manage
mode can also be updated from the console or the API
([ADR-0096](adr/0096-agent-update.md)):
`POST /api/v1alpha1/clusters/{id}/agent-updates`, with no body, asks the
agent to change the image of its own container to the hub's manage
image: that of the hub's own release, which the hub resolved and whose
signature it checked, or `agent-manage-image` when it is set
([the hub](hub.md#the-agents-images)). The agent takes it only when the image is a release
of this project's manage agent, newer than the one it runs, which it checks
itself:

- **The signature.** The hub relays the image's signature, a Sigstore
  bundle that the release workflow made with cosign and attached to the
  image in the registry (the hub reads it there, or from
  `agent-manage-image-bundle-file`, [the hub](hub.md)). The agent verifies
  it offline, against a Sigstore trusted root built into it (the public
  Sigstore instance's `trusted_root.json`, in the source tree with its
  SHA-256); the hub cannot replace that root, and its check makes no
  network call. It takes the image only when all hold, and otherwise
  refuses with one word:
  - the bundle verifies, with a transparency log entry, an embedded
    certificate timestamp and a timestamp of a timestamping authority
    (`signatureMissing`, `signatureInvalid`);
  - it was made by GitHub Actions for this repository's release workflow at
    a release tag, `https://github.com/minosfleet/minosd/.github/workflows/release.yml@refs/tags/v…`
    (`signerNotRelease`);
  - it is an image signature, not an SBOM attestation (`notSignature`), of
    exactly the image's digest (`otherDigest`);
  - its signed `image` is `minosd-agent-manage`, not the observe agent's
    (`otherAgentImage`), and its signed `version` is the release tag
    (`versionNotSigned`);
  - that version is higher than the agent's own: no downgrade and no
    sideways move (`notNewer`). An agent built without a version in the
    form of a release takes no update (`ownVersionUnknown`); a build of
    your own versioned by `git describe` (`v0.2.0-alpha.4-7-g…`) is a
    pre-release in the order of semantic versions, and takes only a signed
    release that comes after it in that order.
- **What changes.** Only the image of its container. In the manage mode the
  agent reads the image of its own pod and says it in every Hello; the
  console offers "Update agent" only when that image is of the hub's
  repository with another digest. The agent changes its Deployment only
  when the Deployment names the image its own pod runs: one that names
  another, the offered image included, is a rollout under way or a change
  of yours, and is refused (`deploymentChanged`). It applies the change
  server-side under the field manager `minosctl`, as attach does, with the
  fields `minosctl` applied and only the image replaced, at the version of
  the Deployment it read: a Deployment you changed meanwhile is not
  overwritten (`deploymentChanged`), and an image you last set another way (`kubectl
  apply` without `--server-side`, `kubectl edit`) is not taken over
  (`ownedElsewhere`; run `minosctl manage on` again). It first asks the
  cluster for a dry run, which must change nothing but the image
  (`notOnlyImage`), and writes an Event naming both images and the signed
  version; without the Event nothing changes. The Event records the step
  begun: it stays when the API server then refuses the change. It refuses an image not
  pinned by digest, of another repository, or the one it runs. Because the
  image stays `minosctl`'s, the ways back below meet no conflict.
- **The right** is one rule of the manage mode's Role (`get` and `patch`
  of the Deployment `minosd-agent`, by its name). A cluster switched on by
  an older minosctl lacks it: the agent reads its image through its
  observe Role, and the cluster refuses the change at its dry run, before
  anything is written (`noRight`); where the observe Role of an older
  attach cannot read the Deployment either, the agent says no image and the
  hub refuses the update (`imageUnknown`). Either way, run `minosctl manage
  on` again to allow updates. `minosctl manage off` and detach remove the
  rule with the Role.
- **The trusted root ages.** A release signed with a Sigstore key added
  after your agent was built is refused (`signatureInvalid`): update the
  agent once with `minosctl manage on`; the new image carries a newer root.
- The update is done when the agent of a new pod comes back saying the new
  image's digest. The pod that made the change reports it, then serves no
  more: it ends its session, gives the agent's Lease up for good and waits
  to be replaced, so another pod takes the Lease. When the agent cannot
  tell whether the change was made (its answer lost and the Deployment
  still showing the old image, which a late write could still change), it
  reports nothing and does the same; its log says so. The Deployment's
  rolling update starts a pod of the new image before an old one goes, and
  counts it available only after it has run for 30 seconds. If the new
  image does not start, or ends within those 30 seconds, the rollout stops
  there and the old pods run on: the one that did not make the change
  takes the Lease and reports, the cluster stays connected, and the update
  fails after ten minutes (`notBack`); Talos and Kubernetes are untouched.
  Each pod says the image of its own pod, not the Deployment's, so a pod
  of the old image that takes the Lease during the rollout is not counted
  as the new one. minosd does not roll back: put the previous image back
  yourself, with the command the console shows when an update failed
  because no agent of the new image came back, whether the cluster is
  connected or not, as long as the agent says the image the update came
  from or no image (a report can be lost with the old pod),

  ```sh
  minosctl manage on --cluster-id ID --kubeconfig FILE --kube-context NAME \
    --agent-manage-image <the image the update came from>
  ```

  or `kubectl --kubeconfig FILE --context NAME -n minosd-system rollout
  undo deployment/minosd-agent`.
- One update of a cluster is open at a time; none while an apply request
  is open, no apply request while it is open, and none while the cluster's
  setting `apply` is `report`.

**Apply requests.** In the manage mode the agent says so in every Hello
to the hub, and asks every 30 seconds for an apply request of its cluster
when the hub's session says that it takes them
([ADR-0067](adr/0067-apply-requests.md)). The hub gives one only to an
agent that said the manage mode, and only for a cluster whose setting
`apply` is `onRequest`. The agent then reads the intent again and runs the
engine only when it is the version and the digest the request names;
otherwise it reports the request refused (`intentChanged`), and nothing is
applied. While the engine runs, the agent reports each machine's state and
reason as it changes, and at least every 15 seconds; then the end. Nothing
of a configuration, of the intent or of Talos's answers is in a report:
addresses, states and reasons from the engine's closed lists, and times.

**The hub's word** ([ADR-0086](adr/0086-apply-word.md)). When the hub's
session says so, the agent in the manage mode also keeps one call open at
the hub, which the hub answers within ten seconds, or at once when a
request of the cluster was made or canceled. That answer carries nothing
but a number: the agent then asks for the request, or reports the run it
has (whose answer carries the stop of a cancel), at once instead of at
its next poll. A request made in the console is taken within about a
second, and a cancel reaches the run as fast. The 30-second poll stays:
an older hub, a hub whose interface runs in another process, or a lost
answer cost only the wait for it. The agent asks again at most once a
second.

**The log of each machine** ([ADR-0080](adr/0080-apply-log-per-machine.md)).
With each machine the agent reports its own steps, in the order they
happened, each a word of a closed list with an outcome (`done`, `failed`,
`skipped`) and its time: `planned` (judged before any machine changed),
`checksBefore`, `readConfig`, `built`, `readAgain`, `sentTry` (with the
try's window in seconds), `settled` (with the wait), or instead
`nodeShows` (a change of node labels and annotations only: how long after
the try the machine's Node showed it), `checksAfter`,
`kept`, `rolledBack` (done when the machine was seen back on its earlier
configuration). A failed step may carry a reason of the engine's list; a
failed check carries the gate that did not pass (`machineUnreachable`,
`machineNotRunning`, `machineNotReady`, `kubeletNotReady`,
`kubeletUnhealthy`, `etcdUnhealthy`, `etcdMembersWrong`,
`etcdMemberUnhealthy`, `apiServerNotReady`, `staticPodNotRestarted`,
`kubernetesApiRefused`, `nodeNotShown`) and the address of the machine it read, which may
be another control plane. The `built` step names the intent's own paths
that the change touches (those the machine did not hold already), as the
comparison reports name them; never a value. A log holds at most 16 steps
(past it the newest replaces the last and the rest are counted), a step at
most 16 paths (the rest counted), and the paths of a run at most 128 KiB.
Talos's own messages and errors are never sent: they can quote values,
keys included. The agent does not log them either; read Talos's side on
the machine with `talosctl logs machined`. An agent of an earlier version
sends no log.

A request may be limited to chosen machines
([ADR-0074](adr/0074-apply-to-chosen-machines.md)). In the manage mode the
agent says in its Hello that it takes such a request, and the hub gives it
in a reply of its own, which an agent of an earlier version does not run.
The engine then changes only those machines, in its usual order and with
every gate; the gates still read every control plane of the cluster, also
those not chosen, and before the first chosen worker every control plane
passes them once more. Every other machine is reported `notChosen`:
nothing is sent to it, and its configuration is not read, except a control
plane's, which is read before each chosen machine's try for the controller
manager's node monitor (the wait below) and for nothing else. The engine names each
machine as the agent's snapshots name it, by its node IP (read at its
first address), so a chosen machine is the one the console shows. The
rollout is refused before anything is read for a change when a chosen
address names no member (`chosenMachineGone`), and when a member whose
node IP could not be read has one of the chosen addresses among its own
(`membersUnknown`): it cannot be told apart from a chosen machine.

The agent begins the next machine only once the hub took a report made
after the machine before it ended (for the first, after the offer);
otherwise it waits, and after two minutes without a report the hub took it
calls the run off, also while it has no session or identity. A refusal of
a report, for what it carries or for its form, calls the run off, and so
does the agent stopping (its certificate no longer counts, or its join
token was refused). The end of a machine reaches the hub also when its
Event could not be written. It calls the run off
at once when the hub's answer says so (the request was canceled or ended at
the hub, the intent changed, or the hub refused the report), when the hub's
answer is final for its certificate (the cluster deleted at the hub, the
binding revoked), when this pod loses the agent's Lease, and when the
process ends. Called off, nothing more is sent to any machine; a machine in
its try is not confirmed, and the engine reads it, with reads only, until
its window has taken the try back (`rolledBack`, reason `canceled`), at
most the window and 90 seconds; when a try's answer was lost as the run
was called off, the machine counts as rolled back only after it was seen
holding its old configuration for the whole of an apply's 30 seconds.

When the term ends (the Lease lost, the process told to end), the agent
waits at most five seconds for the run's end, so that its goodbye and the
release of its Lease are not held up by that watch: a pod being deleted
gets its default 30 seconds of grace, and the try's window acts without
the process. An end it saw is reported once while the session holds; an
end not reported, or a run still watched, is reported by the next term of
the same process. The hub refusing the report of an end three times drops
it, so that the agent can take the next request. One request runs at a
time; the agent asks for the next only after the hub took the end of the
one before, or dropped it. In the observe mode the agent says observe and
never asks.

<a id="targeted-layers"></a>
**Targeted layers.** An intent may hold, besides its text that reaches
every machine, layers for a role, for node labels or for one machine. The
agent says in every `Hello` that it takes them; a hub gives an intent that
has layers only to an agent that said so in the `Hello` of its current
session, and an agent of an earlier
version is given no such intent (its machines show "not compared") and no
apply request on one. For each machine the agent merges the parts that
reach it in the order they take effect: the text, then role layers, then
label layers, then the machine's own layer, each rank by position and id.

- A field named by several parts takes the last one's value; a list that
  Talos's merge appends to holds the elements of each part, in order, with
  no de-duplication (as Talos's own append); a field Talos replaces whole
  (`merge:"replace"`, such as `cluster.network.podSubnets` or
  `cluster.apiServer.auditPolicy`) takes the last part's value, and what an
  earlier part set under it is dropped when a later part names anything
  under it, as patches applied one after another would give. A path of one part that lies under a path
  of another (a `{}` in one, a key under it in another) is not merged: the
  machine is not compared, and a rollout that reaches it changes nothing.
- A role layer matches the type the machine's configuration says (in a
  rollout, the member's role as Talos lists it). A machine layer matches the
  machine the hub resolved it to, by the address the agent's snapshots name
  it by. A machine the hub cannot resolve now is compared without that
  layer, and the hub takes no apply request on the intent
  (`machineLayerUnresolved`) until the layer is replaced or deleted. With a
  machine layer, a rollout in which a member with several addresses could
  not be named by its node IP is refused (`membersUnknown`), also a rollout
  of every machine, and so is one in which a machine layer's address is
  empty or names no member the agent reads.
- A label layer matches the labels of the machine's Kubernetes node as
  Talos holds them (the `NodeStatus` resource of the machine's own node,
  read through the Talos API the agent already holds; no right in
  Kubernetes is added). They are read only when a layer selects by labels,
  before the comparison of the machine, and once for every machine at the
  start of a rollout: a layer never selects machines by labels the same
  rollout sets. A machine whose labels cannot be read is not compared, and
  a rollout that would reach it is refused before anything is changed
  (`labelsUnknown`). The labels stay in the agent's memory; the node's
  annotations, the other part of that resource, are not kept.
- A machine that neither the text nor a layer reaches is not compared, and
  in a rollout ends `noChange` with nothing read from it for a change and
  nothing sent to it.

**What the engine does when asked to apply the cluster's intent:**

- It judges every machine first, and changes none when any machine
  refuses (below) for any reason but "it meets the intent already".
- Then, one machine at a time, control planes first and workers after,
  each in the order of their host names, and named by its node IP as the
  agent's snapshots name it: before a control plane, every control
  plane passes the gates (also those changed before it). For the machine
  it reads the active configuration and the one the machine keeps, and
  refuses the machine as pending (a try of the owner's or of an earlier
  rollout) unless it keeps what it runs: the kept configuration is there and
  equal, or, when Talos has no kept configuration resource (after a boot,
  before any apply that keeps), the active resource is at version 1,
  where a boot leaves it. A try writes only the active configuration, so a
  missing kept one proves nothing; on two stands a boot left version 1, a
  try 2 and its rollback 3. So any try since the boot, also one that has
  rolled back already, refuses the machine until an apply that keeps or
  a boot: once the try is over, apply the machine's own configuration
  from your copy of it (`talosctl -n <machine> apply-config --mode
  no-reboot -f <its configuration>`), or reboot the machine. It patches the intent into the active configuration
  in memory with Talos's own patcher, reads the configuration again and
  gives up if it changed, and applies the result in Talos's **try** mode
  with a window of two and a half minutes (five for a change that restarts
  a control plane's static pod, below; both longer by as much as the
  settling time below grows). Talos then runs the new configuration
  without keeping it, and goes back to the old one when the window ends or
  the machine restarts.
- When Talos answers that another apply holds the machine, the engine
  waits (2, 4, 8 seconds) and starts again from reading the configuration:
  it never sends what it built before.
- **A change of node labels and annotations only.** When every leaf the
  machine's change sets or removes is a node label or annotation
  (`machine.nodeLabels` or `machine.nodeAnnotations` of the machine
  configuration, `labels` or `annotations` of the `KubeNodeConfig`
  document), Talos writes it to the machine's Node itself and restarts no
  kubelet, so there is no NotReady window to wait out. The engine then
  waits, after the try, until the machine's Node shows every value the
  change sets and none it removes (`nodeShows`), at most 30 seconds, read
  once a second through the Talos API: Talos's own `NodeStatus` resource,
  which Talos keeps from its watch of the Node, so the agent needs no
  right in Kubernetes. A Node that does not show it within 30 seconds fails
  the gates (`gatesFailed`, gate `nodeNotShown`), and the window takes the
  try back. Then the gates below, without the settling time; the try's
  window is the same. Any other leaf in the change, a taint among them,
  keeps the settling time: taints are not in `NodeStatus`, and the wait
  does not read the Node from Kubernetes (the agent lists Nodes only for
  a control plane's role, in the gates). So does a
  label whose value two documents of the change give differently.
  "The Node shows the change" is a comparison of states: each key the change
  sets has that value on the Node, each key it removes is absent; a value
  that was already there before the try counts as shown.
  - **The gates do not see what a label or annotation does to workloads.**
    They read Talos, the kubelet, the API servers' `/readyz` and the
    control planes' Node roles. A label that a DaemonSet's
    `nodeSelector` stops matching, an annotation a load balancer reads to
    leave the node out, a workload that moves: none of that fails a gate,
    with the wait for the Node or with the settling time. That is why
    workers go one at a time by default.
  - **A label Talos cannot write fails its wait and is rolled back.** Talos
    writes labels with the node's own credential: a `node-role` label
    Kubernetes forbids a node to set on itself (on a worker), a key another
    writer owns, or the removal of a label Talos sets by default never
    shows on the Node. Such a change now fails `nodeNotShown` and the window
    takes it back; before, it was confirmed although the Node never took
    it.
- Otherwise it waits 30 seconds past the time Kubernetes gives a node before it
  marks it not Ready (the controller manager's
  `node-monitor-grace-period`), and longer by as much as the controller
  manager's `node-monitor-period` exceeds 5 seconds: 80 seconds by default,
  past the 50 seconds of Kubernetes 1.35 to 1.37. Before each machine's try
  it reads both flags (also spelled with `_`) from every control plane's
  configuration (the `KubeControllerManagerConfig` document or
  `cluster.controllerManager.extraArgs`), and from the configuration it is
  about to send to a control plane, and waits past the longest values; a
  shorter value never shortens the wait. A control plane whose
  configuration cannot be read or does not load refuses the machine
  (`configUnreadable`), and so does a value above ten minutes
  (`gracePeriodTooLong`): nothing is sent to it. Then it reads
  the gates every 5 seconds until they pass three reads in a row: the
  machine answers; Talos says it is running and ready, which includes its
  Kubernetes node's Ready condition; the kubelet service is running and
  healthy. On a control plane also: etcd is running, lists every control
  plane as a member and none as a learner; every member, asked now for its
  own status, has no error, a leader and no alarm; the API server's pod is
  Ready, and the API server answers `200` to `GET /readyz`, asked then at
  the address the engine names the machine by and the port of its
  configuration, only once the machine's Node is read as a control
  plane's, as in [upgrade requests](#upgrade-requests)
  ([ADR-0118](adr/0118-apiserver-gate-readyz.md)): the pod's status alone
  passes nothing, and the log says the class of an answer that is not
  ready when it changes; and one request to the Kubernetes API as the
  agent's own account (it reads its own Lease) succeeds. A static pod the change restarts (the API server, the controller
  manager or the scheduler, for a change of its arguments) counts only once
  its status changed after the try.
- Before a worker is confirmed, the workers confirmed in the batch before
  it (one worker, when they go one at a time) pass the gates again, after
  this one's settling time or wait and its gates: harm that shows a minute
  after a confirmation stops the next worker, which its window then takes
  back (`rolledBack previousUnhealthy`). The machines of one batch share
  that reading: one made after a machine's own gates passed counts for it.
- When the gates pass with at least 30 seconds of the window left and the
  machine still runs what was tried, it applies the same configuration in
  the **no-reboot** mode, which keeps it, and reads back what runs and what
  is kept: both must equal what was sent, compared parsed. The margin and
  what runs are checked again before each further try of the
  confirmation. The machine is then `confirmed`.
- When they do not, it applies nothing more. Talos takes the try back at
  the end of the window; the engine reads the machine until 90 seconds
  after the window and calls it `rolledBack` once it holds its old
  configuration again. The rollout stops there: no machine after it is
  touched.
- **Batches.** A request may say how many workers go at once after the
  first worker (`workersAtOnce`: a number from 1 to 50, or a percentage of
  the chosen workers from 1 to 50, rounded up and never below one; a batch
  holds at most 50 machines; absent, one at a time). The first machine of
  the rollout goes alone, every control plane alone, the first worker alone;
  then the workers go in batches. The machines of a batch run at the same
  time, each on the path above with its own try, gates and log. Before each
  batch (and before the first worker), every control plane passes the gates
  once more, also when no control plane was chosen, and the agent waits
  until the hub took its report. A machine of a batch that ends otherwise
  than confirmed or already meeting the intent lets the rest of its batch
  end on their own paths, and no later batch begins (`skipped halted`). A
  cancel, a lost Lease or the hub's final answer lets the machines of the
  running batch end as a call-off ends one machine, and no later batch
  begins.
- It never asks for a reboot and never stages a change. One rollout runs
  at a time in a cluster, and one apply per machine.
- **Upgrade the hub before the agents.** An agent of this version reports
  the step `nodeShows` and the gate `nodeNotShown`; a hub of an earlier
  version refuses a report with a word it does not know.

**Every reason.** A refused machine was sent nothing:

| Reason | State | What it means |
|---|---|---|
| `lineNotManaged` | refused | the machine runs a Talos line other than 1.13 or 1.14 |
| `configUnreadable`, `configTooLarge` | refused | the configuration cannot be read by this agent's Talos machinery, or is larger than the agent reads |
| `redactionMarker` | refused | the machine's configuration or the result holds Talos's redaction text `REDACTED` anywhere, in text or inside a value of bytes: a configuration built from a redacted copy would write that text over the machine's keys, and Talos's validation does not catch it |
| `intentInvalid`, `notJudged` | refused | the intent is invalid on this machine, or cannot be judged by the comparison |
| `noChange` | refused | the machine meets the intent already: it is passed over, and the rollout goes on |
| `fieldNotLive` | refused | the result changes a field outside the fields the engine may change on a running machine (below) |
| `fieldDeniedByTalos` | refused | the result sets an extra argument that Talos itself refuses to render (below) |
| `fieldLocksOut` | refused | the result changes an argument that would cut the owner or the agent off, or break the cluster's identity (below) |
| `secretField` | refused | the result changes, adds or removes a value that Talos's redaction counts as a secret |
| `resultNotMatched` | refused | the comparison does not find every path of the intent met in the result |
| `tryPending` | refused | the machine may run a configuration it does not keep: the kept one differs, or Talos has none and something was applied since the boot, a try that has rolled back already included. Remedy: once the try is over, an apply of the machine's own configuration in no-reboot mode, or a reboot (above) |
| `notHealthyBefore` | refused | the machine, or for a control plane any control plane, does not pass the gates before anything is sent |
| `changedSincePatched` | refused | the configuration changed between the read the patch was made on and the read right before the apply |
| `eventNotWritten` | refused | the Event that records the step could not be written |
| `applyLocked` | refused | another apply still held the machine after three more tries |
| `talosRefused` | refused | Talos refused the try, and the machine was seen holding its old configuration for the 30 seconds after |
| `unreachable` | refused | the machine or its configuration could not be read |
| `unexpected` | refused, failed or skipped | the engine met something it does not know how to judge; nothing of it is printed |
| `gatesFailed`, `windowExpired`, `confirmFailed`, `answerLost`, `canceled` | rolledBack | the try was not kept, for that reason (`canceled`: the rollout was called off while the machine was under its try, and nothing more was sent), and the machine was seen holding its old configuration |
| `rollbackNotSeen`, `overwritten`, `readBackFailed`, `canceled` | failed | something was sent, and the engine cannot say that the machine holds either the confirmed configuration or the old one (`canceled`: a sleep of the engine failed without the rollout being called off) |
| `halted`, `controlPlanesUnhealthy`, `previousUnhealthy`, `canceled` | skipped | the rollout stopped before this machine: at a failure, at a control plane or the worker changed before that no longer passes the gates, or when the agent was told to end |
| none | notChosen | the request names other machines: this one was not read for a change, and nothing was sent to it |
| `labelsUnknown` | refused | a layer selects by node labels and this machine's could not be read before the rollout began; no machine was changed |
| `busy`, `membersUnknown`, `tooManyMachines`, `unreachable`, `chosenMachineGone` | the whole rollout | no configuration was read and nothing was sent (`chosenMachineGone`: a chosen machine is no member by that address) |

**What the manage mode gives the hub.** In the manage mode whoever
controls the hub can change this cluster's configuration, within the
fields below: that is what the owner grants by applying `manage.yaml`
(minosd's principle of attaching and detaching freely, revised on
2026-11-26). The cluster's secrets still never leave it. In the observe
mode the hub can change nothing. A strict mode, in which the agent applies
only what the owner signed with a key minosd never holds, is planned.

**The fields it may change on a running machine.** Talos 1.13 can change
these fields of the machine configuration without a reboot, and refuses
others in the try and no-reboot modes: `debug`, `cluster`,
`machine.ca`, `machine.acceptedCAs`, `machine.time`, `machine.certSANs`,
`machine.install`, `machine.network`, `machine.sysfs`, `machine.sysctls`,
`machine.logging`, `machine.controlPlane`, `machine.kubelet`,
`machine.kernel`, `machine.registries`, `machine.pods`,
`machine.seccompProfiles`, `machine.nodeAnnotations`, `machine.nodeLabels`,
`machine.nodeTaints` and the features `kubernetesTalosAPIAccess`,
`kubePrism`, `hostDNS`, `imageCache` and `nodeAddressSortAlgorithm`. The
engine takes that list for both lines with `cluster` narrowed to the extra
arguments of the API server, the controller manager and the scheduler
(`cluster.apiServer.extraArgs`, `cluster.controllerManager.extraArgs`,
`cluster.scheduler.extraArgs`); everything else under `cluster`, and
anything Talos adds there later, is refused. It also refuses the
certificate authorities of the machine (`machine.ca`,
`machine.acceptedCAs`), the agent's own access
(`machine.features.kubernetesTalosAPIAccess`) and `machine.install` (it
acts at an installation or upgrade only). On both lines it refuses the
fields of the owner's free text until each is tried on a stand:
`machine.files`, `machine.env`, `machine.pods`, a registry's configuration
(`machine.registries.config`; the mirrors stay), `machine.logging`,
`machine.kubelet.credentialProviderConfig`, `machine.kubelet.extraConfig`,
`machine.baseRuntimeSpecOverrides`, `cluster.inlineManifests`,
`cluster.extraManifests`, `cluster.extraManifestHeaders`, the
environments of the three control-plane components,
`cluster.apiServer.authorizationConfig` and `cluster.scheduler.config`.
The hub stores and compares them, and an apply that changes one is
refused as not live. On Talos 1.14 `machine.env` and `machine.files` were
also seen to act only at the next boot, though Talos says "applied without
a reboot". Of the documents other than the machine configuration, the
engine changes only the labels, annotations and taints of `KubeNodeConfig`
on 1.14, and the content of a `CRICustomizationConfig` on 1.14 when every
key it sets is on the reviewed list (the hub stores any fragment; the agent
checks the keys before it builds), which it may also add to a machine that has none; every other
document, on either line, is refused until it has been tried on a stand,
also a new one whose fields Talos's encoder leaves out. A change of the extra arguments of a control plane's component
restarts that component's static pod: its try lasts five minutes, its
gates start after 90 seconds, its margin is 60 seconds, and the pod counts
only once its status changed after the try.

**What Talos itself refuses** (`fieldDeniedByTalos`): the extra arguments
Talos will not render because it sets them itself; given one, Talos keeps
running the old static pod and the gates would pass on it. Of the API
server: `etcd-servers`, `client-ca-file`, `requestheader-client-ca-file`,
`proxy-client-cert-file`, `proxy-client-key-file`,
`encryption-provider-config`, `etcd-cafile`, `etcd-certfile`,
`etcd-keyfile`, `kubelet-client-certificate`, `kubelet-client-key`,
`service-account-key-file`, `service-account-signing-key-file`,
`tls-cert-file`, `tls-private-key-file`, `authorization-config`, and on
Talos 1.14 `tls-min-version` and `authentication-config`. Of the
controller manager: `cluster-signing-cert-file`, `cluster-signing-key-file`,
`authentication-kubeconfig`, `authorization-kubeconfig`, `root-ca-file`,
`service-account-private-key-file`. Of the scheduler: `kubeconfig`,
`authentication-kubeconfig`, `authorization-kubeconfig`, `config`. Of the
kubelet: `bootstrap-kubeconfig`, `kubeconfig`, `container-runtime`,
`container-runtime-endpoint`, `config`, `cert-dir`. Read from Talos
v1.13.12 and v1.14.5.

**What it refuses for the cluster's sake** (`fieldLocksOut`), whatever the
owner intends: arguments that would cut the owner or the agent off, or
break the cluster's identity. Of the API server: `service-account-issuer`,
`api-audiences`, `etcd-prefix`, `etcd-servers-overrides`,
`service-cluster-ip-range`, `bind-address`, `secure-port`,
`advertise-address`. Of the controller manager and the scheduler:
`bind-address`, `secure-port`. Changing them is `talosctl`'s.

**What it emits.** For each machine, an Event in `minosd-system` about
the Deployment `minosd-agent` when it tries a configuration and when the
machine's step ends: its reason is `Apply` and the state
(`ApplyConfirmed`, `ApplyRolledBack`, ...), its message the machine's
address, the state and the reason. A field selector compares whole
reasons, so read them by name:
`kubectl --context <context> -n minosd-system get events --sort-by=.lastTimestamp | grep minosd-agent`.
Log lines carry the same. Nothing of a
configuration, of Talos's dry run or of any answer Talos gives leaves the
engine: Talos 1.13's refusal quotes a difference with the secrets next to
the change, and the engine keeps only the class of an error. A test feeds
it machines with planted values and Talos answers that quote the machines'
secrets, walks every path of the engine that ends a machine or a rollout,
and searches the log, the Events and the report for them
(`TestNothingOfAConfigurationOrOfTalosLeavesTheEngine`).

### Upgrades of Kubernetes

An upgrade request of kind `kubernetes` is run by the same engine
(`internal/agent/upgrade/kube.go`, [ADR-0113](adr/0113-kubernetes-upgrade-engine.md)),
with the reports, the fence and the takeover above. It installs nothing and
reboots nothing: it moves the image fields of each machine's configuration,
as `talosctl upgrade-k8s` patches them, then syncs the bootstrap manifests
(kube-proxy's DaemonSet, CoreDNS, the network, their RBAC) as
`talosctl upgrade-k8s` ends ([ADR-0115](adr/0115-kubernetes-manifests-sync.md)). The manage
agent says `upgrade_kubernetes` in its Hello with `upgrade_requests`; the
observe image says neither and takes no offer of either kind.

- **Before any machine changes**, for the whole request: every member's
  Talos supports the target, by the Talos machinery's tables; the target
  is the same minor as the lowest version that any API server, controller
  manager, scheduler or kubelet of the cluster runs (Talos's
  `StaticPodStatus` and kubelet image), or the next; no chosen machine
  runs a newer one (`notNewer`); a control plane the request leaves out
  runs the target in every component (`controlPlanesFirst`), and each of
  its five fields (API server, controller manager, scheduler, kube-proxy,
  kubelet) already names the target: a field at another version, or a
  kube-proxy field not set on a configuration that does not disable
  kube-proxy, refuses `controlPlanesFirst`, a field pinned by digest
  `imagePinned`, another field not set `imageNotSet` (the sync that ends
  the request reads a control plane's rendering of kube-proxy, which only
  the image step of a control plane brings to the target); each field
  of each chosen machine names its image by a version tag, not a digest
  (`imagePinned`), and is set (`imageNotSet`; a kube-proxy field that is
  not set is set to `registry.k8s.io/kube-proxy` at the target, as
  `talosctl upgrade-k8s` sets it, unless the configuration disables
  kube-proxy, where it is left alone); the change of each field is built once on the
  machine's configuration (`imageNotBuilt`); and the machine keeps what it
  runs: no try or staged change pending (`tryPending`). Every member runs
  Talos 1.13 or later (`talosTooOld`); every control plane gives its
  manifests (`manifestsUnread`) and all render the same objects
  (`manifestsDiffer`: Talos API access, for one, is a document of each
  control plane's configuration, and one without it renders no
  `serviceaccounts.talos.dev`); what they render and the entries of
  Talos's inventory are of the kinds the sync applies, and what the sync
  would prune holds no CustomResourceDefinition (`manifestsOutsideSync`;
  below). On a minor
  step, the checks `talosctl upgrade-k8s` runs, through the same library:
  flags and admission plugins the version removes, on the control planes'
  static pods (`removedFlagsInUse`) and the kubelets
  (`removedKubeletFlagsInUse`), and objects of API versions it removes
  (`removedApisInUse`); a check that cannot be read refuses
  (`preCheckUnread`), and a step the library does not know is `pathRefused`.
- **The images' signatures**, last of the checks before any machine
  changes ([ADR-0116](adr/0116-kubernetes-image-signatures.md)). Every
  distinct image the plan names, a field already at the target included
  (at a takeover it may run under a try the session would keep; a
  kube-proxy field at the target is what the sync rolls out), and the
  kube-proxy image of every control plane the sync may read (one the
  request leaves out, one done before a takeover, every one of a request
  that only syncs), must be of
  its field's repository: `registry.k8s.io/kube-apiserver`,
  `registry.k8s.io/kube-controller-manager`,
  `registry.k8s.io/kube-scheduler`, `registry.k8s.io/kube-proxy`, and
  `ghcr.io/siderolabs/kubelet` (with or without `-fat` or `-slim`);
  another registry or repository, a mirror's included, refuses
  `imageRepositoryNotChecked` before anything is read. The agent resolves
  each image's tag to its digest in that registry (`imageNotFound` when
  the tag is not there) and checks the digest's keyless signature offline,
  against the Sigstore trusted root built into it: a signed certificate
  timestamp, a transparency log entry, and the certificate valid at a time
  the root vouches for. On registry.k8s.io it reads cosign's older
  `sha256-<digest>.sig` tag (not the referrers, which there hold
  attestations) and takes a layer signed by
  `krel-trust@k8s-releng-prod.iam.gserviceaccount.com` (issuer
  `https://accounts.google.com`) whose signed payload names exactly that
  digest and the image's repository; on ghcr.io it reads the Sigstore
  bundle under the `sha256-<digest>` tag and takes one signed by
  `releasemgr-svc@talos-production.iam.gserviceaccount.com`, an image
  signature of exactly that digest. No signature: `imageSignatureMissing`;
  none that verifies or reads: `imageSignatureInvalid`; signed by another
  identity: `imageSignerOther`; the right identity's signature of another
  image: `imageSignatureOtherImage`. These refuse the request
  `signatureRefused`; the others `refused`. A registry that does not
  answer is asked again every five seconds for up to a minute, each check
  bounded to 30 seconds, then refuses `imageRegistryUnreachable`; a
  call-off during the check ends it `canceled`. Every read is anonymous
  and every answer of a registry is cut at 128 KiB, whatever size it says.
  A field's change applies only an image this run's check passed, and the
  sync refuses a rendered kube-proxy image the check did not pass
  (`imageRepositoryNotChecked`). So a machine already at the target
  whose image is of another repository refuses the whole request, and a
  request that only syncs needs the registries too. Each takeover checks
  again, so a registry or its signatures away then ends a rollout that is
  half done `machineFailed`: a machine not begun is skipped (the one the
  word is on with the word, the others `halted`), a machine taken over in
  a step ends failed `halted`, the machines done stay done, and the word
  is not in `refusedBecause` (which carries it only when nothing had
  changed): it is the reason of the machine it is on when that machine
  was not begun, otherwise only in the agent's log. There is no override:
  the hub relays the request, and could send one. The log names the
  field, the machine and the word, never the image or anything of a
  signature. What the check proves is that the upstream tag names a
  digest the Kubernetes release or Sidero Labs signed; what a machine then pulls is the tag,
  through the registry mirrors of its configuration (which the manage
  mode's apply can change) and Talos's `ImageVerificationConfig`; a
  signature binds a digest, not a version, and the static pods' gates
  read only the image's name.
- **Per machine**, control planes one at a time and each whole, a first
  worker alone, workers in batches, the agent's own machine last: the
  target's images are pulled (`pullingImages`; a control plane's into the
  CRI's namespace, the kubelet's into Talos's); on a control plane the API
  server, then the controller manager, then the scheduler
  (`upgradingApiServer`, `upgradingControllerManager`,
  `upgradingScheduler`), each waited on until its static pod runs the
  target and is Ready; then the kube-proxy field (`settingKubeProxy`; it
  changes nothing in the cluster until the manifests are synced, at the
  request's end); then,
  after a check that every control plane's API server runs at least the
  target, its patch included (`apiServerBehind`), a cordon and a drain when the request
  asks for them, and the kubelet (`upgradingKubelet`), waited on until
  Talos runs it on the target healthy and the Node says the target and
  Ready with a heartbeat newer than the one read before the change. Every
  change also waits for the machine's and every control plane's gates and
  the Kubernetes API's answer, three reads in a row. A request on
  several control planes, or on a cluster whose agent runs on a control
  plane, first moves the static pods of every chosen control plane, so
  that no kubelet is newer than an API server at any step.
- **Each change** keeps the image's registry and repository (the checked
  ones above) and changes only its tag (a kubelet's `-fat` or `-slim`
  suffix kept), in the field
  the machine holds: the v1alpha1 field, or the Talos 1.14 `Kube*Config`
  document when the configuration has one (the machinery's own standard
  patches decide which). It is built by the apply engine's builder from the
  configuration the machine runs, which must change in that one field and
  nothing else; read again right before it is sent (`configChanged`);
  tried in Talos's try mode for ten minutes on a control plane, five on a
  worker's kubelet and 150 seconds for the kube-proxy field; and kept
  (no-reboot mode) only after its gates passed with a minute of the try
  left. A gate that does not pass leaves the try to Talos, which takes it
  back at its end: the machine ends `failed` with `tryRolledBack`, and the
  request `gateFailed`. A machine applying another configuration is tried
  again three times (`configLocked`); a try Talos refuses ends
  `applyRefused`; a lost answer whose outcome is not seen ends
  `rollbackNotSeen`. A read of a machine's configuration that fails is
  read again for up to a minute (a drain of a control plane can take the
  cluster's DNS away for seconds, and with it the agent's way to Talos
  when the agent has not yet learned the API servers' addresses)
  before the machine ends `configUnread`.
- **An early rollback.** While a try is pending, each read of its gates
  first reads Talos for a terminal signal of the changed component, from a
  closed list:
  - a static pod the try changed, whose container runs the target image,
    was restarted at least twice, last exited with a code that is not 0,
    and waits with the kubelet's reason `CrashLoopBackOff` or
    `RunContainerError`;
  - the same container waiting with `InvalidImageName` or
    `ErrImageNeverPull`;
  - Talos's kubelet service `Failed` on two reads in a row after the try
    changed the kubelet's image, counted only after the service was seen
    in another state since the try (on Talos 1.13 it can show `Failed`
    for a moment while it stops).

  A container's signal counts only when it is this try's: a read of this
  watch found the container without a signal, or its restart count grew
  since this watch's first read. A status left by an earlier try of the
  same change is not taken for this one's. So a signal already present at
  this watch's first read counts only when it grows: a crash at its next
  restart, the kubelet's or an image signal never; a try the agent adopts,
  or makes again after a takeover, may then wait for Talos's window. On a signal the agent reads that the machine still runs exactly what was
  tried, then applies the configuration it held from before the try in
  the no-reboot mode, as Talos's own timer would at the window's end, and
  reads it back: the machine ends `failed` with `rolledBackEarly` and the
  request `gateFailed`, as after any failed gate. Never Talos's rollback,
  which reboots into the other boot slot. If that apply is refused or its
  answer lost, or the machine is not read running the configuration from
  before afterwards, the agent reads it again: running that
  configuration, it is decided as below; otherwise the try's window is
  waited out, and the machine ends `tryRolledBack` when it is seen back
  during the wait, `rollbackUnconfirmed`, never done, when it is not.
  Whenever the machine is read running the configuration from before
  after the agent's apply, what it keeps decides: the configuration from
  before, `rolledBackEarly`; another, or none, `configChanged`; unreadable,
  `configUnread`. A fenced agent (its Lease or its session lost) applies
  nothing: on a single control plane the agent loses its Lease about 20
  seconds after the API server goes down, before a crash can be read, so
  the API server's change there waits for Talos's window, as before.
  The only times measured come from one stand trial: on a single control
  plane (the case not covered) a crashing API server's container showed
  the signal about 76 to 81 seconds after the try, and the old API server
  answered 20 to 50 seconds after the configuration from before was
  applied; a worker's kubelet given an image that could not be pulled
  showed `Failed` at 136 seconds and ran again 5 seconds after the apply.
  The controller manager, the scheduler and a cluster with several control
  planes were not tried on a stand. Nothing else is a signal:
  `ErrImagePull` and `ImagePullBackOff` (the images were pulled before the
  try), a `NotReady` pod, a read that fails, or a status that does not
  name the target image. Talos reads a static pod's status from the
  kubelet, which needs the API server to answer it: while a single API
  server is down that status can stop changing and still show the old pod
  Ready, so the try then waits for its window as before. The agent's log
  names which signal matched; nothing Talos says leaves the agent, and the
  report carries only the reason.
- **The Lease during a change.** A control plane's change can take the
  Kubernetes API away for minutes (a single API server restarts), and the
  agent may lose its Lease: the run is fenced, the pod hands its session
  over, and the try stays pending. A machine with a try pending is never
  taken as already at the version, whatever the last report said. The try
  is judged at its own field, whichever it is (the API server, the
  controller manager, the scheduler, the kube-proxy field or the
  kubelet): the session that takes the run over in the same pod finds the
  try it made and, while its window has a minute left and the machine
  keeps nothing but what it ran before the try, reads that field's gates
  and keeps it; the fields moved before it are only read. A session of
  another pod, which cannot know when the try was made, waits until Talos
  takes it back and makes the change again. It recognises the try only by
  the configuration the machine keeps: on a machine that keeps none since
  its boot (its first change after a reboot, for example right after a
  Talos upgrade) it refuses the machine (`tryPending`) at once, and the
  request is asked again. The same pod makes a change Talos took back
  again only when the machine keeps nothing but what it ran before the
  try. The hub gives a run to another session only after about two
  minutes without a report, so a kube-proxy try (a 150-second window) is
  waited out and made again rather than adopted. Any other configuration
  pending refuses the machine (`tryPending`).
- **Cordons.** With the drain, a machine's node is cordoned before its
  kubelet's change and uncordoned when the machine ends done. It is given
  back too when Talos did not take the try (`applyRefused`,
  `configLocked`). After a try Talos took back (`tryRolledBack`), one the
  agent took back early (`rolledBackEarly`, `rollbackUnconfirmed`), or one
  whose end is not seen (`rollbackNotSeen`), the node stays cordoned: the
  kubelet is not known to be healthy. The agent's log says so, with the
  command: `kubectl uncordon <node>` once you checked it.
- **The sync of the bootstrap manifests** is the last step, once every
  machine ended done or at the version (`internal/agent/msync`). The agent
  reads the manifests Talos renders on a control plane that runs the
  target in every component and whose rendered kube-proxy DaemonSet names
  the target (otherwise the next control plane; none: `proxyNotOnTarget` or
  `noControlPlaneOnTarget`) and is one the images' check passed
  (`imageRepositoryNotChecked`), and applies them as `talosctl upgrade-k8s`
  does, with Sidero Labs' go-kubernetes library: server-side apply under
  Talos's field manager `talos`, the inventory in the ConfigMap
  `kube-system/talos-bootstrap-manifests-inventory` (an object no inventory
  holds is adopted), ConfigMaps and Secrets first, a prune of what the
  inventory holds and Talos no longer renders; then it waits up to five
  minutes and 15 seconds for each member of the cluster for what it
  created or changed, but Secrets and ConfigMaps, to be ready
  (`manifestsNotApplied`, `manifestsNotReady`); the whole sync is bounded
  to ten minutes and 15 seconds a member. The library's wait for the CRDs
  and ClusterRoles it applies first does not heed that bound, nor the end
  of the agent's Lease: the sync can end up to five minutes later, reading
  those objects in that time and writing nothing. The report's `manifests` carries the step's state,
  the control plane and a word; in step mode the run pauses before it. A
  call-off before it begins skips it; once begun it runs to its end; a
  takeover runs it again. A sync that fails ends the request `failed`
  `manifestsSyncFailed` with every machine done: `talosctl upgrade-k8s --to
  <version>` finishes it. A request that stopped earlier syncs nothing.
  - The first sync brings everything Talos changed since the last one, not
    only the version: on a cluster whose Talos was upgraded without
    `upgrade-k8s`, a newer flannel image and the architecture affinity taken
    from kube-proxy and CoreDNS, which restarts their pods.
  - A field Talos sets that was changed by hand (CoreDNS's `replicas`) is
    taken back to Talos's value; a field Talos does not set is left alone.
  - The prune deletes what Talos no longer renders, never a
    CustomResourceDefinition and nothing outside the sync's kinds: the
    rendering of every control plane and the inventory are read again right
    before the apply, and a prune of a CRD (`serviceaccounts.talos.dev`,
    which Talos renders only where Talos API access is on), control planes
    that render different objects (`manifestsDiffer`) or an inventory entry
    of another kind or namespace refuse the sync before anything is applied;
    the delete itself refuses such an object too.
  - The delete also refuses an object of the inventory that carries no
    inventory annotation (`config.k8s.io/owning-inventory`): Talos lists
    objects that already exist without it, so whose it is cannot be told.
    It is kept, the agent's log names it (no name for a Secret), and the
    request ends `manifestsSyncFailed` with `manifestsNotOwned` after the
    rest was applied. `talosctl upgrade-k8s --to <version>` deletes it;
    to keep it, take its key out of the inventory ConfigMap first, or run
    `talosctl upgrade-k8s --to <version> --manifests-no-prune`.
- **The end.** A request that moved every machine and synced the manifests
  ends `done`: nothing is left for `talosctl upgrade-k8s --to <version>`,
  whose dry run shows no difference.
- **Nothing of a configuration leaves the agent**, as for an apply: the
  engine keeps the configurations it tried in memory only, and its log and
  reports carry the machine, the field and a word of the closed list. The
  image steps read no `Manifest` or `StaticPod` resource; the sync reads the
  `Manifest` and `StaticPod` resources and the `KubeletSpec`, through the
  library, and nothing else of Talos. What it reads holds the kubelet
  bootstrap token and whatever the owner's inline manifests hold: it stays
  in the agent's memory. The library's own logging and printing are
  silenced (the standard logger, klog, controller-runtime's logger, the API
  server's warnings); the agent's log says counts, kinds, namespaces and
  names, never a Secret's name, a value, a diff or the text of an error
  (`TestNothingOfASecretLeavesTheSync`). The agent asks Talos for no
  kubeconfig.

### Removals

A version made by the revert of an apply can hold removals: fields the
intent says a machine does not have
([ADR-0082](adr/0082-revert-of-an-apply.md)). The agent says in its Hello
that it takes them. It checks each one (a field of a document, never a
document whole, never inside a list, never where a secret lives) and refuses
the whole intent when one is not of that form. A removal is met where the machine's configuration lacks the field or the
delete changes nothing, and differs where it has it; where the field is a
map or a list the removal is invalid and nothing is built (a removal deletes
only a scalar). The
engine deletes a field only where it is there, with Talos's own patcher as
`$patch: delete` on that field, and holds the result to every gate above.
This is the one way the agent deletes a field; it never deletes a document.

## Arguments

`agent.yaml` passes the first four. The others are yours to add.

| Argument | Meaning |
|---|---|
| `--hub-url` | the address of the hub's agent link, `https://host[:port]` |
| `--hub-ca-file` | the certificate of the hub's link CA: the only authority the agent trusts for the hub |
| `--cluster-id` | the hub's identifier of this cluster |
| `--join-token-file` | the file with the join token. The agent takes its path; the value is read only to be sent to the pinned hub |
| `--snapshot-period` | how often the cluster is read and a snapshot sent: `60s` by default, from `10s` to `1h` |
| `--log-level` | `debug`, `info` (the default), `warn` or `error` |
| `--mode` | `observe` (the default: no call changes a machine) or `manage`, which only the manage image accepts; the observe image refuses to start with it ([the manage mode](#the-manage-mode)) |
| `--version` | print the version and exit |

The agent logs JSON lines to its standard output. The join token, the
agent's key, the digest key and the secrets of the machines'
configurations are in no line; tests hold that.

**Why 60 seconds.** A snapshot is the only report of the cluster's state
(the comparison and the settings follow it), so the
period is how old the hub's view of a cluster may be. The hub keeps a
cluster's session for the stream that holds it while it hears of it within
90 seconds; a period below that keeps the session with the agent that
reports. A pass reads every machine once: its version, status, services,
etcd members and configuration.

- **A pass reads the machines one after another**, and gives each up to
  30 seconds. A machine that accepts the call and does not answer costs
  the pass that long, so machines that are down delay it: ten of them by
  five minutes. A snapshot is then older than the period by the time it is
  sent.
- **A connection that goes silent** without a reset (a route lost, a NAT
  mapping dropped) is left within 30 seconds: when nothing has come from
  the hub for 20 seconds the agent sends an HTTP/2 PING, and when no
  answer comes within 10 more it closes the connection and dials anew at
  its next call. An idle connection carries one PING every 20 seconds
  until the hub closes it after two minutes without a call. A hub whose
  process answers but whose handlers hang is not caught by this: those
  calls end at their own 30-second deadline.
- **A period above 90 seconds** lets the hub's session run out between
  two passes. The agent's next snapshot is still taken in that session
  when nobody else asked for one meanwhile. When another stream did (a
  second pod, a second holder of the certificate), the agent is answered
  `Fenced`, says `Hello` again, waits out the other's session if it is
  live, and sends its snapshot then.
- **At most 256 machines of a cluster are read**, the most the hub takes
  of one view. A cluster with more is reported up to there, the snapshot
  says that there were more, and so does the agent's log.

## How it starts

1. **The Lease.** The agent takes the Lease `minosd-agent` and renews it
   every 4 seconds. A pod that does not hold it sends nothing and reads
   only the API servers' addresses from Talos (see
   [what it may do](#what-it-may-do)). A holder that could not renew for 20 seconds stops working;
   another pod takes the Lease after it saw it unchanged for 30 seconds.
   On an orderly end the agent gives the Lease up, after its work has
   ended. A Lease that someone else wrote with a longer duration and does
   not renew is taken after five minutes at most. The log tells apart a
   Lease another pod holds, a Lease that is missing, and an API server
   that cannot be asked or refuses, and says when a held Lease was lost.
2. **The identity.** It reads its key and certificate from the Secret
   `minosd-agent-link`.
   - The Secret is empty, or it holds the agent's own certificate past
     its dates (one of the pinned CA, for this cluster, for the key beside
     it): the agent enrols with the join token. Before it spends the token it asks the
     API server, as a dry run, whether the Secret can be written; the new
     key and certificate are in the Secret before they are used.
   - The Secret holds anything else (half an identity, a field the agent
     did not write, a certificate of another cluster or another CA,
     whatever its dates): the agent enrols over nothing, says so and tries
     again later.
   - Every time the agent takes the Lease it reads the Secret again:
     another pod may have renewed the certificate or enrolled anew.
3. **The session.** `Hello`, with a stream name made at random by this
   process and the agent's version (only in the form of a version: a build
   without one, such as a development build, says none), then a snapshot.

## What it does on each answer of the hub

| The hub's answer | The agent |
|---|---|
| a session | reads the cluster and sends a snapshot from its first chunk, each chunk after the answer to the one before; then one every period. A snapshot read before the session is not sent in it. When the session says the hub takes numbered snapshots, each read takes the next position of the stream, so that a late copy of an older snapshot cannot take the hub's view back; otherwise every snapshot stands at position 0 |
| a session that tells a position beyond everything the agent sent on its stream | logs an alert (someone else wrote on the stream with the agent's certificate), starts a new stream, sends a snapshot |
| `Busy` | waits, between a few seconds and 10, and says `Hello` again. Another stream holds the session: another pod, or this one before it started again, for up to 90 seconds |
| `ChunkAck` of the last chunk | the snapshot is published; the next pass is due a period after this one began |
| no answer, `unavailable`, `overload` | sends the same snapshot again from the chunk whose answer did not come, after a pause; after a period the cluster is read anew |
| `NeedSnapshot` for the order of the chunks | sends the same snapshot from its first chunk, once at once, then with pauses |
| `NeedSnapshot`, stale, with a position within what the agent sent | with numbered snapshots (only a hub that does not keep the rules answers so), reads the cluster again on the same stream: the read is numbered above everything sent. Otherwise starts a new stream with a snapshot: at position 0 it is never above the snapshot it sent |
| `NeedSnapshot`, stale, with a position beyond what the agent sent, or none | the alert above, a new stream, a snapshot |
| `Fenced` | closes its connections, pauses, says `Hello` again on the same stream, and reads the cluster anew in the new session |
| after a published snapshot, the cluster's intent | compares each machine of the snapshot with it and sends one report per machine; with no intent it compares nothing |
| "unimplemented" to a read of the intent (a hub of a version without it) | asks no more until its next session; the snapshots go on as before, and the hub shows the machines "not compared" |
| "the intent changed" to a report | sends no more reports in this period; the next period reads the intent again |
| `report` to a report | skips that machine's report and sends the next |
| `Fenced` to a read of the intent or a report | as to a chunk: closes its connections, pauses, says `Hello` again |
| `request` to a numbered snapshot, or a session that does not take numbered snapshots on a stream that was numbered (the hub went back to an older version) | starts a new stream, which numbers nothing until a session says it may |
| `report`, `size` (the hub does not take what the snapshot carries, or it is too large) | does not send it again; reads the cluster anew after a pause; the log says to compare the two versions |
| `revoked`, `unknown`, `certificate` | asks once more on a fresh connection; if the answer is the same, **stops reporting** (below) |
| a certificate that is not of the pinned CA for the hub's name, or not inside its dates by the node's clock | sends nothing to it, logs a hint, tries again with pauses. If the hub's CA was replaced: attach again, **then restart the agent's pod**; a running agent reads the CA once, at its start |
| the agent's certificate refused at the handshake | logs a hint, tries again with pauses. If it lasts: attach again, then restart the agent's pod |
| the join token refused | stops; waits for another token in the file |

Every failure is followed by a pause that doubles from 1 second to 5
minutes, with jitter. There is no answer the agent repeats without one.

**Renewal.** When a third of the certificate's life has passed (the
certificate lives seven days), the agent asks for a new one for a new key
and puts both into the Secret before it uses them. Before it asks, it
checks with a dry run that the Secret can be written, as before an
enrolment: a certificate that could not be kept is not asked for. A
renewal that fails does not stop the reporting: the agent goes on with the
certificate it has and asks again.

The hub dates a certificate by its own clock, and the agent reads the
third of its life by the node's clock. When a certificate the hub has just
signed is already due by the node's clock, the node's clock is ahead of
the hub's by days: the agent logs a warning that says to check the clock,
and asks for the next certificate after half of what is left of this one
by the node's clock. So the certificate is renewed before the node's clock
calls it ended, which would stop the agent; with the clock ahead by 120
hours that is one renewal a day, by 160 hours one in four hours. The wait
ends by the agent's own running time or by the node's clock, whichever
comes first. A clock ahead by the certificate's whole life (seven days)
or more makes each certificate ended on arrival: the agent stops, and
reports again after the clock is fixed and the cluster is attached again.

**A pod that is told to end during an enrolment** carries it to its end.
From the moment the request with the join token is sent, the call no
longer ends with the pod's work: it runs for the time of one call, 30
seconds at most, and what the hub answers is written to the Secret, in 20
seconds at most. So a token the hub has spent is not lost because the pod
was told to end, or lost its Lease, while the answer was on its way. A
renewal's call does end with the pod: a renewal whose answer is lost costs
nothing, the certificate in use still counts; a renewed certificate that
has arrived is written the same way. The manifest gives the pod 90 seconds
to end for this.

**One pod at a time, with one stated exception.** A pod that lost its
Lease during an enrolment can therefore write the Secret after another pod
took the Lease. Two rules keep that harmless. The late write goes through
only while the Secret still holds what that pod last read there: it never
writes over the identity another pod put there. And a stopped agent reads
the Secret again at every look, so it takes an identity that arrived
late, without a token.

**Stopped.** After `revoked`, `unknown` or a certificate the hub no longer
takes, the agent stops reporting and stops reading the cluster. The pod
stays up, and the log says why and what to do, again every ten minutes.
Every 30 seconds it reads its Secret, and reports again when the Secret
holds an identity of another binding than the one it stopped with; and it
looks at the join token file, by its time and size: when
you put another token into the Secret `minosd-agent-join-token`, the agent
enrols with it by itself and reports again. `minosctl detach` removes it.

## The join token

The token goes to the pinned hub and nowhere else. It is sent:

- at every try of an enrolment, until the hub has taken or refused it: a
  try that failed on the network is made again with the same token;
- once more by each new process that finds itself stopped: after
  `revoked`, `unknown` or a certificate that ended, a process tries the
  token in its file once, also the one it enrolled with before. The hub
  refuses a token that was used.

**A token that still counts undoes a revocation.** If the cluster is
enrolled again elsewhere and the file of this agent holds a token the hub
would still take, this agent enrols with it and replaces the other
binding. That cannot happen with the token the agent enrolled with,
because a token is spent by its one enrolment and an enrolment revokes the
cluster's other unused tokens. It rests on tokens being single use.

## Limits

- **The manage mode cannot hold off the owner's own `talosctl`.** Talos
  has no optimistic concurrency: an apply replaces the whole configuration,
  and the last one wins. The engine reads the configuration again right
  before each apply and gives up if it changed, and reads it back after the
  confirmation; a `talosctl apply-config` or `patch` that lands between
  those reads and the engine's apply, or between the try and the
  confirmation, is overwritten, and one that lands after the read-back
  overwrites the engine's. On Talos 1.13 a second try in the window rolls
  back only to the first try's configuration, and any apply that is not a
  try cancels the try's rollback before Talos even reads it, also one that
  Talos then refuses: an owner's failed `talosctl apply-config` during the
  engine's window leaves the try running unkept. The engine then sees no
  rollback and says `failed rollbackNotSeen`; a reboot brings the kept
  configuration back.
- **The gates read what Talos and Kubernetes say within the window.** A
  static pod the change does not restart, a kubelet whose node stays Ready
  for the grace period Kubernetes allows (50 seconds by default), and harm that shows after the
  confirmation are not seen.
- **A request the hub stops hearing of is failed at the hub, not in the
  cluster.** When the link breaks, the hub restarts or the agent's pod
  changes while a rollout runs, the hub shows the request `agentLost` after
  ten minutes without a report, also when the rollout went on well; the
  machines show what the agent last reported. A pod that loses the Lease
  stops its rollout, and the pod that takes the Lease does not continue it.
- **The manage mode holds the machines' secrets in the agent's memory**
  while it builds and applies a configuration: Talos has no partial apply,
  so the whole configuration, keys included, goes from the agent to the
  machine (inside the cluster, over the Talos API's mutual TLS).
- **The fields the manage mode may change are read from Talos v1.13.12
  and v1.14.6** (the machinery this agent is built with). A later patch
  release of a line may change what Talos can do without a reboot; the
  engine's lists change with the machinery it is built with, and a test
  turns red when the machinery moves before they are read again.

- **Run in a cluster only by the stand tests**, as said at the top.
  `make stand-faults` deletes the agent's pod, stops the hub for six
  minutes and freezes it for 150 seconds, and sees the agent report again
  each time ([faults on a stand](design/faults-stand.md)). A renewal and
  a cluster of more than two machines were seen in tests only.
- **A join token can still be lost** in these cases, and the agent then
  needs another: the hub's answer does not arrive within the 30 seconds of
  the call (the network fails, the hub ends); the Secret cannot be written
  within 20 seconds after the dry run said it could; the process is killed
  rather than told to end, or outlives the 90 seconds the manifest gives
  it; or another pod wrote an identity into the Secret meanwhile, which is
  then the one that counts.
- **Full snapshots only.** No deltas and no heartbeats: the hub's view is
  as old as the period, and a change that came and went between two
  passes is not seen.
- **The first report after a restart can take about two minutes** when
  the pod before did not end in order (it stopped dead, or its machine
  did), when its hand-over was lost, or against a hub of an earlier
  release: up to 30 seconds for its Lease, up to 90 for the hub's session
  of its stream, and the waits between tries (up to 30 seconds). A pod
  that ends in order gives the Lease up and hands its session over, and
  the next pod reports within seconds. The first report of a Lease term
  does not wait for the period.
- **After the hub was away**, the agent tries again on its own, but the
  pause after failures has grown meanwhile, up to 5 minutes: the first
  report can come up to 5 minutes after the hub is back.
- **A stopped agent still holds its Talos certificate.** Stopping ends the
  reporting, not the agent's rights in the cluster: `minosctl detach` ends
  those.
- **No health endpoint and no metrics.** The agent listens on nothing; the
  manifest's NetworkPolicy allows no connection into the pod. Its state is
  in its log.
- **The Lease's clock rule** assumes that the clocks of two pods run at
  the same rate. If two pods still work at once, the hub gives the session
  to one stream and the other waits.
