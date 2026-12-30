// Upgrade requests: the owner asks the agent of a cluster in the manage mode
// to upgrade Talos, or Kubernetes, on the cluster's machines to a version,
// one machine at a time (control planes), then a first worker alone, then
// workers in batches. The manage agent runs them once it says so in its Hello; until
// then the hub refuses them (agentCannotUpgrade). A request may run in steps,
// pausing after each one until a caller lets the next run. What comes back is a
// state per machine from closed lists, never a text of Talos.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** What an upgrade request upgrades. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["UpgradeKindTalos", "UpgradeKindKubernetes"])
enum UpgradeKind {
  /** Talos Linux on the machines, by its installer. */
  talos,

  /**
   * Kubernetes on the machines, by the image fields of each machine's configuration only: on a
   * control plane its apiserver, controller manager and scheduler, then the kube-proxy field, then
   * its kubelet; on a worker its kubelet. No machine reboots. The request ends with the sync of the
   * bootstrap manifests (manifests), unless it leaves them (bootstrapManifests).
   */
  kubernetes,
}

/** Where an upgrade request is. */
// The Go names say whose values they are: several are also states of apply requests.
@extension(
  "x-enum-varnames",
  #[
    "UpgradePending",
    "UpgradeSent",
    "UpgradeRunning",
    "UpgradePaused",
    "UpgradeDone",
    "UpgradeFailed",
    "UpgradeCanceled"
  ]
)
enum UpgradeRequestState {
  /** Created; the cluster's agent has not taken it yet. */
  pending,

  /** Given to the cluster's agent, which has not said yet that it runs it. */
  sent,

  /** The agent runs it: control planes one at a time, then a first worker alone, then workers one at a time or in batches. */
  running,

  /**
   * The agent stopped and waits for a resume, a run without pauses or a cancel: after the first
   * worker, as the request asked (pauseAfterFirstWorker), or after a step, in step mode
   * (pauseAfterEachStep). The agent pauses only between steps: while a request is paused, no node
   * is cordoned by it, no drain runs, no change of a machine is being tried and no machine is being
   * changed. Nothing times out while a request is paused: it waits until a caller resumes it, runs
   * it without pauses or cancels it, also while its agent is away (a new session of the agent
   * takes it over, still paused). It holds its cluster meanwhile: no other upgrade request, apply
   * request or agent update of the cluster is made until it ends.
   */
  paused,

  /**
   * Every machine runs the version, or ran it already. Final. For kind kubernetes: the components and
   * kubelets of the machines run it, and the bootstrap manifests are synced, or left as the request
   * asked (bootstrapManifests).
   */
  done,

  /** It ended without every machine upgraded; reason says why. Final. */
  failed,

  /** Canceled by a caller before it ended; machines not reached were not touched. Final. */
  canceled,
}

/** Why an upgrade request is failed or canceled. */
// The Go names say whose values they are: several are also reasons of apply requests.
@extension(
  "x-enum-varnames",
  #[
    "UpgradeReasonAgentLost",
    "UpgradeReasonAgentObserves",
    "UpgradeReasonCanceled",
    "UpgradeReasonMachineFailed",
    "UpgradeReasonRolledBackByTalos",
    "UpgradeReasonDrainBlocked",
    "UpgradeReasonGateFailed",
    "UpgradeReasonPathRefused",
    "UpgradeReasonSignatureRefused",
    "UpgradeReasonRefused",
    "UpgradeReasonNotTaken",
    "UpgradeReasonManifestsSyncFailed"
  ]
)
enum UpgradeRequestReason {
  /**
   * The hub lost the agent that was given the request: it heard nothing of it for ten minutes while
   * it was sent, running or paused; the agent said in a new session that it no longer runs upgrade
   * requests; a new session of the agent asked for its requests before the one that was given it
   * said that it runs it (the request ends at once); or a caller canceled it and the agent did not
   * report its end within drainTimeoutSeconds and ten minutes. What the agent reports of its
   * machines afterwards is still shown, until it reports its end.
   */
  agentLost,

  /** The cluster's agent says it observes: the owner switched the manage mode off, and it runs nothing. */
  agentObserves,

  /** A caller canceled it, or the cluster's setting apply went to report. */
  canceled,

  /** A machine did not end upgraded and the rollout stopped there: see the machines. */
  machineFailed,

  /** A machine booted its previous version again after the reboot (Talos rolled it back), and the rollout stopped there. */
  rolledBackByTalos,

  /**
   * A machine could not be drained within drainTimeoutSeconds (a disruption budget, for one), and the
   * rollout stopped there. An agent that pauses on held drains (pausedFor drainHeld) ends a request so
   * only when the node it cordoned could not be given back.
   */
  drainBlocked,

  /** A health gate (etcd, the control planes, the machine or its node) did not pass, and the rollout stopped there. */
  gateFailed,

  /**
   * The agent refused the rollout before it changed any machine: Talos does not support the step from
   * a machine's version to toVersion (kind talos), or the step from the lowest Kubernetes a machine
   * runs to toVersion is not to the same or the next minor, or a machine's Talos does not support
   * toVersion or is older than v1.13 (kind kubernetes).
   */
  pathRefused,

  /**
   * The agent refused the rollout before it changed any machine: the signature of the installer image
   * (kind talos), or of an image the request sets (kind kubernetes), did not verify.
   */
  signatureRefused,

  /** The agent refused the rollout for another reason, named in `refusedBecause` when the agent sends it. */
  refused,

  /**
   * The cluster's agent was never given the request: it stayed pending for thirty minutes, or the
   * agent said in a new session, before it was given the request, that it no longer runs upgrade
   * requests. Nothing was done.
   */
  notTaken,

  /**
   * Kind kubernetes: every machine was upgraded, and the sync of the cluster's bootstrap manifests
   * that ends the request did not end done (see manifests). The machines stay upgraded;
   * `talosctl upgrade-k8s --to <toVersion>` finishes the sync.
   */
  manifestsSyncFailed,
}

/** Where a machine is in an upgrade, as the agent says. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "MachineUpgradePending",
    "MachineUpgradeInstalling",
    "MachineUpgradeInstalled",
    "MachineUpgradeCordoned",
    "MachineUpgradeDraining",
    "MachineUpgradeRebooting",
    "MachineUpgradeChecking",
    "MachineUpgradeDone",
    "MachineUpgradeFailed",
    "MachineUpgradeRolledBackByTalos",
    "MachineUpgradeInstalledNotRebooted",
    "MachineUpgradeSkipped",
    "MachineUpgradeNotChosen",
    "MachineUpgradeAlreadyAt",
    "MachineUpgradePullingImages",
    "MachineUpgradeUpgradingApiServer",
    "MachineUpgradeUpgradingControllerManager",
    "MachineUpgradeUpgradingScheduler",
    "MachineUpgradeSettingKubeProxy",
    "MachineUpgradeUpgradingKubelet",
    "MachineUpgradePreparingKubelet"
  ]
)
enum MachineUpgradeState {
  /** Not reached yet. */
  pending,

  /** The installer of the version is being pulled and installed, without a reboot. */
  installing,

  /** The version is installed and the machine has not rebooted into it yet. */
  installed,

  /** The machine's node is cordoned. */
  cordoned,

  /** The machine's node is being drained. */
  draining,

  /** The machine is rebooting into the version. */
  rebooting,

  /** The machine booted again; its version and its health gates are being read. */
  checking,

  /** The machine runs the version, and its node was uncordoned. */
  done,

  /** The machine did not end upgraded; reason says why. */
  failed,

  /** The machine booted its previous version again after the reboot. */
  rolledBackByTalos,

  /** The version is installed and the machine was not rebooted into it (the rollout stopped first): it boots the version at its next reboot. */
  installedNotRebooted,

  /** Not touched: the rollout stopped before it. */
  skipped,

  /** Not part of this request: it names other machines. Nothing was done to the machine. */
  notChosen,

  /** The machine ran the version already: nothing was done to it. */
  alreadyAt,

  /** Kubernetes only: the target's images are being pulled onto the machine. */
  pullingImages,

  /** Kubernetes only: the API server's image is being tried, waited on and kept. */
  upgradingApiServer,

  /** Kubernetes only: the controller manager's image is being tried, waited on and kept. */
  upgradingControllerManager,

  /** Kubernetes only: the scheduler's image is being tried, waited on and kept. */
  upgradingScheduler,

  /** Kubernetes only: the kube-proxy image field is being moved; the DaemonSet moves with the sync of the bootstrap manifests that ends the request. */
  settingKubeProxy,

  /** Kubernetes only: the kubelet's image is being tried, waited on and kept. */
  upgradingKubelet,

  /**
   * Kubernetes only: a control plane whose static pods moved before the kubelets, in its kubelet's
   * turn: the kubelet's image is pulled and the moved fields are read again, before the drain or
   * the kubelet's try. Until its turn such a control plane stays in the state its static pods ended
   * with.
   */
  preparingKubelet,
}

/** What a Kubernetes upgrade does with the kube-proxy image field of a control plane whose configuration has kube-proxy off. */
@extension("x-enum-varnames", #["KubeProxyVersionOnly", "KubeProxyNoImage"])
enum KubeProxyOff {
  /** The configuration names an image all the same: its version is moved, as talosctl upgrade-k8s does. Nothing starts. */
  versionOnly,

  /** The configuration names no image: there is nothing to move, and the machine is never settingKubeProxy. */
  noImage,
}

/** One machine of an upgrade, as the agent last reported it. */
model MachineUpgradeProgress {
  /** The machine's address as the agent names it, the address it is read at. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** The hub's id of the machine, when the cluster's view has a machine at that address. */
  machineId?: string;

  controlPlane: boolean;
  state: MachineUpgradeState;

  /** Why the machine is in its state, as one word of the agent's closed list; never a text of Talos. */
  @pattern("^[a-zA-Z]{1,64}$")
  reason?: string;

  /** When a health gate stopped the machine: the gate that did not pass. Absent from an older agent. */
  gate?: ApplyGate;

  /** When a health gate stopped the machine: the address of the machine the gate read, when it read one. */
  @maxLength(64)
  gateMachine?: string;

  /**
   * Kubernetes only, on a control plane whose configuration has kube-proxy off, as the agent read
   * it when it planned the request: what the request does with its image field. Absent where
   * kube-proxy is on or the agent did not read whether it is, on a control plane the request
   * leaves out, and from an agent of an earlier release.
   */
  kubeProxyOff?: KubeProxyOff;

  /**
   * True when the agent runs on this machine and no standby pod of it was ready to take the
   * request over: the machine's steps go after every other machine's. For control planes of a
   * Kubernetes upgrade that is so in each pass over them. Absent otherwise, and from an agent of
   * an earlier release.
   */
  putOff?: boolean;

  /**
   * The version the machine ran before it was upgraded: Talos's for a Talos upgrade; for a
   * Kubernetes upgrade, the lowest of its API server's, controller manager's, scheduler's and
   * kubelet's.
   */
  @maxLength(64)
  fromVersion?: string;

  /** When the agent began the machine, by the agent's clock. */
  startedAt?: utcDateTime;

  /** When the machine ended, by the agent's clock. */
  endedAt?: utcDateTime;

  /**
   * The digest of the installer image the agent installed on the machine, after it checked its
   * signature (`sha256:` and 64 hex digits).
   */
  @pattern("^sha256:[0-9a-f]{64}$")
  installedDigest?: string;

  /**
   * The pods of the machine's node whose eviction a disruption budget refuses, as the agent read
   * them when the request paused before this machine for them (pausedFor drainHeld), or foresaw
   * before the machine was reached (state pending), or while the request waits for them (heldUntil).
   * At most 32: the first the agent read. Absent when nothing holds the machine, and from an agent
   * of an earlier release.
   */
  @maxItems(32)
  holds?: DrainHold[];

  /**
   * With the reason drainHeld: the pods the drain of this machine evicted whose volume only its
   * node can mount, as the agent read them when the drain was held. Made again, they wait for the
   * node, and a budget that counts them may be what holds the drain; a resume cordons the node and
   * evicts them again. At most 32. Absent when none, and from an agent of an earlier release.
   */
  @maxItems(32)
  waiting?: PinnedPod[];

  /**
   * While the request runs and waits for the holds of this machine, by the agent's clock: when the
   * agent stops waiting. Before the machine's cordon (reason drainHeld) the node is untouched; in its
   * drain (state draining) the agent then gives back the cordon it made. Either way the machine
   * stops, held, and the request pauses on it once the other machines of its batch end their step,
   * unless one of them failed. Absent otherwise (also where the request cannot pause, a machine
   * keeping a cordon not the request's: withdrawn during the wait when that becomes so), and from
   * an agent of an earlier release.
   */
  heldUntil?: utcDateTime;

  /**
   * With heldUntil: whether the agent takes picks of these holds during the wait
   * (deleteHeldPods). False from an agent of an earlier release, or once a caller asked to cancel
   * the request.
   */
  takesPicks?: boolean;
}

/**
 * A pod whose eviction one or more disruption budgets refuse now, as the cluster's agent read it.
 * Names only: no field of the pod's or the budget's specification leaves the cluster but the
 * counts below.
 */
model DrainHold {
  @pattern("^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
  @maxLength(63)
  `namespace`: string;

  @pattern("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
  @maxLength(253)
  pod: string;

  /** The pod's UID: a pod made again under the same name is another pod. */
  @pattern("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
  podUid: string;

  /**
   * The budgets of the pod's namespace that select it, by name. More than one: the Eviction API
   * refuses every eviction of the pod, whatever they allow.
   */
  @minItems(1)
  @maxItems(8)
  budgets: string[];

  /** Of the one budget: the disruptions it allows now (0 holds the pod). Absent with more than one budget. */
  @minValue(0)
  disruptionsAllowed?: int32;

  /** Of the one budget: its pods that are healthy now, and how many it requires healthy. */
  @minValue(0)
  currentHealthy?: int32;

  @minValue(0)
  desiredHealthy?: int32;

  /** Of the one budget: the pods it counts. */
  @minValue(0)
  expectedPods?: int32;

  /**
   * The budget would hold the pod also when every pod it counts is healthy (desiredHealthy is at
   * least expectedPods): it never lets a drain of its node pass. A hold that is not always one clears
   * once its pods are healthy again (Rook's budgets while Ceph recovers).
   */
  always: boolean;

  /** The pod's controller, as its owner reference names it (Deployment for a ReplicaSet's pod). */
  @pattern("^[A-Za-z][A-Za-z0-9]{0,62}$")
  controllerKind?: string;

  @pattern("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
  @maxLength(253)
  controllerName?: string;
}

/** The pods of one machine that disruption budgets hold now. */
model MachineDrainHolds {
  /** The machine's address, as the agent names it. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** The hub's id of the machine, when the cluster's view has a machine at that address. */
  machineId?: string;

  @minItems(1)
  @maxItems(32)
  holds: DrainHold[];
}

/**
 * A pod a drain cannot move, as the cluster's agent read it: a claim of the pod (not a generic
 * ephemeral volume's) is bound to a volume whose required node affinity, matched on node labels,
 * fits its node and no other node without a NoSchedule or NoExecute taint the pod does not
 * tolerate (a cordon's own taint, node.kubernetes.io/unschedulable, does not count: a cordon
 * ends). Drained, the pod made again waits Pending until that node takes pods again; when a disruption budget counts
 * it, the budget then holds the drain of its other pods there. Names only.
 */
model PinnedPod {
  @pattern("^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
  @maxLength(63)
  `namespace`: string;

  @pattern("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
  @maxLength(253)
  pod: string;

  /** The pod's UID: a pod made again under the same name is another pod. */
  @pattern("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
  podUid: string;

  /** The claim, in the pod's namespace, whose volume only this node can mount (the first, when several are). */
  @pattern("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
  @maxLength(253)
  claim: string;

  /** The pod's controller, as its owner reference names it (Deployment for a ReplicaSet's pod). */
  @pattern("^[A-Za-z][A-Za-z0-9]{0,62}$")
  controllerKind?: string;

  @pattern("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
  @maxLength(253)
  controllerName?: string;
}

/** The pods of one machine that a drain cannot move. */
model MachinePinnedPods {
  /** The machine's address, as the agent names it. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** The hub's id of the machine, when the cluster's view has a machine at that address. */
  machineId?: string;

  @minItems(1)
  @maxItems(32)
  pods: PinnedPod[];
}

/** A pod of a held machine that a caller picks to delete past its budgets. */
model PodPick {
  @pattern("^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
  @maxLength(63)
  `namespace`: string;

  @pattern("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$")
  @maxLength(253)
  pod: string;

  @pattern("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
  podUid: string;
}

/** A pod a caller picked to delete past its budgets, on a machine the request waited or paused on. */
model UpgradePodDeletion {
  ...PodPick;

  /** The machine's address, as the request's machines name it. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** Who picked it. */
  by: Actor;

  /** When it was picked. */
  at: utcDateTime;

  /**
   * When the hub took the agent's report that it deleted the pod: the API server accepted the
   * deletion, and the pod ends within its own grace period. Absent before that, for a pick the agent
   * did not act on, and from an agent of an earlier release.
   */
  deletedAt?: utcDateTime;

  /**
   * True while the pick was made during the request's wait (deleteHeldPods), that wait goes on and
   * nobody asked to cancel the request: the agent acts on it at its next look. Absent otherwise.
   */
  waits?: boolean;
}

/** Why a paused upgrade request paused. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["UpgradePausedForFirstWorker", "UpgradePausedForStep", "UpgradePausedForDrainHeld"])
enum UpgradePausedFor {
  /** After the first worker, as the request asked (pauseAfterFirstWorker). */
  firstWorker,

  /** After a step, in step mode (pauseAfterEachStep). */
  step,

  /**
   * Before nextStep's machine, whose drain disruption budgets hold: its holds name the pods. Other
   * machines of its batch held as well are said drainHeld with their holds. No held node is cordoned
   * while paused (the agent gave it back, or never cordoned it). A resume tries every held machine
   * again; it may name pods of their holds to delete past their budgets.
   */
  drainHeld,
}

/** What a step of an upgrade request changes. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #["UpgradeStepMachine", "UpgradeStepControlPlaneImages", "UpgradeStepKubelet", "UpgradeStepManifests"]
)
enum UpgradeStepPart {
  /**
   * The machine whole: for kind talos its install, cordon, drain, reboot, checks and uncordon; for
   * kind kubernetes a control plane's API server, controller manager, scheduler and kube-proxy
   * field, then its kubelet with its drain and uncordon.
   */
  machine,

  /**
   * Kind kubernetes: a control plane's API server, controller manager, scheduler and kube-proxy
   * field, without its kubelet. A request of several control planes, or whose agent runs on a
   * control plane, moves these on every control plane before any kubelet; an agent of a
   * release after 0.2.0-alpha.11 moves every control plane's API server first, so that a control plane
   * has two such steps: its API server, then, once every API server is moved, the rest.
   */
  controlPlaneImages,

  /** Kind kubernetes: the machine's kubelet, with its drain and uncordon. */
  kubelet,

  /**
   * Kind kubernetes: the sync of the cluster's bootstrap manifests, after every machine; the machine
   * is the control plane the agent reads them from first.
   */
  manifests,
}

/** Where the sync of the bootstrap manifests of a Kubernetes upgrade request is, as the agent says. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #["ManifestsSyncPending", "ManifestsSyncSyncing", "ManifestsSyncDone", "ManifestsSyncFailed", "ManifestsSyncSkipped"]
)
enum ManifestsSyncState {
  /** Not begun: it runs once every machine of the request is done. */
  pending,

  /** The agent is applying the manifests and waiting for them to be ready. */
  syncingManifests,

  /** Every manifest was applied and is ready. */
  done,

  /** The sync did not end done; reason says why. Machines stay upgraded. */
  failed,

  /** Not run: the rollout stopped before it, it was canceled, or the request leaves the manifests (manifestsLeft); reason says why. */
  skipped,
}

/** What an upgrade request of kind kubernetes does with the cluster's bootstrap manifests. */
@extension("x-enum-varnames", #["BootstrapManifestsSync", "BootstrapManifestsLeave"])
enum BootstrapManifests {
  /** Sync them after every machine, as `talosctl upgrade-k8s` does. */
  sync,

  /**
   * Leave them as they are: the request ends without the sync. kube-proxy keeps its version until its
   * manifests are applied (`talosctl upgrade-k8s --to <toVersion>` syncs them alone).
   */
  leave,
}

/**
 * The last step of a Kubernetes upgrade request: the agent reads the bootstrap manifests Talos renders
 * for toVersion (kube-proxy, CoreDNS, the network plugin, RBAC and the bootstrap Secrets) from a
 * control plane that runs toVersion, and applies them as `talosctl upgrade-k8s` does: server-side,
 * with Talos's field manager and inventory, pruning what Talos no longer renders, then waits for them
 * to be ready. Nothing of a manifest leaves the cluster.
 */
model UpgradeManifestsStep {
  state: ManifestsSyncState;

  /** Why the step is in its state, as one word of the agent's closed list; never a text of Kubernetes or Talos. */
  @pattern("^[a-zA-Z]{1,64}$")
  reason?: string;

  /** The address of the control plane the agent read the manifests from, as the agent names it. */
  @minLength(1)
  @maxLength(64)
  machine?: string;

  /** The hub's id of that machine, when the cluster's view has a machine at that address. */
  machineId?: string;

  /** When the agent began the sync, by the agent's clock. */
  startedAt?: utcDateTime;

  /** When the sync ended, by the agent's clock. */
  endedAt?: utcDateTime;
}

/** One step of an upgrade request: the machine it changes and what it changes there. */
model UpgradeStep {
  /** The machine's address as the agent names it. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** The hub's id of the machine, when the cluster's view has a machine at that address. */
  machineId?: string;

  part: UpgradeStepPart;
}

/**
 * The owner's request that the cluster's agent upgrade Talos on the cluster's machines to a version:
 * control planes first, one at a time, then a first worker alone, then workers one at a time or in
 * batches (workersAtOnce); each machine installed without a reboot, then (when drain is true)
 * cordoned and drained, rebooted, checked to run the version and pass the health gates, and
 * uncordoned. The request is the record of that work: it is created pending, and its state and
 * its machines change as the agent reports.
 *
 * A request is made only when the cluster's setting apply is onRequest, its agent said in its
 * session that it is in the manage mode (which the owner sets in the cluster; the hub cannot), and
 * no other upgrade request, apply request or agent update of the cluster is unfinished. One of them
 * runs at a time.
 *
 * A request is made only for a cluster whose agent said in its session that it runs upgrade
 * requests. Until it has, the hub refuses an upgrade request with
 * agentCannotUpgrade. A request of kind kubernetes also needs the agent to have said in that
 * session that it runs upgrades of Kubernetes; until then the hub refuses it with
 * agentCannotUpgradeKubernetes.
 *
 * Of kind kubernetes, each machine changes only image fields of its configuration and none
 * reboots; drain applies before a machine's kubelet changes. Once every machine is done, the agent
 * syncs the cluster's bootstrap manifests (manifests), as `talosctl upgrade-k8s` does; the request
 * ends done only when that sync is done. An agent of an earlier release does not sync them and says
 * no manifests step: there, a request that ends done leaves the manifests to the owner's
 * `talosctl upgrade-k8s --to <toVersion>`.
 */
model UpgradeRequest {
  /** Identifier assigned by the server; never given to another object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read)
  clusterId: string;

  @visibility(Lifecycle.Read)
  kind: UpgradeKind;

  /** The version to upgrade to, as the request named it: of Talos (`v1.14.7`) or of Kubernetes (`v1.37.2`), as kind says. */
  @visibility(Lifecycle.Read)
  @maxLength(64)
  toVersion: string;

  /** The request allows toVersion to be a pre-release (`v1.15.0-beta.1`). */
  @visibility(Lifecycle.Read)
  allowPreRelease: boolean;

  /**
   * The machines the request is limited to, by their ids (a machine's id as the machines of the
   * cluster read it), in the order they were sent. Absent: every machine of the cluster.
   */
  @visibility(Lifecycle.Read)
  @minItems(1)
  @maxItems(256)
  machineIds?: string[];

  /** How many workers go at once after the first worker, as an apply request takes it. Absent: one at a time. */
  @visibility(Lifecycle.Read)
  @pattern("^([1-9]|[1-4][0-9]|50)%?$")
  workersAtOnce?: string;

  /** Each machine's node is cordoned and drained before its reboot. */
  @visibility(Lifecycle.Read)
  drain: boolean;

  /** How long a drain may take before the rollout stops (drainBlocked). */
  @visibility(Lifecycle.Read)
  @minValue(60)
  @maxValue(3600)
  drainTimeoutSeconds: int32;

  /** The agent stops after the first worker (paused) until a caller resumes the request. */
  @visibility(Lifecycle.Read)
  pauseAfterFirstWorker: boolean;

  /**
   * The request runs in step mode: the agent pauses after each step (one machine taken whole; for
   * kind kubernetes also one control plane's images, one machine's kubelet, or the sync of the
   * bootstrap manifests), and a resume lets exactly one next step run. Workers go one at a time, whatever workersAtOnce says. Set when the
   * request was made so, or by a pause of a running request; cleared by a run without pauses.
   */
  @visibility(Lifecycle.Read)
  pauseAfterEachStep: boolean;

  /**
   * A caller asked to run the rest of the request without pauses: the agent pauses no more, after
   * the first worker included, until a caller pauses the request again.
   */
  @visibility(Lifecycle.Read)
  runsWithoutPauses: boolean;

  /**
   * Present while the request is paused and the agent named the step that runs next, which a
   * resume lets run. Absent from an agent of an earlier release.
   */
  @visibility(Lifecycle.Read)
  nextStep?: UpgradeStep;

  /** Present while the request is paused, from an agent that says why. */
  @visibility(Lifecycle.Read)
  pausedFor?: UpgradePausedFor;

  /**
   * While the request is paused: since when, as the hub first took the agent's report of this pause.
   * A paused request holds nothing in the cluster and has no time bound: it waits for a caller to
   * resume or cancel it. Absent while it is not paused.
   */
  @visibility(Lifecycle.Read)
  pausedAt?: utcDateTime;

  /**
   * The pods callers picked to delete past their budgets, in the order they were picked, newest 256.
   * A pick is for the retry of its machine that its resume starts, or for the wait it was made in:
   * the agent deletes only a pod of that UID on that machine's node, and a pick it did not act on
   * (the run paused or stopped, or another session took the request over) is not carried to a later
   * try. So a pick says who asked; deletedAt says that the pod was deleted. Also in the audit log.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  podDeletions?: UpgradePodDeletion[];

  /**
   * Kind kubernetes: the sync of the bootstrap manifests that ends the request, as the agent last
   * reported it. Absent for kind talos, before the agent reported it, and from an agent of an
   * earlier release, which does not sync them.
   */
  @visibility(Lifecycle.Read)
  manifests?: UpgradeManifestsStep;

  /** The request allows a cluster of two control planes, whose etcd loses its quorum while one of them reboots. Always false for kind kubernetes. */
  @visibility(Lifecycle.Read)
  allowTwoControlPlanes: boolean;

  /**
   * The image factory schematic the request named for every chosen machine's installer, its 64
   * lowercase hex digits; the agent takes only a schematic of official system extensions, whose
   * content it checks. Absent: each machine's own schematic, found by the agent. Always absent for
   * kind kubernetes.
   */
  @visibility(Lifecycle.Read)
  @pattern("^[0-9a-f]{64}$")
  schematic?: string;

  /**
   * The caller acknowledged that the named schematic changes the extensions of machines whose own
   * schematic differs from it.
   */
  @visibility(Lifecycle.Read)
  schematicOverride: boolean;

  /**
   * What the version removes and the cluster uses that the request accepts, by the names of a check's
   * findings. Always empty for kind talos.
   */
  @visibility(Lifecycle.Read)
  @maxItems(64)
  acceptedFindings: string[];

  /** What the request does with the bootstrap manifests. Always sync for kind talos, which has none. */
  @visibility(Lifecycle.Read)
  bootstrapManifests: BootstrapManifests;

  @visibility(Lifecycle.Read)
  state: UpgradeRequestState;

  /** Present when state is failed or canceled. */
  @visibility(Lifecycle.Read)
  reason?: UpgradeRequestReason;

  /**
   * Present when reason is pathRefused, signatureRefused or refused and the agent said why: the one
   * word of the agent's closed list of a machine's reasons that refused the whole request before any
   * machine changed, also when it was decided on no machine (the same words as a machine's reason).
   * Absent for an agent of an earlier release, which does not say it.
   * agentFormMove is also said by the hub, of a request it ended before giving it to the agent.
   */
  @visibility(Lifecycle.Read)
  @pattern("^[a-zA-Z]{1,64}$")
  refusedBecause?: string;

  /**
   * A caller asked to cancel the request after it was given to the agent: the agent begins no
   * further machine, and ends the machine it is on before it stops.
   */
  @visibility(Lifecycle.Read)
  cancelRequested: boolean;

  /** Who made the request. */
  @visibility(Lifecycle.Read)
  requestedBy: Actor;

  /** Who canceled it, when someone did. */
  @visibility(Lifecycle.Read)
  canceledBy?: Actor;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /** When the state or the machines last changed. */
  @visibility(Lifecycle.Read)
  updatedAt: utcDateTime;

  /** When the agent said that it runs it. */
  @visibility(Lifecycle.Read)
  startedAt?: utcDateTime;

  /** When it reached a final state. */
  @visibility(Lifecycle.Read)
  endedAt?: utcDateTime;

  /**
   * The machines of the rollout as the agent last reported them, in the order the agent takes them.
   * Empty until the agent reports.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machines: MachineUpgradeProgress[];
}

/** The fields a client sends to create an upgrade request. */
model UpgradeRequestCreate {
  kind: UpgradeKind;

  /**
   * The version to upgrade to: `v` and three numbers (`v1.14.7`), without a pre-release unless
   * allowPreRelease is true (`v1.15.0-beta.1`). Any other text is refused with 422. A version of Talos
   * for kind talos, of Kubernetes for kind kubernetes (`v1.37.2`). For kind kubernetes the hub refuses
   * (422) a version older than one any machine of the cluster runs, whether the request reaches it or
   * not (wouldDowngrade), one more than one minor after the lowest Kubernetes any machine of the
   * cluster runs (skipsMinor), one the Talos of any machine of the cluster does not support
   * (talosNotSupported), and any request while it cannot read those versions from the cluster's view
   * or the view names no control plane (versionsUnknown). A request moves the cluster from its
   * lowest version: machines more than one minor apart are brought within one minor of each other
   * first, outside minosd (for example the lagging machines' kubelet image changed with talosctl).
   */
  @minLength(1)
  @maxLength(64)
  toVersion: string;

  /** Allow toVersion to be a pre-release. */
  allowPreRelease?: boolean = false;

  /**
   * Limit the request to these machines, by their ids (a machine's id as the machines of the cluster
   * read it); each once, each a machine of the cluster now. Absent: every machine of the cluster.
   */
  @minItems(1)
  @maxItems(256)
  machineIds?: string[];

  /**
   * How many workers go at once after the first worker passed: a number of machines from 1 to 50
   * (`"5"`), or a percentage of the chosen workers from 1 to 50 (`"10%"`), rounded up and never
   * below one machine; a batch holds at most 50 machines. Absent: one at a time. Control planes
   * always go one at a time, and the first worker alone.
   */
  @pattern("^([1-9]|[1-4][0-9]|50)%?$")
  workersAtOnce?: string;

  /** Cordon and drain each machine's node before its reboot. */
  drain?: boolean = true;

  /** How long a drain may take, in seconds, before the rollout stops. */
  @minValue(60)
  @maxValue(3600)
  drainTimeoutSeconds?: int32 = 600;

  /** Stop after the first worker until a caller resumes the request. */
  pauseAfterFirstWorker?: boolean = false;

  /**
   * Run in step mode: pause after each step until a caller resumes the request, which lets exactly
   * one next step run. A step is one machine taken whole (kind talos: install, cordon, drain,
   * reboot, checks, uncordon); for kind kubernetes, one machine's kubelet with its drain and
   * uncordon, and, on a cluster of several control planes or whose agent runs on a control plane,
   * first one step per control plane for its API server, controller manager, scheduler and
   * kube-proxy field. Workers go one at a time; the agent's own machine is handed to its standby pod, or, with none ready, goes last. The first step
   * runs at once. Needs an agent that said in its session that it runs upgrades in steps
   * (agentCannotStep otherwise).
   */
  pauseAfterEachStep?: boolean = false;

  /**
   * Allow a cluster of two control planes, whose etcd loses its quorum while one of them reboots.
   * Kind talos only: true with kind kubernetes, which reboots no machine, is refused (talosOnly).
   */
  allowTwoControlPlanes?: boolean = false;

  /**
   * Install every chosen machine from this image factory schematic (64 lowercase hex digits, the
   * factory's id of a schematic) instead of each machine's own. The agent reads the schematic from
   * the public image factory, checks that its content is what the id names, and takes it only when
   * it holds official system extensions and nothing else (no kernel arguments, META, embedded
   * configuration, overlay or bootloader): otherwise the request is refused before any machine
   * changes. The installer still comes from the factory, its signature checked for this schematic.
   * Absent: each machine's own schematic. A machine whose own schematic differs from it, that runs
   * extensions without one, or that another factory made, has its extensions changed: the agent
   * refuses the request before any machine changes unless schematicOverride is true. Machines
   * already at toVersion are passed over and keep theirs. Kind talos only: refused with kind
   * kubernetes (talosOnly).
   */
  @pattern("^[0-9a-f]{64}$")
  schematic?: string;

  /**
   * The caller acknowledges that schematic changes the extensions of machines whose own
   * schematic differs from it. Only with schematic. Kind talos only: true with kind kubernetes is
   * refused (talosOnly).
   */
  schematicOverride?: boolean = false;

  /**
   * What the version removes and the cluster uses that the caller accepts, each by its name in the
   * findings of a check (`flag/kube-apiserver/cloud-provider`), each once. The agent looks again
   * before any machine changes, and refuses the request for a finding not named here (refused,
   * `refusedBecause` removedFlagsInUse, removedKubeletFlagsInUse or removedApisInUse). Nothing else is
   * accepted this way: a signature, a version Talos does not support or an unhealthy etcd refuses the
   * request whatever it names. The request keeps the names with who made it. Kind kubernetes only: refused
   * with kind talos (kubernetesOnly).
   */
  @maxItems(64)
  acceptedFindings?: string[];

  /**
   * Sync the cluster's bootstrap manifests after every machine, or leave them as they are. The sync
   * applies them as the machine configuration holds them, the owner's inline and extra manifests
   * included: a change made to those objects since is overwritten, and an object with Talos's inventory
   * mark that is in no manifest any more is deleted. An upgrade check lists what it would write. Kind
   * kubernetes only: leave with kind talos is refused (kubernetesOnly).
   */
  bootstrapManifests?: BootstrapManifests = BootstrapManifests.sync;
}

/** Which rule refused the body of an upgrade request (422). */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "UpgradeRuleNotAVersion",
    "UpgradeRulePreRelease",
    "UpgradeRuleUnknownMachine",
    "UpgradeRuleMachineTwice",
    "UpgradeRuleNoMachine",
    "UpgradeRuleNotASchematic",
    "UpgradeRuleOverrideWithoutSchematic",
    "UpgradeRuleTalosOnly",
    "UpgradeRuleControlPlanesFirst",
    "UpgradeRuleWouldDowngrade",
    "UpgradeRuleSkipsMinor",
    "UpgradeRuleTalosNotSupported",
    "UpgradeRuleVersionsUnknown",
    "UpgradeRuleTwoControlPlanes",
    "UpgradeRuleKubernetesOnly",
    "UpgradeRuleNotAFinding",
    "UpgradeRuleAgentFormMove"
  ]
)
enum UpgradeCreateRule {
  /** toVersion is not `v` and three numbers, with an optional pre-release. */
  notAVersion,

  /** toVersion is a pre-release and allowPreRelease is not true. */
  preRelease,

  /** A machine id is not one of the cluster's machines now. */
  unknownMachine,

  /** A machine id is named more than once. */
  machineTwice,

  /** The list names no machine: leave it out for a request of every machine. */
  noMachine,

  /** schematic is not 64 lowercase hex digits. */
  notASchematic,

  /** schematicOverride is true and no schematic is named. */
  overrideWithoutSchematic,

  /** Kind kubernetes with an option of kind talos only: schematic, schematicOverride or allowTwoControlPlanes. */
  talosOnly,

  /**
   * Kind kubernetes: the request names machines and leaves out a control plane that is not on
   * toVersion yet. A kubelet is never made newer than an apiserver: name every such control plane
   * too, or leave the list out.
   */
  controlPlanesFirst,

  /**
   * Kind kubernetes: a machine of the cluster runs a Kubernetes newer than toVersion, whether the
   * request reaches it or not. The hub judges the cluster as a whole: a request that would take no
   * reached machine back is refused too.
   */
  wouldDowngrade,

  /** Kind kubernetes: toVersion is more than one minor after the lowest Kubernetes any machine of the cluster runs (apiserver, controller manager, scheduler or kubelet), whether the request reaches it or not: one minor at a time, from the lowest. */
  skipsMinor,

  /**
   * Kind kubernetes: the Talos of a machine of the cluster, whether the request reaches it or not,
   * does not support toVersion, by the tables of the Talos machinery this hub was built with, is
   * before 1.13, or is newer than those tables know. The agent asks every machine the same.
   */
  talosNotSupported,

  /**
   * Kind kubernetes: the hub cannot judge the request from the cluster's view: the agent does not
   * report now, the view names no control plane, or the Talos or Kubernetes version of a machine,
   * or the control plane's components, are not known, or the Talos versions were not read since the
   * last Talos upgrade ended. Try again when the cluster's view is current.
   */
  versionsUnknown,

  /**
   * Kind talos: the cluster has two control planes and allowTwoControlPlanes is not true. The hub
   * says so when its view of the cluster is current and names two; otherwise the agent counts, and
   * the request ends with the reason twoControlPlanes.
   */
  twoControlPlanes,

  /** Kind talos with an option of kind kubernetes only: acceptedFindings or bootstrapManifests leave. */
  kubernetesOnly,

  /** acceptedFindings names something that is not of the form of a finding's name, or names one twice. */
  notAFinding,

  /**
   * Kind talos: toVersion is of Talos 1.15 or later and the cluster's agent runs in a Kubernetes
   * Deployment, or the hub cannot tell that it does not: minosd takes no cluster of that form to 1.15.
   * The detail says the way: detach, upgrade with talosctl, attach again.
   */
  agentFormMove,
}

/**
 * Problem details of an upgrade request the hub refused for its body (422). rule is present when
 * toVersion, the machines, the schematic or an option of another kind were refused (the rules below). It is absent for the
 * other causes: an Idempotency-Key sent before with another body; a kind this hub does not know; a
 * workersAtOnce or a drainTimeoutSeconds out of its range that reached the hub.
 */
model UpgradeCreateProblem {
  ...Problem;
  rule?: UpgradeCreateRule;
}

/** An upgrade request refused for its body. */
@error
model UpgradeCreateRefusedResponse {
  @statusCode statusCode: 422;
  @header contentType: "application/problem+json";
  @body body: UpgradeCreateProblem;
}

/** Why an upgrade request was not made, canceled or resumed (409). */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "UpgradeConflictApplyOff",
    "UpgradeConflictAgentObserves",
    "UpgradeConflictRequestOpen",
    "UpgradeConflictApplyOpen",
    "UpgradeConflictAgentUpdateOpen",
    "UpgradeConflictEnded",
    "UpgradeConflictNotPaused",
    "UpgradeConflictAgentCannotUpgrade",
    "UpgradeConflictAgentCannotNameSchematic",
    "UpgradeConflictAgentCannotUpgradeKubernetes",
    "UpgradeConflictAgentCannotStep",
    "UpgradeConflictCancelRequested",
    "UpgradeConflictPodNotHeld",
    "UpgradeConflictAgentCannotDeletePods",
    "UpgradeConflictAgentCannotCheck"
  ]
)
enum UpgradeConflict {
  /** The cluster's setting apply is report: the hub takes no upgrade request for it. */
  applyOff,

  /** The cluster's agent observes, or has not said its mode in a session: the owner switches it to the manage mode in the cluster. */
  agentObserves,

  /** Another upgrade request of the cluster is not finished. */
  requestOpen,

  /** An apply request of the cluster is not finished. */
  applyOpen,

  /** An agent update of the cluster is not finished: its agent's pod is about to be replaced. */
  agentUpdateOpen,

  /** The request has ended already and cannot be canceled. */
  ended,

  /** The request is not paused: only a paused request is resumed. */
  notPaused,

  /**
   * The cluster's agent has not said in its session that it runs upgrade requests. An agent of an
   * earlier release, or a manage agent that needs minosctl manage on again: its log says which.
   */
  agentCannotUpgrade,

  /**
   * The request names a schematic and the cluster's agent has not said in its session that it
   * installs a named schematic: an agent of an earlier release. Update the agent, or leave
   * schematic out.
   */
  agentCannotNameSchematic,

  /**
   * The request is of kind kubernetes and the cluster's agent has not said in its session that it
   * runs upgrades of Kubernetes: an agent of an earlier release. Update the agent, or upgrade
   * Kubernetes with talosctl upgrade-k8s.
   */
  agentCannotUpgradeKubernetes,

  /**
   * The request asks for step mode, or a pause or a run without pauses, and the cluster's agent
   * has not said in its session that it runs upgrades in steps: an agent of an earlier release.
   * Update the agent, or leave pauseAfterEachStep out.
   */
  agentCannotStep,

  /** A caller asked to cancel the request: it is neither paused nor run without pauses. */
  cancelRequested,

  /**
   * The resume names a pod to delete that is not one of the holds of the machines the request paused
   * on for them (pausedFor drainHeld), by namespace, name and UID, or the request is not paused so.
   * deleteHeldPods: the pod is not one of those the running request waits for now, or the request is
   * paused.
   */
  podNotHeld,

  /**
   * The resume names pods to delete and the cluster's agent has not said in its session that it
   * deletes picked pods: an agent of an earlier release, or a manage agent whose rights lack the
   * delete (minosctl manage on again). deleteHeldPods: or an agent of an earlier release that takes
   * picks only at the pause.
   */
  agentCannotDeletePods,

  /**
   * A check of an upgrade, or a request with acceptedFindings or with bootstrapManifests leave, and the
   * cluster's agent has not said in its session that it takes them: an agent of an earlier release.
   * Update the agent.
   */
  agentCannotCheck,
}

/** What a caller may send with a resume. */
model UpgradeResume {
  /**
   * Pods of the holds of the machines the request paused on (pausedFor drainHeld: the machine it
   * paused before and every other machine said drainHeld) to delete past their disruption budgets
   * when those machines are tried again, at this retry only, each on its own machine; every other pod
   * is evicted as before. Their controllers make them again; what they serve may stop until then.
   */
  @maxItems(32)
  deletePods?: PodPick[];
}

/** The pods a caller picks to delete while the request waits for them. */
model HeldPodPicks {
  @minItems(1)
  @maxItems(32)
  pods: PodPick[];
}

/** Problem details of a refused upgrade request, cancel, resume, pause or run without pauses (409): conflict says which rule refused it. */
model UpgradeProblem {
  ...Problem;
  conflict: UpgradeConflict;
}

/** A refused upgrade request, cancel, resume, pause or run without pauses. */
@error
model UpgradeConflictResponse {
  @statusCode statusCode: 409;
  @header contentType: "application/problem+json";
  @body body: UpgradeProblem;
}

enum UpgradeRequestSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/clusters/{clusterId}/upgrade-requests")
@tag("Upgrade requests")
interface UpgradeRequests {
  /**
   * Ask the cluster's agent to upgrade Talos, or Kubernetes, on the cluster's machines to a version. Returns at once
   * with the request, pending; poll it or follow the event stream until its state is final. A
   * request the rules refuse gets 409 with the rule; a version that is not one, or machines that are
   * not the cluster's or named twice, get 422 with the rule. Nothing changes in the cluster until
   * the agent takes the request. The hub refuses a request with agentCannotUpgrade until the agent
   * says that it runs them. A request is never deleted; the newest 100 of a cluster are kept, older ones that
   * ended are deleted.
   */
  @operationId("createUpgradeRequest")
  @post
  create(
    ...ClusterPath,
    ...IdempotencyKeyHeader,
    @bodyRoot request: UpgradeRequestCreate,
  ):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse
    | UpgradeCreateRefusedResponse;

  /** List the cluster's upgrade requests, newest first by default. */
  @operationId("listUpgradeRequests")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: UpgradeRequestSort = UpgradeRequestSort.createdAtDesc,
    @query(#{ explode: true }) state?: UpgradeRequestState[],
  ): PageResponse<UpgradeRequest> | CommonErrors | ProblemResponse<404>;

  /** Read one upgrade request. */
  @operationId("getUpgradeRequest")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>;

  /**
   * Cancel an upgrade request. One that was not given to the agent (pending) ends canceled at once;
   * one that was given to it (sent, running or paused) is marked cancelRequested and ends when the
   * agent reports that it stopped. Canceling a canceled request, also a second time, returns it;
   * one that ended otherwise gets 409. A Terraform provider models its destroy as a cancel.
   */
  @operationId("cancelUpgradeRequest")
  @post
  @route("/{id}/cancel")
  cancel(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse;

  /**
   * Resume a paused upgrade request: it goes back to running, and the agent takes the next worker
   * (after the first worker's pause) or the next step (in step mode: exactly one, then it pauses
   * again) when it next asks for its requests, in the session the request was given to. If that
   * session is gone, a later session of the agent takes the request over, finishes a step it finds
   * begun and pauses again before the next one, so that the resume may have to be given again.
   * Any request that is not paused, or that a caller asked to cancel, gets 409 notPaused and stays as
   * it is. A request paused for a held drain (pausedFor drainHeld) tries its held machines again; the body
   * may pick pods of their holds to delete (409 podNotHeld for any other, agentCannotDeletePods for an
   * agent that does not delete); the picks are kept in podDeletions and the audit log.
   */
  @operationId("resumeUpgradeRequest")
  @post
  @route("/{id}/resume")
  resume(...ClusterPath, @path id: string, @bodyRoot body?: UpgradeResume):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse;

  /**
   * Delete pods past their disruption budgets now, while the running request waits for them
   * (machines[].heldUntil), without waiting for the pause. Each pod must be one of the holds of a
   * machine whose takesPicks is true. The agent takes the picks at its next look, some seconds later:
   * before the machine's cordon it ends the wait and drains the node (kind talos: after the install,
   * which takes minutes), and the drain deletes each picked pod by its UID, with its own grace
   * period, never by force; every other pod is evicted as before. A pod that was replaced meanwhile
   * is not deleted. What the pods serve may stop until their controllers make them again. The picks
   * are kept in podDeletions and in the audit log; the same picks sent again in the same wait change
   * nothing. A request that ended gets 409 ended; one a caller asked to cancel, 409 cancelRequested;
   * a paused one, or a pod it does not wait for, 409 podNotHeld; an agent that does not take picks
   * during the wait, 409 agentCannotDeletePods.
   */
  @operationId("deleteHeldPods")
  @post
  @route("/{id}/delete-held-pods")
  deleteHeldPods(...ClusterPath, @path id: string, @bodyRoot picks: HeldPodPicks):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse;

  /**
   * Pause an upgrade request after its current step: the request goes to step mode
   * (pauseAfterEachStep). A step the agent is on, or begins before the pause reaches it, ends
   * whole, its node given back, and then the request pauses; a request no agent runs yet pauses
   * after its first step. From then on it pauses after each step until a caller runs it without
   * pauses. A request in step mode already is returned as it is. A request that ended gets 409
   * ended; one a caller asked to cancel, 409 cancelRequested; one whose agent has not said in its
   * session that it runs upgrades in steps, 409 agentCannotStep.
   */
  @operationId("pauseUpgradeRequest")
  @post
  @route("/{id}/pause")
  pause(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse;

  /**
   * Run the rest of an upgrade request without pauses: step mode ends (pauseAfterEachStep false),
   * the pause after the first worker no longer comes (runsWithoutPauses), and a paused request goes
   * back to running as a resume takes it. A request that runs without pauses already is returned as
   * it is. A request that ended gets 409 ended; one a caller asked to cancel, 409 cancelRequested;
   * one that is not paused and whose agent has not said in its session that it runs upgrades in
   * steps, 409 agentCannotStep.
   */
  @operationId("runUpgradeRequestWithoutPauses")
  @post
  @route("/{id}/run-without-pauses")
  runWithoutPauses(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse;
}

// ---------------------------------------------------------------------------
// Upgrade targets: the Talos or Kubernetes versions an upgrade request may
// name for a cluster, with what the hub can check of each before a request
// is made.

/** Where the hub read the list of versions (the name is older than kind kubernetes; it serves both kinds). */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #["TalosVersionSourceFactory", "TalosVersionSourceFile", "TalosVersionSourceRelease"]
)
enum TalosVersionSource {
  /** Kind talos: the image factory's list of versions (the hub's talos-factory-url), read by the hub and kept for an hour. */
  factory,

  /** A file the hub's operator gave it (talos-versions-file), for a hub with no way to the factory or the Kubernetes project's markers. */
  file,

  /**
   * Kind kubernetes: the Kubernetes project's published release markers (the hub's
   * kubernetes-release-url, `stable-<major>.<minor>.txt` under it), one per minor, each the newest
   * stable patch of its minor, which lists that patch and every earlier one of the minor; read by the
   * hub and kept for an hour.
   */
  release,
}

/** How a version stands to the versions the cluster's machines run now: of Talos (kind talos) or of Kubernetes (kind kubernetes, the lowest of every kubelet and of the control plane's components). */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["UpgradeRelationPatch", "UpgradeRelationNextMinor", "UpgradeRelationOther"])
enum UpgradeRelation {
  /** A newer patch of the minor version of the oldest version a machine runs. */
  patch,

  /** A version of the next minor after that of the oldest version a machine runs. */
  nextMinor,

  /** Any other: a minor further on, another major, or no machine's version is known. */
  other,
}

/** The outcome of one check of an upgrade target. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #["UpgradeCheckPass", "UpgradeCheckWarn", "UpgradeCheckFail", "UpgradeCheckUnknown"]
)
enum UpgradeCheckResult {
  /** The check holds. */
  pass,

  /** The check holds, with a risk the reason names: a request may still be made. */
  warn,

  /**
   * The check does not hold for at least one machine of the cluster (path, kubernetes), or for the
   * cluster (etcd, agent, open): a request naming this version would be refused, by the hub or by the
   * agent before it changes any machine.
   */
  fail,

  /** The hub cannot tell: the reason says what it lacks. */
  `unknown`,
}

/** Why a check of an upgrade target has its result: one word of a closed list, never a text of Talos. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "UpgradeCheckReasonSupported",
    "UpgradeCheckReasonNotSupported",
    "UpgradeCheckReasonTargetUnknown",
    "UpgradeCheckReasonMachineVersionUnknown",
    "UpgradeCheckReasonNoMachines",
    "UpgradeCheckReasonKubernetesUnknown",
    "UpgradeCheckReasonHealthy",
    "UpgradeCheckReasonOneControlPlane",
    "UpgradeCheckReasonTwoControlPlanes",
    "UpgradeCheckReasonMemberUnhealthy",
    "UpgradeCheckReasonMemberUnknown",
    "UpgradeCheckReasonLearner",
    "UpgradeCheckReasonMembersNotControlPlanes",
    "UpgradeCheckReasonNotReported",
    "UpgradeCheckReasonRunsUpgrades",
    "UpgradeCheckReasonApplyOff",
    "UpgradeCheckReasonAgentObserves",
    "UpgradeCheckReasonAgentCannotUpgrade",
    "UpgradeCheckReasonNothingOpen",
    "UpgradeCheckReasonUpgradeOpen",
    "UpgradeCheckReasonApplyOpen",
    "UpgradeCheckReasonAgentUpdateOpen",
    "UpgradeCheckReasonWouldDowngrade",
    "UpgradeCheckReasonViewNotCurrent",
    "UpgradeCheckReasonSkipsMinor",
    "UpgradeCheckReasonAgentCannotUpgradeKubernetes",
    "UpgradeCheckReasonNoBudgetHolds",
    "UpgradeCheckReasonBudgetsHold",
    "UpgradeCheckReasonBudgetsUnread",
    "UpgradeCheckReasonNoPinnedPods",
    "UpgradeCheckReasonPodsPinned",
    "UpgradeCheckReasonPinnedUnread",
    "UpgradeCheckReasonPinnedDenied",
    "UpgradeCheckReasonPodsPinnedNotAll",
    "UpgradeCheckReasonTalosTooOld",
    "UpgradeCheckReasonAgentFormMove"
  ]
)
enum UpgradeCheckReason {
  /**
   * path, kubernetes: Talos's tables support it for every machine. For kind kubernetes, path: the step
   * from the lowest Kubernetes a machine runs is to the same or the next minor.
   */
  supported,

  /**
   * path: Talos's tables do not support the step from the version of some machines; kubernetes: the
   * Kubernetes some machines run, their kubelet or the components of the control planes, is not
   * supported by the version (kind talos), or the Talos some machines run does not support this
   * Kubernetes (kind kubernetes). machines counts them.
   */
  notSupported,

  /**
   * path, kubernetes: the version is newer than the Talos tables this hub was built with know (kind
   * talos), or the Talos some machines run is (kind kubernetes; machines counts them): a newer minosd
   * is needed. The agent of this one refuses such a request, so path (kind talos) and kubernetes
   * (kind kubernetes) fail with it; kubernetes of kind talos is unknown with it.
   */
  targetUnknown,

  /** path (kind talos), kubernetes (kind kubernetes): the Talos version of some machines is not known (not reported, or not a version). machines counts them. */
  machineVersionUnknown,

  /** path, kubernetes: the hub knows no machine of the cluster yet. */
  noMachines,

  /**
   * kubernetes (kind talos), path (kind kubernetes): the Kubernetes version of some machines is not
   * known (their kubelet's image says none), or the versions of the control plane's components are
   * not (every control plane is counted), or the view names no control plane (every machine is
   * counted then: the apiserver's version cannot be told). machines counts them.
   */
  kubernetesUnknown,

  /** etcd: every member is healthy (its etcd knows a leader and reports no error, its service runs healthy) and voting, one member per control plane. */
  healthy,

  /** etcd: as healthy, on one control plane: the cluster's Kubernetes API is down while it reboots, or while its apiserver restarts (kind kubernetes). */
  oneControlPlane,

  /**
   * etcd: as healthy, on two control planes: etcd loses its quorum while one of them reboots, and a
   * request must allow it (allowTwoControlPlanes). Kind talos only: an upgrade of Kubernetes reboots
   * no machine, and two control planes pass as healthy.
   */
  twoControlPlanes,

  /** etcd: a member is not healthy. machines counts those members. */
  memberUnhealthy,

  /** etcd: the health of a member is not known (not read, or no control plane speaks for it). machines counts those members. */
  memberUnknown,

  /** etcd: a member is a learner, not voting yet. */
  learner,

  /** etcd: the members are not one per control plane. */
  membersNotControlPlanes,

  /** etcd: the cluster's view has no control plane or no etcd member yet. */
  notReported,

  /** agent: the cluster's agent is in the manage mode and said in its session that it runs upgrade requests, and the cluster's setting apply is onRequest. */
  runsUpgrades,

  /** agent: the cluster's setting apply is report: the hub takes no upgrade request for it. */
  applyOff,

  /** agent: the cluster's agent observes, or has not said its mode. */
  agentObserves,

  /** agent: the cluster's agent has not said in its session that it runs upgrade requests. */
  agentCannotUpgrade,

  /** open: no apply request, agent update or upgrade request of the cluster is unfinished. */
  nothingOpen,

  /** open: an upgrade request of the cluster is unfinished. */
  upgradeOpen,

  /** open: an apply request of the cluster is unfinished. */
  applyOpen,

  /** open: an agent update of the cluster is unfinished. */
  agentUpdateOpen,

  /** path: some machines run a newer version than this one, which would take them back. machines counts them. */
  wouldDowngrade,

  /**
   * path, kubernetes, etcd: the cluster's agent does not report now (the attachment is stale,
   * disconnected, detached or pending): the view is of an earlier time, observedAt, and the hub does
   * not judge the cluster by it. path of kind kubernetes also: the view was not read since the last
   * Talos upgrade ended.
   */
  viewNotCurrent,

  /** path, kind kubernetes: the version is more than one minor after the lowest Kubernetes a machine runs: one minor at a time. */
  skipsMinor,

  /** agent, kind kubernetes: the cluster's agent runs upgrade requests and has not said in its session that it runs upgrades of Kubernetes. */
  agentCannotUpgradeKubernetes,

  /** budgets: the agent's last report names no disruption budget that holds a pod now. */
  noBudgetHolds,

  /**
   * budgets: disruption budgets hold pods now (budgetHolds names them): a request pauses before the
   * drain of each such machine until the budget lets the pod go or a caller picks the pod to
   * delete. machines says how many machines. When the agent could not read every machine, the list
   * may not be all, and disruptionBudgets stays in notChecked.
   */
  budgetsHold,

  /**
   * budgets: not known: the cluster's agent does not report budgets (an observe agent, or one of an
   * earlier release), its last reading failed, or the view is of an earlier session of the agent.
   */
  budgetsUnread,

  /** volumes: the agent's last report names no pod whose volume only its node can mount. */
  noPinnedPods,

  /**
   * volumes: pods use volumes only their node can mount (pinnedPods names them). A drain of such a
   * machine evicts them, and they wait Pending until the node is back; a budget that counts them
   * may then hold the drain. A request without a drain leaves them in place. machines says how many
   * machines.
   */
  podsPinned,

  /**
   * volumes: not known: the cluster's agent does not report them (an observe agent, or one of an
   * earlier release), its last reading failed, or the view is of an earlier session of the agent.
   */
  pinnedUnread,

  /** volumes: not known: the agent's account may not list volumes and claims; `minosctl manage on` of this release gives the right. */
  pinnedDenied,

  /**
   * volumes: as podsPinned for the machines pinnedPods names, from a reading that was not whole:
   * other machines may have such pods too.
   */
  podsPinnedNotAll,

  /**
   * path (kind talos), kubernetes (kind kubernetes): some machines run a Talos before 1.13, which
   * minosd upgrades neither itself nor the Kubernetes of: talosctl brings them to 1.13 first.
   * machines counts them.
   */
  talosTooOld,

  /**
   * path (kind talos): the version is of Talos 1.15 or later and the cluster's agent runs in a
   * Kubernetes Deployment, or the hub cannot tell that it does not. minosd takes no cluster of that
   * form to 1.15 and moves no agent to another form: the owner detaches the cluster, upgrades Talos
   * with talosctl, and attaches it again with a minosctl that attaches on 1.15. Said before the others.
   */
  agentFormMove,
}

/** One check of an upgrade target. */
model UpgradeCheck {
  result: UpgradeCheckResult;
  reason: UpgradeCheckReason;

  /** How many machines (for etcd, members) the reason is about, where the reason says so. */
  @minValue(0)
  machines?: int32;
}

/**
 * The checks the hub makes of an upgrade target from what it holds: the cluster's view as the
 * agent last reported it, and its own records. The agent checks path, Kubernetes and etcd again
 * before it changes any machine, and etcd again before each control plane. The same five checks
 * stand for both kinds; path and kubernetes read as their fields say per kind.
 */
model UpgradeTargetChecks {
  /**
   * Kind talos: the step from each machine's Talos version to this one, by the tables of the Talos
   * machinery this hub was built with. Kind kubernetes: the step from the lowest Kubernetes a machine
   * runs (every kubelet, and the control plane's apiserver, controller manager and scheduler) to
   * this one: the same or the next minor, never older than any of them.
   */
  path: UpgradeCheck;

  /**
   * Kind talos: the Kubernetes each machine runs (its kubelet's version), supported by this version,
   * by the same tables. Kind kubernetes: this version supported by the Talos each machine runs, by
   * the same tables.
   */
  kubernetes: UpgradeCheck;

  /** The cluster's etcd as its view shows it. The same for every version. */
  etcd: UpgradeCheck;

  /** The cluster's agent and setting take an upgrade request. The same for every version. */
  agent: UpgradeCheck;

  /** Nothing else runs on the cluster: one apply request, agent update or upgrade request at a time. The same for every version. */
  open: UpgradeCheck;
}

/** A version an upgrade request may name for the cluster: of Talos or of Kubernetes, as the read's kind says. */
model UpgradeTarget {
  /** The version as a request names it (`v1.14.7`, `v1.37.2`). Never a pre-release. */
  @maxLength(64)
  version: string;

  relation: UpgradeRelation;

  /** The newest version of its minor in the list. */
  newestPatch: boolean;

  checks: UpgradeTargetChecks;

  /**
   * When the path check fails with skipsMinor or notSupported: the newest version of the list older
   * than this one whose path check passes, the first step on the way to it. Absent otherwise, and
   * when the list has no such version.
   */
  @maxLength(64)
  via?: string;
}

/** What the hub does not check before a request, and the agent checks when it runs one. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "UpgradeNotCheckedInstaller",
    "UpgradeNotCheckedDisruptionBudgets",
    "UpgradeNotCheckedRemovedApis",
    "UpgradeNotCheckedRemovedFlags",
    "UpgradeNotCheckedImageSignatures"
  ]
)
enum UpgradeNotChecked {
  /**
   * The installer image of each machine (from its own schematic, or the schematic the request
   * names, whose content the agent reads from the factory and takes only when it holds official
   * system extensions alone) and its signature: the agent resolves and verifies them for the whole
   * request before it changes any machine, and refuses the request (refused, signatureRefused)
   * when one fails.
   */
  installer,

  /**
   * Disruption budgets that would block a drain, when the agent did not report them (an observe
   * agent, or one of an earlier release); otherwise see budgets. The agent reads them again before
   * each machine.
   */
  disruptionBudgets,

  /**
   * Kind kubernetes: objects of API versions that a minor step removes. The agent counts them before
   * it changes any machine, with the checks of `talosctl upgrade-k8s`, and refuses the request
   * (refused, `refusedBecause` removedApisInUse) when one exists. A patch step removes none. An
   * agent of an earlier release does not check them.
   */
  removedApis,

  /**
   * Kind kubernetes: flags, feature gates and admission plugins of the control plane's components,
   * and flags of the kubelets, that a minor step removes. The agent reads them from every machine
   * before it changes any, with the checks of `talosctl upgrade-k8s`, and refuses the request
   * (refused, `refusedBecause` removedFlagsInUse or removedKubeletFlagsInUse) when one is used. A
   * patch step removes none. An agent of an earlier release does not check them.
   */
  removedFlags,

  /**
   * Kind kubernetes: the signatures of the Kubernetes images the request sets, and of the
   * kube-proxy image of every control plane the manifests sync may read. The agent checks them
   * before any machine changes: each image of its own repository on registry.k8s.io or
   * ghcr.io/siderolabs/kubelet, its tag resolved to a digest signed by the Kubernetes release's
   * identity (registry.k8s.io) or Sidero Labs' (the kubelet), and refuses the request otherwise.
   */
  imageSignatures,
}

/**
 * The versions an upgrade request of a kind may name for a cluster, newest first, each with the
 * checks the hub can make of it now. Made at each read from the list of versions the hub holds and
 * from what it holds of the cluster; nothing is asked of the cluster.
 */
model UpgradeTargets {
  clusterId: string;

  /** The kind of upgrade the versions are for, as the read asked. */
  kind: UpgradeKind;

  source: TalosVersionSource;

  /** When the hub read its list from the factory or the Kubernetes markers (the oldest of the markers read), or when the file was last changed. */
  listedAt: utcDateTime;

  /** The hub could not read the list again after an hour, or the file again after it changed: this is its last good copy. */
  stale: boolean;

  /** When the cluster's view the checks read was reported by its agent; absent when it never reported. */
  observedAt?: utcDateTime;

  /**
   * The disruption budgets that hold a pod now, as the agent's last report read them; the same for
   * every version. warn with budgetsHold names them in budgetHolds; unknown with budgetsUnread when
   * they are not known.
   */
  budgets: UpgradeCheck;

  /** With budgetsHold: per machine, the pods held (at most 32 each), in the order of the cluster's machines. */
  @maxItems(256)
  budgetHolds?: MachineDrainHolds[];

  /**
   * The pods a drain cannot move, as the agent's last report read them; the same for every version.
   * warn with podsPinned names them in pinnedPods; warn with podsPinnedNotAll names those read when
   * the reading was not whole; unknown with pinnedUnread when they are not known, and with
   * pinnedDenied when the agent's account may not list volumes or claims.
   */
  volumes: UpgradeCheck;

  /** With podsPinned or podsPinnedNotAll: per machine, the pods (at most 32 each), in the order of the cluster's machines. */
  @maxItems(256)
  pinnedPods?: MachinePinnedPods[];

  /** More versions qualified than the 100 listed: the oldest were left out. */
  truncated: boolean;

  /**
   * Kind talos: the stable versions of the list newer than the oldest Talos version a machine of the
   * cluster runs (every stable version of the list when no machine's version is known), newest first,
   * at most 100 (truncated says when more qualified). Kind kubernetes: every stable version of the list newer
   * than the lowest Kubernetes a machine runs, newest first, at most 100; with the release markers,
   * every patch of that minor and of the five after it that have a stable release; none when no
   * machine's Kubernetes is known. A version a request may not name now is listed with the check
   * that fails: path (wouldDowngrade, skipsMinor, notSupported) with via where there is a step on
   * the way, or kubernetes. Empty when every machine runs the newest. Pre-releases are left out: a request names one with allowPreRelease.
   */
  @maxItems(100)
  versions: UpgradeTarget[];

  /**
   * What the hub does not check, so that a client says so instead of showing them as passed: for
   * kind talos installer and disruptionBudgets; for kind kubernetes removedApis, removedFlags,
   * imageSignatures and disruptionBudgets (the agent checks them; removed APIs and flags on a minor
   * step).
   */
  notChecked: UpgradeNotChecked[];

  /**
   * The cluster's agent answers a check of a version before a request for it (createUpgradeCheck), and
   * takes acceptedFindings and bootstrapManifests leave. False for an agent of an earlier release, or one
   * that runs no upgrade requests now.
   */
  agentChecks: boolean;
}

/** Why the hub has no list of versions of the kind read (502). */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["VersionListNoSource", "VersionListUnreadable"])
enum VersionListUnavailable {
  /**
   * Kind talos: the hub was given neither talos-factory-url nor talos-versions-file. Kind
   * kubernetes: neither kubernetes-release-url nor a talos-versions-file with a list of Kubernetes
   * versions.
   */
  noSource,

  /**
   * The hub could not read the factory's list (it did not answer, or answered no list with a stable
   * version), or a Kubernetes release marker it needed (it did not answer, or answered no stable
   * version of its minor), and holds no earlier copy.
   */
  unreadable,
}

/**
 * Problem details of a read of upgrade targets the hub cannot answer because it has no list of
 * versions of the kind read (502): versionList says why, so that a client tells it from a 502 of a proxy in front.
 */
model UpgradeTargetsProblem {
  ...Problem;
  versionList: VersionListUnavailable;
}

/** The hub has no list of versions of the kind read. */
@error
model UpgradeTargetsUnavailableResponse {
  @statusCode statusCode: 502;
  @header contentType: "application/problem+json";
  @body body: UpgradeTargetsProblem;
}

@route("/upgrade-requests")
@tag("Upgrade requests")
interface FleetUpgradeRequests {
  /**
   * List the upgrade requests of every cluster the caller may read, newest first by default: the
   * same requests as each cluster's own list, read with the same rule as the list of clusters (a
   * role on the fleet, on the cluster, or on clusters by their labels). A caller who may read no
   * cluster of a request does not see it. Read-only: a request is made, read and canceled under its
   * cluster.
   */
  @operationId("listFleetUpgradeRequests")
  @get
  list(
    ...PageParams,
    @query sort?: UpgradeRequestSort = UpgradeRequestSort.createdAtDesc,
    @query(#{ explode: true }) state?: UpgradeRequestState[],
  ): PageResponse<UpgradeRequest> | CommonErrors;
}

@route("/clusters/{clusterId}/upgrade-targets")
@tag("Upgrade requests")
interface UpgradeTargetsRead {
  /**
   * Read the versions an upgrade request of a kind may name for the cluster (Talos by default), with
   * what the hub checks of each: the path from every machine's version, the Kubernetes the machines
   * run (kind talos) or the Talos that must support it (kind kubernetes), etcd, the agent and what is
   * open. A version that passes every check can still be refused by the agent, which checks again
   * before it changes any machine; notChecked says what the hub does not check. 502 with an
   * UpgradeTargetsProblem when the hub has no list of versions of the kind: it was given no source,
   * or it could not read it and holds no earlier copy.
   */
  @operationId("getUpgradeTargets")
  @get
  get(
    ...ClusterPath,

    /** The kind of upgrade whose versions are read. */
    @query kind?: UpgradeKind = UpgradeKind.talos,
  ): {
    @statusCode statusCode: 200;
    @body body: UpgradeTargets;
  } | CommonErrors | ProblemResponse<404> | UpgradeTargetsUnavailableResponse;
}
