// Apply requests: the owner asks the agent of a cluster to apply the
// cluster's intent. The agent does it only in the manage mode, which the
// owner sets in the cluster; the hub's per-cluster setting `apply` must
// allow requests too. What comes back is a state per machine from closed
// lists, never a configuration or a text of Talos.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** Where an apply request is. */
// The Go names say whose values they are: pending, running and failed are also states of operations.
@extension(
  "x-enum-varnames",
  #[
    "ApplyPending",
    "ApplySent",
    "ApplyRunning",
    "ApplyDone",
    "ApplyFailed",
    "ApplyCanceled"
  ]
)
enum ApplyRequestState {
  /** Created; the cluster's agent has not taken it yet. */
  pending,

  /** Given to the cluster's agent, which has not said yet that it runs it. */
  sent,

  /** The agent runs it: control planes one at a time, workers one at a time or in batches. */
  running,

  /** Every machine was confirmed or already met the intent. Final. */
  done,

  /** It ended without every machine confirmed, or the hub lost the agent; reason says why. Final. */
  failed,

  /** Canceled by a caller before it ended; machines not reached were not touched. Final. */
  canceled,
}

/** Why an apply request is failed or canceled. */
// The Go names say whose values they are: several are also reasons of machines or conflicts.
@extension(
  "x-enum-varnames",
  #[
    "ApplyReasonMachineNotConfirmed",
    "ApplyReasonUnreachable",
    "ApplyReasonMembersUnknown",
    "ApplyReasonTooManyMachines",
    "ApplyReasonBusy",
    "ApplyReasonUnexpected",
    "ApplyReasonIntentChanged",
    "ApplyReasonIntentRefused",
    "ApplyReasonIntentUnreadable",
    "ApplyReasonAgentObserves",
    "ApplyReasonNotTaken",
    "ApplyReasonAgentLost",
    "ApplyReasonCanceled",
    "ApplyReasonChosenMachineGone",
    "ApplyReasonAgentCannotChoose",
    "ApplyReasonAgentCannotLayer",
    "ApplyReasonAgentCannotRemove",
    "ApplyReasonMachineLayerUnresolved",
    "ApplyReasonAgentCannotBatch",
    "ApplyReasonAgentCannotCheckReads"
  ]
)
enum ApplyRequestReason {
  /** A machine did not end confirmed and the rollout stopped there: see the machines. */
  machineNotConfirmed,

  /** The agent refused the rollout before it read any machine: it could not reach the Talos API. */
  unreachable,

  /**
   * The agent refused the rollout: it could not read the cluster's members, or could not name one;
   * or, for an intent saved from a cluster description, the request chose no machine, or a chosen
   * machine is held by no described machine alone when the agent read the keys again.
   */
  membersUnknown,

  /** The agent refused the rollout: the cluster has more machines than one rollout takes. */
  tooManyMachines,

  /** The agent refused the rollout: another rollout runs in it. */
  busy,

  /** The rollout ended unexpectedly in the agent; nothing of why leaves it. */
  unexpected,

  /**
   * The intent changed (or was deleted) after the request was made: a new request names the new
   * version. A run it stopped keeps the machines it had confirmed; one under its try then returns
   * to its configuration from before (its reason is canceled).
   */
  intentChanged,

  /** This hub refuses the stored intent (it was saved before the hub learned to refuse it) and gives it to no agent. */
  intentRefused,

  /** The agent could not read the intent's paths. */
  intentUnreadable,

  /** The cluster's agent observes: it says so in its session, and runs nothing. */
  agentObserves,

  /** The cluster's agent did not take the request within ten minutes. Nothing was changed by it. */
  notTaken,

  /**
   * The hub has not heard of the request from the agent for ten minutes while it was sent or
   * running: the link dropped, the agent's pod changed or the hub lost it. What the agent did is
   * what the machines say; a machine under a try that was not confirmed returns to its
   * configuration from before when its window ends.
   */
  agentLost,

  /** A caller canceled it. */
  canceled,

  /**
   * The agent refused the rollout before it changed any machine: a chosen machine is not a member
   * of the cluster now, or is no longer known by that address. A new request names the machines
   * again.
   */
  chosenMachineGone,

  /**
   * The request names chosen machines and the cluster's agent did not say in its session that it
   * takes such a request (an agent of an earlier version, or one whose session began before this
   * hub learned to ask): nothing was given to it.
   */
  agentCannotChoose,

  /**
   * The intent has targeted layers, a layer that names its machine by keys, or described machines
   * (an intent saved from a cluster description), and the cluster's agent did not say in its session
   * that it takes them (an agent of an earlier version, or one whose session began before this hub
   * learned to ask): nothing was given to it, so that the text is never applied without its layers
   * and never to a machine no described machine holds.
   */
  agentCannotLayer,

  /**
   * The intent has removals (the revert of an apply) and the cluster's agent did not say in its
   * session that it takes them (an agent of an earlier version, or one whose session began before
   * this hub learned to ask): nothing was given to it, so that the rest is never applied without
   * them.
   */
  agentCannotRemove,

  /**
   * A targeted layer of the intent is for a machine the hub cannot name now by the address the
   * agent knows it by (the machine left the cluster's view, or its address changed), or names its
   * machine by keys that match no machine, several, or that the agent has not matched; or a chosen
   * machine is held by no described machine of an intent saved from a cluster description: nothing
   * was given to the agent, so that a layer is never left out of a rollout. The owner replaces or
   * deletes the layer, or describes the machine.
   */
  machineLayerUnresolved,

  /**
   * The request takes workers in batches and the cluster's agent did not say in its session that
   * it takes such a request (an agent of an earlier version, or one whose session began before
   * this hub learned to ask): nothing was given to it.
   */
  agentCannotBatch,

  /**
   * The request is bound to a config import (configImportId) and the cluster's agent did not say in
   * its session that it checks a machine against its read before changing it (an agent of an
   * earlier version, rolled back in the cluster): nothing was given to it.
   */
  agentCannotCheckReads,
}

/** Where a machine is in a rollout, as the agent says. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "MachineApplyPending",
    "MachineApplyApplying",
    "MachineApplyConfirmed",
    "MachineApplyRolledBack",
    "MachineApplyRefused",
    "MachineApplySkipped",
    "MachineApplyFailed",
    "MachineApplyNotChosen"
  ]
)
enum MachineApplyState {
  /** Not reached yet. */
  pending,

  /** The configuration was sent in Talos's try mode; the gates are watched. In a request that has ended: last reported so. */
  applying,

  /** Kept by the machine and read back equal. */
  confirmed,

  /**
   * The try was not confirmed and the machine was seen holding its configuration from before. When
   * another session of the agent took the rollout over and found the try gone, the reason may be one
   * that says nothing was sent to the machine: it says why the machine was not tried again.
   */
  rolledBack,

  /** Nothing was sent to the machine. */
  refused,

  /** Not touched: the rollout stopped before it. */
  skipped,

  /**
   * Something was sent and the agent cannot say the machine is where it should be: its
   * configuration is neither the confirmed one nor the one from before, or could not be read.
   */
  failed,

  /** Not part of this request: it names other machines. The machine was not read for a change and nothing was sent to it. */
  notChosen,
}

/** Why a machine is in its state: one of a fixed list, never a text of Talos. */
// The Go names say whose values they are: several are also states of the intent or reasons of a request.
@extension(
  "x-enum-varnames",
  #[
    "MachineApplyReasonLineNotManaged",
    "MachineApplyReasonConfigUnreadable",
    "MachineApplyReasonConfigTooLarge",
    "MachineApplyReasonRedactionMarker",
    "MachineApplyReasonNotJudged",
    "MachineApplyReasonIntentInvalid",
    "MachineApplyReasonNoChange",
    "MachineApplyReasonFieldNotLive",
    "MachineApplyReasonFieldLocksOut",
    "MachineApplyReasonFieldDeniedByTalos",
    "MachineApplyReasonSecretField",
    "MachineApplyReasonResultNotMatched",
    "MachineApplyReasonUnexpected",
    "MachineApplyReasonUnreachable",
    "MachineApplyReasonNotHealthyBefore",
    "MachineApplyReasonChangedSincePatched",
    "MachineApplyReasonEventNotWritten",
    "MachineApplyReasonApplyLocked",
    "MachineApplyReasonTalosRefused",
    "MachineApplyReasonTryPending",
    "MachineApplyReasonGracePeriodTooLong",
    "MachineApplyReasonGatesFailed",
    "MachineApplyReasonWindowExpired",
    "MachineApplyReasonConfirmFailed",
    "MachineApplyReasonAnswerLost",
    "MachineApplyReasonRollbackNotSeen",
    "MachineApplyReasonOverwritten",
    "MachineApplyReasonReadBackFailed",
    "MachineApplyReasonHalted",
    "MachineApplyReasonCanceled",
    "MachineApplyReasonControlPlanesUnhealthy",
    "MachineApplyReasonPreviousUnhealthy",
    "MachineApplyReasonLabelsUnknown",
    "MachineApplyReasonWarningNotAcknowledged",
    "MachineApplyReasonTaintOnWorker",
    "MachineApplyReasonDocumentNotShown",
    "MachineApplyReasonKeptValueMoved",
    "MachineApplyReasonChangedSinceCompared",
    "MachineApplyReasonChangedSinceShown"
  ]
)
enum MachineApplyReason {
  lineNotManaged,
  configUnreadable,
  configTooLarge,
  redactionMarker,
  notJudged,
  intentInvalid,

  /** The machine already meets the intent. Not a failure. */
  noChange,

  fieldNotLive,
  fieldLocksOut,
  fieldDeniedByTalos,
  secretField,
  resultNotMatched,
  unexpected,
  unreachable,
  notHealthyBefore,
  changedSincePatched,
  eventNotWritten,
  applyLocked,
  talosRefused,
  tryPending,

  /**
   * The controller manager's node-monitor-grace-period or node-monitor-period, as a control plane's
   * configuration gives it, is longer than ten minutes: the agent would have to keep the try that
   * long before it could judge the machine. Nothing was sent to the machine.
   */
  gracePeriodTooLong,

  gatesFailed,
  windowExpired,
  confirmFailed,
  answerLost,
  rollbackNotSeen,
  overwritten,
  readBackFailed,
  halted,
  canceled,

  /**
   * A control plane does not pass its checks. A skipped machine was not reached. A rolledBack one
   * was under a try when another session of the agent took the rollout over: the change was not
   * kept, and the machine holds its configuration from before.
   */
  controlPlanesUnhealthy,

  previousUnhealthy,

  /**
   * The intent has a layer for node labels and the machine's node labels could not be read before
   * the rollout began or was taken over: the agent cannot tell whether the layer reaches it, and
   * the rollout begins no machine. To a refused machine nothing was sent. A failed one had been sent
   * its try by an earlier session of the agent: it may hold the change, under its try or kept.
   */
  labelsUnknown,

  /**
   * The machine's change carries a warning (ApplyWarning) the request did not acknowledge: the agent
   * judged what it would change on this machine and found a risk the hub did not name. Nothing was
   * sent to the machine.
   */
  warningNotAcknowledged,

  /**
   * The change sets or changes a taint of a worker. Talos writes a worker's Node with the kubelet's
   * own credentials, which Kubernetes (NodeRestriction) never lets change taints: the update would
   * fail whole, the labels of the same change with it. Nothing was sent to the machine. Taint
   * workers with kubectl.
   */
  taintOnWorker,

  /**
   * An intent of the whole form: the change would add or remove a document the comparison the request
   * was judged on did not name. Nothing was sent to the machine.
   */
  documentNotShown,

  /**
   * An intent of the whole form: a value the machine keeps (`!kept`) is inside a list item that the
   * text moves or changes, and the agent cannot tell which item of the machine's list it belongs to.
   * Nothing was sent to the machine. Keep the item as the machine has it, or give the list items a
   * key Talos names them by.
   */
  keptValueMoved,

  /**
   * The machine no longer differs from the intent as the comparison the request was judged on said:
   * its configuration changed since, or a value did at a path that differed already, or the
   * agent can no longer tell (its digest key is gone or another). Nothing was sent to the machine.
   * Wait for the next comparison and make a new request.
   */
  changedSinceCompared,

  /**
   * A request made after a config import (configImportId): the machine's configuration, read again
   * by the agent right before it would change it, is no longer the one the import read and the
   * preview showed, or the cluster's digest key changed since. Nothing was sent to the machine.
   * Import again, look at the preview, and make a new request.
   */
  changedSinceShown,
}

/** One step of the agent's own log of a machine. */
@extension(
  "x-enum-varnames",
  #[
    "ApplyStepPlanned",
    "ApplyStepChecksBefore",
    "ApplyStepReadConfig",
    "ApplyStepBuilt",
    "ApplyStepReadAgain",
    "ApplyStepSentTry",
    "ApplyStepSettled",
    "ApplyStepNodeShows",
    "ApplyStepChecksAfter",
    "ApplyStepKept",
    "ApplyStepRolledBack"
  ]
)
enum ApplyStepKind {
  /** The machine was judged before any machine was changed: what reaches it, its configuration read and the change built. */
  planned,

  /** The health gates read before the machine was begun. */
  checksBefore,

  /** The machine's configuration read, with no try pending on it. */
  readConfig,

  /** The change built on that configuration; `paths` are the intent's paths it changes. */
  built,

  /** The control planes' settings read and the machine's configuration read again, unchanged. */
  readAgain,

  /** The change sent in Talos's try mode; `seconds` is its window. */
  sentTry,

  /** The wait after the try before the first gate; `seconds` is its length. */
  settled,

  /**
   * Instead of `settled`, for a change of node labels and annotations only (which restarts no
   * kubelet): the wait until the machine's Node shows the change, at most 30 seconds; `seconds` is
   * how long after the try it was seen, or given up (then failed, with the gate nodeNotShown).
   */
  nodeShows,

  /** The health gates after the try. */
  checksAfter,

  /** The change applied to be kept, and read back equal. */
  kept,

  /** The machine read until it held its configuration from before (done), or the agent gave up (failed). */
  rolledBack,
}

/** How a step of a machine's log ended. */
@extension("x-enum-varnames", #["ApplyStepDone", "ApplyStepFailed", "ApplyStepSkipped"])
enum ApplyStepOutcome {
  done,
  failed,
  skipped,
}

/** The health gate that did not pass in a step's check. */
@extension(
  "x-enum-varnames",
  #[
    "ApplyGateMachineUnreachable",
    "ApplyGateMachineNotRunning",
    "ApplyGateMachineNotReady",
    "ApplyGateKubeletNotReady",
    "ApplyGateKubeletUnhealthy",
    "ApplyGateEtcdUnhealthy",
    "ApplyGateEtcdMembersWrong",
    "ApplyGateEtcdMemberUnhealthy",
    "ApplyGateApiServerNotReady",
    "ApplyGateStaticPodNotRestarted",
    "ApplyGateKubernetesApiRefused",
    "ApplyGateNodeNotShown",
    "ApplyGateNewConnectionRefused",
    "ApplyGateMachinesNotListed"
  ]
)
enum ApplyGate {
  /** The machine did not answer a read of Talos's API. */
  machineUnreachable,

  /** Talos says the machine is not in its running stage. */
  machineNotRunning,

  /** Talos says the machine is not ready, for a condition other than its Kubernetes node. */
  machineNotReady,

  /** Talos says the machine's Kubernetes node is not Ready. */
  kubeletNotReady,

  /** The kubelet service is not running healthy. */
  kubeletUnhealthy,

  /** The etcd service is not running healthy. */
  etcdUnhealthy,

  /** etcd's member list is not one member per control plane, none a learner. */
  etcdMembersWrong,

  /** An etcd member asked for its status has an error, no leader or an alarm. */
  etcdMemberUnhealthy,

  /**
   * The control plane's API server is not ready: its static pod is not
   * Ready, or it does not answer ready when the agent asks it.
   */
  apiServerNotReady,

  /** A static pod the change restarts has no Ready status newer than before the try. */
  staticPodNotRestarted,

  /** The Kubernetes API did not answer the agent's own account. */
  kubernetesApiRefused,

  /** The machine's Node did not show the change of its labels or annotations within the wait. */
  nodeNotShown,

  /**
   * A new connection from the agent to the machine's Talos API or kubelet port did not open, though
   * one did before the try: a firewall that keeps open connections and refuses new ones passes every
   * other gate.
   */
  newConnectionRefused,

  /**
   * The agent no longer lists every machine it listed when the request began, or cannot list them:
   * a change after which the agent cannot see the cluster is not kept.
   */
  machinesNotListed,
}

/** A field path of the intent, as the intent's paths name it. */
model ApplyStepPath {
  @maxLength(256)
  document: string;

  @maxLength(1024)
  path: string;

  /**
   * True for a path only the machine held, which the change takes back to Talos's default (an
   * intent of the settings form), as the machine's comparison with the request's intent named it.
   * Such paths are named only where config imports are allowed; once kept, one stays in the log.
   */
  talosDefault?: boolean;
}

/**
 * One step of the agent's own log of a machine. Every word is of a closed list of the agent's; no
 * value, no configuration and no text of Talos or Kubernetes is in it. Talos's own messages stay in
 * the agent's log in the cluster.
 */
model MachineApplyStep {
  step: ApplyStepKind;
  outcome: ApplyStepOutcome;

  /** When the step ended, by the agent's clock. */
  at: utcDateTime;

  /** Why the step ended so, when the agent says. */
  reason?: MachineApplyReason;

  /** For a failed check: the gate that did not pass. */
  gate?: ApplyGate;

  /** For a failed check: the address of the machine the gate read, when it read one. */
  @maxLength(64)
  gateMachine?: string;

  /** `sentTry`: the try's window; `settled`: the wait; `nodeShows`: how long after the try. */
  @minValue(0)
  seconds?: int32;

  /** `built`: the intent's paths the change touches, each a path of the intent the request applies. */
  @maxItems(16)
  paths?: ApplyStepPath[];

  /** How many more paths the change touches than `paths` names. */
  @minValue(0)
  pathsLeftOut?: int32;
}

/** One machine of a rollout, as the agent last reported it. */
model MachineApplyProgress {
  /** The machine's address as the agent names it, the address it is read at. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** The hub's id of the machine, when the cluster's view has a machine at that address. */
  machineId?: string;

  controlPlane: boolean;
  state: MachineApplyState;
  reason?: MachineApplyReason;

  /** When the agent began the machine's step, by the agent's clock. */
  startedAt?: utcDateTime;

  /** When the machine's step ended, by the agent's clock. */
  endedAt?: utcDateTime;

  /**
   * The agent's own steps for the machine, in the order they happened; absent from an agent that
   * keeps no log (an older one), whose machines have their state and reason only.
   */
  @maxItems(16)
  steps?: MachineApplyStep[];

  /** How many steps were left out past the bound; the last step is always the newest. */
  @minValue(0)
  stepsLeftOut?: int32;
}

/**
 * The owner's request that the cluster's agent apply a version of the cluster's intent: control
 * planes first, one at a time, then workers, one at a time or in batches (workersAtOnce), each in
 * Talos's try mode with health gates and confirmed only after them. The request is the record of
 * that work: it is created pending, and its state and its machines change as the agent reports. Nothing of a machine's configuration and
 * no text of Talos is in it.
 *
 * A request is made only when the cluster's setting apply is onRequest, its agent said in its
 * session that it is in the manage mode (which the owner sets in the cluster; the hub cannot), the
 * intent version named is the cluster's current one and this hub serves it, and no other request
 * of the cluster is unfinished. One request of a cluster runs at a time.
 */
model ApplyRequest {
  /** Identifier assigned by the server; never given to another object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read)
  clusterId: string;

  /** The version of the cluster's intent to apply: its current version when the request is made. */
  @minValue(1)
  intentVersion: int64;

  /**
   * The machines the request is limited to, by their ids (a machine's id as the machines of the
   * cluster read it), in the order they were sent. Absent: every machine of the cluster. On an intent
   * of the whole or the settings form a request is never of every machine: one sent without machines
   * is stored and read with the machines its version covers that were in the cluster when it was made.
   */
  @minItems(1)
  @maxItems(256)
  machineIds?: string[];

  /**
   * How many workers go at once after the first worker passed: a number of machines from 1 to 50
   * (`"5"`), or a percentage of the chosen workers from 1 to 50 (`"10%"`), rounded up and never
   * below one machine; a batch holds at most 50 machines. Absent: one at a time. The first machine
   * of the rollout goes alone, control planes always one at a time, and the first worker alone;
   * every control plane is gated before each batch, each machine of a batch has its own try and
   * gates, and a machine of a batch that does not end confirmed stops every later batch.
   */
  @pattern("^([1-9]|[1-4][0-9]|50)%?$")
  workersAtOnce?: string;

  /** The warnings the request acknowledged, in the list's order; empty for none. */
  @visibility(Lifecycle.Read)
  @maxItems(32)
  acknowledgedWarnings: ApplyWarning[];

  /** The config import the request is bound to, as it was asked with; absent for none. */
  @visibility(Lifecycle.Read)
  configImportId?: string;

  @visibility(Lifecycle.Read)
  state: ApplyRequestState;

  /** Present when state is failed or canceled. */
  @visibility(Lifecycle.Read)
  reason?: ApplyRequestReason;

  /**
   * A caller asked to cancel the request after it was given to the agent: the agent begins no
   * further machine. A machine in its try when the agent hears it is not confirmed and returns to
   * its configuration from before when its window ends.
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

  /**
   * When the hub last gave the request to an agent session. A session that
   * takes a running request over is given it again, and this moves with it,
   * so it can be later than `startedAt`.
   */
  @visibility(Lifecycle.Read)
  sentAt?: utcDateTime;

  /** When the agent said that it runs it. */
  @visibility(Lifecycle.Read)
  startedAt?: utcDateTime;

  /** When it reached a final state. */
  @visibility(Lifecycle.Read)
  endedAt?: utcDateTime;

  /**
   * The machines of the rollout as the agent last reported them: control planes first, then
   * workers, in the order the agent takes them. Empty until the agent reports. In a request limited
   * to chosen machines the others are listed notChosen when the run ends.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machines: MachineApplyProgress[];
}

/** The fields a client sends to create an apply request. */
model ApplyRequestCreate {
  /** The version of the cluster's intent to apply: its current version. */
  @minValue(1)
  intentVersion: int64;

  /**
   * Limit the request to these machines, by their ids (a machine's id as the machines of the cluster
   * read it); each once, each a machine of the cluster now. Absent: every machine of the cluster, or,
   * on an intent of the whole form, every machine its version covers that is in the cluster now (the
   * request is stored and read with those machines named).
   * The agent still takes control planes first, then workers, one at a time, and its health gates
   * still read every control plane; the machines not chosen are not changed.
   */
  @minItems(1)
  @maxItems(256)
  machineIds?: string[];

  /**
   * How many workers go at once after the first worker passed: a number of machines from 1 to 50
   * (`"5"`), or a percentage of the chosen workers from 1 to 50 (`"10%"`), rounded up and never
   * below one machine; a batch holds at most 50 machines. Absent: one at a time. The first machine
   * of the rollout goes alone, control planes always one at a time, and the first worker alone;
   * every control plane is gated before each batch, each machine of a batch has its own try and
   * gates, and a machine of a batch that does not end confirmed stops every later batch.
   */
  @pattern("^([1-9]|[1-4][0-9]|50)%?$")
  workersAtOnce?: string;

  /**
   * The warnings the caller acknowledges, each once, in any order: exactly the warnings the version
   * carries for the Talos lines of the machines the request reaches, of the paths that change on one
   * of them (a path every one of them holds, as the agent's current reports say, carries none; a
   * report of an earlier version counts only for the documents both versions set alike), or
   * the hub refuses the request (409 warningsNotAcknowledged, naming them). Absent: none. The agent
   * judges each machine's change again and refuses a machine whose change carries a warning not
   * named here.
   */
  @maxItems(32)
  acknowledgedWarnings?: ApplyWarning[];

  /**
   * Only for an intent of the whole form: the config import whose previews the caller looked at.
   * The hub binds each machine of the request to that import's read of it, and the agent, right
   * before it changes a machine, reads it again and refuses it when its configuration is no longer
   * that read (changedSinceShown): nothing changes on a machine that the previews did not show as
   * it is. The import must be ready and have read every machine of the request (409
   * importNotUsable otherwise). Absent: each machine is bound to the differences its comparison
   * named and to the values it held there (changedSinceCompared), or, without a comparison of
   * this version, to those the agent read when it planned the rollout; not to the rest of its
   * configuration.
   */
  configImportId?: string;

  /**
   * Only with configImportId: the previews of that import the caller looked at, each machine once,
   * with the previewDigest its preview gave. The hub refuses the request (409 previewChanged) when
   * a machine's comparison now names other differences than its preview was given on, or the
   * intent's version moved: the layers that reach it changed with its node's labels, for one.
   * A machine of the request not listed is bound only as configImportId says.
   */
  @maxItems(256)
  previewed?: ApplyPreviewed[];
}

/** A machine's preview a request was asked on: the machine and the preview's previewDigest. */
model ApplyPreviewed {
  @maxLength(64)
  machineId: string;

  @pattern("^[0-9a-f]{64}$")
  previewDigest: string;
}

/**
 * One risk of applying a change to a running machine, of a closed list the hub and the agent share.
 * A change that carries one goes only in a request that acknowledged it.
 */
@extension(
  "x-enum-varnames",
  #[
    "ApplyWarningMayCutNetwork",
    "ApplyWarningRenamesNode",
    "ApplyWarningRestartsKubelet",
    "ApplyWarningRestartsContainerd",
    "ApplyWarningRestartsControlPlanePods",
    "ApplyWarningNextBoot",
    "ApplyWarningNextUpgrade",
    "ApplyWarningNextEtcdStart",
    "ApplyWarningNotUndone",
    "ApplyWarningRemovesDocument",
    "ApplyWarningOverwritesChange",
    "ApplyWarningReturnsToDefault",
    "ApplyWarningMayBlockImages",
    "ApplyWarningCreatedOnlyIfMissing",
    "ApplyWarningNoEffect",
    "ApplyWarningNotTriedByMinosd"
  ]
)
enum ApplyWarning {
  /**
   * The change can cut the machine off the network: links, addresses, routes, DHCP, firewall rules,
   * resolvers, VIPs, KubeSpan. Talos's try brings the machine back by itself at the end of its
   * window when it does.
   */
  mayCutNetwork,

  /** The machine's name changes: a new Node appears and the old one stays NotReady, also after a rollback. */
  renamesNode,

  /** The kubelet restarts. */
  restartsKubelet,

  /** containerd restarts; running pods stay. */
  restartsContainerd,

  /** The control plane's own pods (API server, controller manager, scheduler) restart. */
  restartsControlPlanePods,

  /** Talos takes the change only at the machine's next boot; minosd does not reboot it. */
  nextBoot,

  /** The change acts at the machine's next install or upgrade. */
  nextUpgrade,

  /** etcd takes the change when it next starts; nothing restarts it on a running machine. */
  nextEtcdStart,

  /** Talos's rollback does not undo what the change did: a volume made, a module loaded, a device rebound. */
  notUndone,

  /**
   * A whole document of the machine's configuration goes (one the machine holds and the intent does
   * not): what it did stops, and minosd does not bring it back; put it in the text again and apply.
   */
  removesDocument,

  /**
   * A path that changed on the machine (talosctl, a person) and not by a save of the intent: the
   * apply puts the intent's value over that change. In every form of the intent; put the change into
   * the intent first to keep it.
   */
  overwritesChange,

  /**
   * A path to which no part of the intent gives a value (its report marks it `talosDefault`) goes
   * back to Talos's base for the contract: the intent is of the settings form, that base with the
   * text and layers over it (one saved from a cluster description of `base: generated` has no text).
   * Give the value in the text, a layer or the description to keep it. An empty map counts as no
   * value, also where it stays as an empty map.
   */
  returnsToDefault,

  /** The change can stop images from being pulled or trusted: registries, mirrors, image verification. */
  mayBlockImages,

  /** The manifests are created when missing and never updated by Talos. */
  createdOnlyIfMissing,

  /** Talos reads nothing from the field on this line. */
  noEffect,

  /** minosd has no class for the field: neither minosd nor its tests know what Talos does with it on a running machine. */
  notTriedByMinosd,
}

/** A path of the intent and what applying it means on one Talos line. */
model ApplyWarningPath {
  /**
   * The document, as the intent's paths name it: its kind, "kind/name" for a named document,
   * "v1alpha1" for the machine configuration.
   */
  @maxLength(256)
  document: string;

  /** The field path in the document, as the intent's paths are written; absent for the document itself. */
  @maxLength(1024)
  path?: string;

  /** The warnings applying the path carries, in the list's order; empty when it is not applied. */
  @maxItems(32)
  warnings: ApplyWarning[];

  /** True when the manage mode never changes the path on this line: a request of it is refused. */
  notApplied: boolean;

  /** Why the path is not applied, when notApplied is true. */
  notAppliedFor?: ApplyRefusal;
}

/**
 * The rule that keeps a path from being applied: clusterKeys (the cluster's authorities, keys,
 * identity, access or network, changed only with talosctl), talosDenies (an argument Talos sets
 * itself or refuses to take), needsReboot (Talos 1.13 takes it only with a reboot; the manage mode applies
 * without one), argumentName (an argument's name of characters Talos does not use). Clients must
 * accept values not listed here.
 */
enum ApplyRefusal {
  clusterKeys,
  talosDenies,
  needsReboot,
  argumentName,
}

/** What applying a text means on one Talos line. */
model ApplyWarningsLine {
  line: TalosLine;

  /** False when the manage mode does not manage this line: nothing of the text is applied there. */
  managed: boolean;

  /** The warnings a request of machines of this line acknowledges, in the list's order. */
  @maxItems(32)
  warnings: ApplyWarning[];

  /**
   * The paths that carry a warning or are not applied, in the order of the text (the intent's text,
   * then its layers), then those that changed on a machine (overwritesChange), at most the first 100;
   * the paths applied without a word are not listed.
   */
  @maxItems(100)
  paths: ApplyWarningPath[];

  /**
   * Only for an intent of the whole form: the machines of this line that have no current comparison
   * of the version (or one that counted paths it did not name). What an apply would change on them
   * is not in these warnings, and a request that chooses them is refused until they are compared.
   * Absent when every machine of the line is compared.
   */
  @minValue(1)
  notCompared?: int32;
}

/** Which rule refused the machines of a request (422). */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["ApplyMachinesUnknown", "ApplyMachinesTwice", "ApplyMachinesNone"])
enum ApplyMachinesRule {
  /** A machine id is not one of the cluster's machines now. */
  unknownMachine,

  /** A machine id is named more than once. */
  machineTwice,

  /** The list names no machine: leave it out for a request of every machine. */
  noMachine,
}

/**
 * Problem details of a create the hub refused for its body (422). rule is present when the machines
 * were refused, and absent when the 422 has another cause (an Idempotency-Key sent before with
 * another body).
 */
model ApplyCreateProblem {
  ...Problem;
  rule?: ApplyMachinesRule;
}

/** A create refused for its body. */
@error
model ApplyCreateRefusedResponse {
  @statusCode statusCode: 422;
  @header contentType: "application/problem+json";
  @body body: ApplyCreateProblem;
}

/** Why an apply request was not made, or not canceled (409). */
// The Go names say whose values they are: several are also reasons of a request.
@extension(
  "x-enum-varnames",
  #[
    "ApplyConflictApplyOff",
    "ApplyConflictAgentObserves",
    "ApplyConflictIntentNotCurrent",
    "ApplyConflictIntentRefused",
    "ApplyConflictRequestOpen",
    "ApplyConflictEnded",
    "ApplyConflictAgentCannotChoose",
    "ApplyConflictAgentCannotLayer",
    "ApplyConflictAgentCannotRemove",
    "ApplyConflictMachineLayerUnresolved",
    "ApplyConflictAgentCannotBatch",
    "ApplyConflictAgentUpdateOpen",
    "ApplyConflictUpgradeOpen",
    "ApplyConflictWarningsNotAcknowledged",
    "ApplyConflictIntentNotApplied",
    "ApplyConflictAgentCannotApplyWhole",
    "ApplyConflictIntentNotCompared",
    "ApplyConflictImportNotUsable",
    "ApplyConflictAgentCannotCheckReads",
    "ApplyConflictAgentCannotRead",
    "ApplyConflictMachineNotImported",
    "ApplyConflictPreviewChanged",
    "ApplyConflictAgentCannotApplySettings"
  ]
)
enum ApplyConflict {
  /** The cluster's setting apply is report: the hub takes no apply request for it. */
  applyOff,

  /** The cluster's agent observes, or has not said its mode in a session: the owner switches it to the manage mode in the cluster. */
  agentObserves,

  /** The intent version named is not the cluster's current one, or the cluster has no intent. */
  intentNotCurrent,

  /** This hub refuses the stored intent: the owner corrects it, or its description, first. */
  intentRefused,

  /** Another request of the cluster is not finished. */
  requestOpen,

  /** The request has ended already and cannot be canceled. */
  ended,

  /**
   * The request names chosen machines and the cluster's agent has not said in its session that it
   * takes such a request: an agent of an earlier version (update it), or one whose session began
   * before this hub's upgrade (it says so at its next session; restarting its pod starts one).
   */
  agentCannotChoose,

  /**
   * The intent has targeted layers, a layer that names its machine by keys, or described machines,
   * and the cluster's agent has not said in its session that it takes them: an agent of an earlier
   * version (update it), or one whose session began before this hub's upgrade (restarting its pod
   * starts one).
   */
  agentCannotLayer,

  /**
   * The intent has removals (the revert of an apply) and the cluster's agent has not said in its
   * session that it takes them: update the agent, or restart its pod after this hub's upgrade.
   */
  agentCannotRemove,

  /**
   * A targeted layer of the intent is for a machine the hub cannot name now by the address the
   * agent knows it by, or names its machine by keys that match no machine, several, or that the
   * agent has not matched yet; or a chosen machine is held by no described machine of an intent
   * saved from a cluster description: the owner replaces or deletes the layer, or describes the
   * machine, first.
   */
  machineLayerUnresolved,

  /**
   * The request takes workers in batches and the cluster's agent has not said in its session that it
   * takes them: update the agent, or restart its pod after this hub's upgrade; or leave
   * workersAtOnce out.
   */
  agentCannotBatch,

  /** An agent update of the cluster is not finished: its agent's pod is about to be replaced. */
  agentUpdateOpen,

  /** An upgrade request of the cluster is not finished: cancel it first. */
  upgradeOpen,

  /**
   * The version carries warnings for the chosen machines' Talos lines that acknowledgedWarnings does
   * not name exactly: warnings says which the request must acknowledge.
   */
  warningsNotAcknowledged,

  /**
   * The version changes a path the manage mode never changes on the chosen machines' Talos lines:
   * notApplied names them, each with notAppliedFor, the rule that keeps it out. The owner takes them
   * out of the intent, or changes them with talosctl where Talos allows it.
   */
  intentNotApplied,

  /**
   * The intent is the machines' whole configuration and the cluster's agent has not said in its
   * session that it applies that form: update the agent, or restart its pod after this hub's upgrade.
   */
  agentCannotApplyWhole,

  /**
   * The intent is the machines' whole configuration, or settings over Talos's base, and a chosen
   * machine has no comparison of this version yet, or its comparison counted paths it did not name, or
   * says the settings cannot be given to it: what the apply would change there cannot be told. Wait
   * for the agent's next comparison, or choose the compared machines. Where paths were not named,
   * detail says whether waiting helps: else describe those fields, or remove them with talosctl.
   */
  intentNotCompared,

  /**
   * The request names a config import that cannot bind it: not of this cluster, not ready or its
   * values dropped, a request of the patches form, or a machine of the request the import did not
   * read or read without its digest (an agent before it). Import again, or leave configImportId out.
   */
  importNotUsable,

  /**
   * The request names a config import and the cluster's agent has not said in its session that it
   * checks a machine against its read before it changes it: update the agent, or restart its pod
   * after this hub's upgrade.
   */
  agentCannotCheckReads,

  /**
   * The cluster's agent is connected and cannot read the cluster (the attachment's readFailure):
   * it can neither compare nor apply. The detail names its reason and since when. Repair what keeps
   * it from Talos in the cluster; a request is taken again once it reads.
   */
  agentCannotRead,

  /**
   * The intent is the machines' whole configuration, or settings over Talos's base, and a chosen
   * machine is not among the machines its version covers (machineIds of the intent), or no machine
   * of the cluster is: leave it out, or import the cluster again (an import replaces the text and
   * every layer).
   */
  machineNotImported,

  /**
   * A machine named in previewed is now compared otherwise than its preview was given on, or is not
   * a machine of the request, or the intent's version moved: what an apply would change on it is
   * not what was shown. Look at its preview again.
   */
  previewChanged,

  /**
   * The intent is of the settings form and the cluster's agent has not said in its session that it
   * builds that form: update the agent, or restart its pod after this hub's upgrade.
   */
  agentCannotApplySettings,
}

/** Problem details of a refused apply request or cancel (409): conflict says which rule refused it. */
model ApplyProblem {
  ...Problem;
  conflict: ApplyConflict;

  /** On warningsNotAcknowledged: the warnings the request must acknowledge, in the list's order. */
  @maxItems(32)
  warnings?: ApplyWarning[];

  /** On intentNotApplied: the paths the manage mode never changes, at most the first 100. */
  @maxItems(100)
  notApplied?: ApplyWarningPath[];
}

/** A refused apply request or cancel. */
@error
model ApplyConflictResponse {
  @statusCode statusCode: 409;
  @header contentType: "application/problem+json";
  @body body: ApplyProblem;
}

enum ApplyRequestSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/clusters/{clusterId}/apply-requests")
@tag("Apply requests")
interface ApplyRequests {
  /**
   * Ask the cluster's agent to apply a version of the cluster's intent. Returns at once with the
   * request, pending; poll it or follow the event stream until its state is final. A request the
   * rules refuse gets 409 with the rule that refused it; machines that are not the cluster's, or
   * named twice, get 422 with the rule. Nothing changes in the cluster until the agent takes the
   * request.
   */
  @operationId("createApplyRequest")
  @post
  create(
    ...ClusterPath,
    ...IdempotencyKeyHeader,
    @bodyRoot request: ApplyRequestCreate,
  ):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: ApplyRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ApplyConflictResponse
    | ApplyCreateRefusedResponse;

  /** List the cluster's apply requests, newest first by default. */
  @operationId("listApplyRequests")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: ApplyRequestSort = ApplyRequestSort.createdAtDesc,
    @query(#{ explode: true }) state?: ApplyRequestState[],
  ): PageResponse<ApplyRequest> | CommonErrors | ProblemResponse<404>;

  /** Read one apply request. */
  @operationId("getApplyRequest")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: ApplyRequest;
      }
    | CommonErrors
    | ProblemResponse<404>;

  /**
   * Cancel an apply request. One that was not given to the agent (pending) ends canceled at once;
   * one that was given to it (sent or running) is marked cancelRequested and ends when the agent
   * reports that it stopped (canceled, with the machines as they ended, or done when the run had
   * ended), or fails agentLost when the agent says nothing for ten minutes. Canceling a canceled
   * request, also a second time, returns it; one that ended otherwise gets 409. A request is never
   * deleted: a Terraform provider models its destroy as a cancel. The newest 100 requests of a
   * cluster are kept; older ones that ended are deleted.
   */
  @operationId("cancelApplyRequest")
  @post
  @route("/{id}/cancel")
  cancel(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: ApplyRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ApplyConflictResponse;
}

@route("/apply-requests")
@tag("Apply requests")
interface FleetApplyRequests {
  /**
   * List the apply requests of every cluster the caller may read, newest first by default: the
   * same requests as each cluster's own list, read with the same rule as the list of clusters (a
   * role on the fleet, on the cluster, or on clusters by their labels). A caller who may read no
   * cluster of a request does not see it. Read-only: a request is made, read and canceled under its
   * cluster.
   */
  @operationId("listFleetApplyRequests")
  @get
  list(
    ...PageParams,
    @query sort?: ApplyRequestSort = ApplyRequestSort.createdAtDesc,
    @query(#{ explode: true }) state?: ApplyRequestState[],
  ): PageResponse<ApplyRequest> | CommonErrors;
}
