// Agent updates: the owner asks the agent of a cluster in the manage mode
// to change the image of its own container to the hub's manage image. The
// request carries no image: the hub names its own, which is pinned by
// digest. The agent changes that one field of its own Deployment and
// nothing else, on a right only the owner's manage switch grants.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** Where an agent update is. */
// The Go names say whose values they are: several are also states of apply requests.
@extension(
  "x-enum-varnames",
  #["AgentUpdateRequested", "AgentUpdateSent", "AgentUpdateDone", "AgentUpdateRefused", "AgentUpdateFailed"]
)
enum AgentUpdateState {
  /** Created; the cluster's agent has not taken it yet. */
  requested,

  /** Given to the cluster's agent; the hub waits for the agent to come back with the new image. */
  sent,

  /** The agent came back and says it runs the new image. Final. */
  done,

  /** The agent changed nothing and said why: see reason. Final. */
  refused,

  /**
   * The agent did not come back with the new image within ten minutes, or the hub could not give it
   * the update: see reason. When the agent's Deployment was changed and the new image does not
   * start, the cluster has no agent: put the previous image back with the command the console shows.
   * Final.
   */
  failed,
}

/** Why an agent update is refused or failed. */
// The Go names say whose values they are: several are also reasons of apply requests.
@extension(
  "x-enum-varnames",
  #[
    "AgentUpdateReasonObserveMode",
    "AgentUpdateReasonImageNotPinned",
    "AgentUpdateReasonOtherRepository",
    "AgentUpdateReasonSameImage",
    "AgentUpdateReasonNotAttach",
    "AgentUpdateReasonUnreadable",
    "AgentUpdateReasonDeploymentChanged",
    "AgentUpdateReasonNoRight",
    "AgentUpdateReasonEventNotWritten",
    "AgentUpdateReasonUnexpected",
    "AgentUpdateReasonNotTaken",
    "AgentUpdateReasonNotBack",
    "AgentUpdateReasonAgentObserves",
    "AgentUpdateReasonHubImageChanged",
    "AgentUpdateReasonOwnedElsewhere",
    "AgentUpdateReasonNotOnlyImage",
    "AgentUpdateReasonSignatureMissing",
    "AgentUpdateReasonSignatureInvalid",
    "AgentUpdateReasonSignerNotRelease",
    "AgentUpdateReasonOtherDigest",
    "AgentUpdateReasonNotSignature",
    "AgentUpdateReasonOtherAgentImage",
    "AgentUpdateReasonVersionNotSigned",
    "AgentUpdateReasonNotNewer",
    "AgentUpdateReasonOwnVersionUnknown",
    "AgentUpdateReasonNoSignature",
    "AgentUpdateReasonAgentChanged",
    "AgentUpdateReasonApplyOff"
  ]
)
enum AgentUpdateReason {
  /** The agent refused: it runs in the observe mode. */
  observeMode,

  /** The agent refused: the image is not pinned by digest. */
  imageNotPinned,

  /** The agent refused: the image is of another repository (registry and name) than the image it runs. */
  otherRepository,

  /** The agent refused: its pod and its Deployment run that image already. */
  sameImage,

  /** The agent refused: its Deployment is not there, or is not the one attach writes (its mark, its one container). */
  notAttach,

  /** The agent refused: it could not read its own Deployment, or the image of its own pod. */
  unreadable,

  /**
   * The agent refused: its Deployment names another image than the agent's own pod runs (a rollout
   * under way, or the owner changed it), or changed after the agent read it: nothing was overwritten.
   */
  deploymentChanged,

  /**
   * The agent refused: the cluster does not let it read or change its own Deployment, or list its own pod. The manage mode
   * was switched on by an older minosctl: run `minosctl manage on` again to allow updates.
   */
  noRight,

  /** The agent refused: it could not write the Event that records the update, and changed nothing. */
  eventNotWritten,

  /** The agent refused for a reason it does not send. */
  unexpected,

  /** The cluster's agent did not take the update within ten minutes. Nothing was changed by it. */
  notTaken,

  /**
   * The agent took the update and did not come back with the new image within ten minutes: the new
   * image may not start (the cluster then has no agent and shows disconnected), or the owner changed
   * the Deployment. Talos and Kubernetes are untouched by it.
   */
  notBack,

  /** The cluster's agent says it observes: the owner switched the manage mode off. */
  agentObserves,

  /** The hub's manage image changed after the update was asked for: nothing was given to the agent. Ask again. */
  hubImageChanged,

  /**
   * The agent refused: the image of its container was last written by another than minosctl
   * (`kubectl apply` without `--server-side`, an edit by hand), and the agent does not take it over.
   * Run `minosctl manage on` again.
   */
  ownedElsewhere,

  /** The agent refused: the cluster's dry run of the change would change more of its Deployment than the image (a mutating webhook, for one). */
  notOnlyImage,

  /** The agent refused: the hub gave no signature of the image. */
  signatureMissing,

  /**
   * The agent refused: the signature does not verify against the Sigstore trusted root built into
   * the agent (or does not read). A root older than a signature fails so: update the agent once with
   * `minosctl manage on`.
   */
  signatureInvalid,

  /** The agent refused: the signature was not made by this project's release workflow at a release tag. */
  signerNotRelease,

  /** The agent refused: the signature is of another image than the one offered. */
  otherDigest,

  /** The agent refused: the signed statement is not an image signature (an SBOM attestation, for one). */
  notSignature,

  /** The agent refused: the signature is of another image of the release than the manage agent's (the observe agent's, for one). */
  otherAgentImage,

  /** The agent refused: the signed version is missing, or is not the release tag that signed it. */
  versionNotSigned,

  /** The agent refused: the signed version is not higher than the version the agent runs (no downgrade, no sideways move). */
  notNewer,

  /** The agent refused: the version it runs is not a release version (a build of its own), so no version is known to be higher. */
  ownVersionUnknown,

  /** The hub could not read the signature of its manage image from the registry (or the file its operator gave): nothing was given to the agent. */
  noSignature,

  /** The agent says it runs another image than when the update was asked for: nothing was given to it. Ask again. */
  agentChanged,

  /** The cluster's setting apply was switched to report: the hub takes no change for it. */
  applyOff,
}

/**
 * The owner's request that the cluster's agent change the image of its own container to the hub's
 * manage image. Only for a cluster whose agent is in the manage mode (which the owner sets in the
 * cluster; the hub cannot) and says the image it runs. The agent changes only that image, of the same
 * repository and pinned by digest, in its own Deployment, and refuses anything else. It takes the image
 * only when the image's signature, which the hub relays, shows it is this project's release of the
 * manage agent, made by its release workflow at a release tag, of a version higher than the agent's
 * own; it checks that itself, offline, against the Sigstore trusted root built into it.
 *
 * The agent's Deployment runs two pods with a rolling update that starts a new pod before an old one
 * goes, and counts a new pod available only after it has run for 30 seconds. The pod that took the
 * update serves no more and gives the agent's Lease up to another pod. If the new image does not
 * start, or ends within its first 30 seconds, the rollout stops there and the old pods run on and
 * report, and the update fails notBack when no agent of the new image comes back. minosd does not roll back; the owner puts the previous
 * image back with `minosctl manage on` (fromImage) or `kubectl rollout undo`. Talos and Kubernetes
 * are untouched.
 */
model AgentUpdate {
  /** Identifier assigned by the server; never given to another object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read)
  clusterId: string;

  /** The image the agent said it runs when the update was asked for. */
  @visibility(Lifecycle.Read)
  @maxLength(512)
  fromImage: string;

  /** The manage image the hub handed out when the update was asked for: its `agent-manage-image`, or the image of its own release. */
  @visibility(Lifecycle.Read)
  @maxLength(512)
  toImage: string;

  @visibility(Lifecycle.Read)
  state: AgentUpdateState;

  /** Present when state is refused or failed. */
  @visibility(Lifecycle.Read)
  reason?: AgentUpdateReason;

  /** Who asked for it. */
  @visibility(Lifecycle.Read)
  requestedBy: Actor;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /** When the state last changed. */
  @visibility(Lifecycle.Read)
  updatedAt: utcDateTime;

  /** When the hub gave the update to the agent. */
  @visibility(Lifecycle.Read)
  sentAt?: utcDateTime;

  /** When the agent said it changed its Deployment. */
  @visibility(Lifecycle.Read)
  patchedAt?: utcDateTime;

  /** When it reached a final state. */
  @visibility(Lifecycle.Read)
  endedAt?: utcDateTime;
}

/** Why an agent update was not asked for (409). */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "AgentUpdateConflictAgentObserves",
    "AgentUpdateConflictImageUnknown",
    "AgentUpdateConflictNoManageImage",
    "AgentUpdateConflictSameImage",
    "AgentUpdateConflictOtherRepository",
    "AgentUpdateConflictUpdateOpen",
    "AgentUpdateConflictApplyOpen",
    "AgentUpdateConflictNoSignature",
    "AgentUpdateConflictApplyOff",
    "AgentUpdateConflictUpgradeOpen"
  ]
)
enum AgentUpdateConflict {
  /** The cluster's agent observes, or has not said its mode in a session: an observe agent is updated by running attach again. */
  agentObserves,

  /**
   * The cluster's agent has not said in its session which image it runs: an agent of an earlier
   * version, or one whose rights do not let it read its own Deployment or list its own pod (the
   * manage mode switched on by an older minosctl). Run `minosctl manage on` again.
   */
  imageUnknown,

  /** This hub has no manage image: no `agent-manage-image` setting and none of its own release yet (a build of no release, or its signature not yet read). */
  noManageImage,

  /** The agent runs the hub's manage image already. */
  sameImage,

  /** The hub's manage image is of another repository than the image the agent runs: the agent would refuse it; update it with `minosctl manage on`. */
  otherRepository,

  /** Another agent update of the cluster is not finished. */
  updateOpen,

  /** An apply request of the cluster is not finished: its run would end with the agent's pod. */
  applyOpen,

  /** The hub cannot read the signature of its manage image from the registry, or from the file its operator gave (`agent-manage-image-bundle-file`); the detail says why. */
  noSignature,

  /** The cluster's setting apply is report: the hub takes no change for it. */
  applyOff,

  /** An upgrade request of the cluster is not finished: cancel it first. */
  upgradeOpen,
}

/** Problem details of a refused agent update (409): conflict says which rule refused it. */
model AgentUpdateProblem {
  ...Problem;
  conflict: AgentUpdateConflict;
}

/** A refused agent update. */
@error
model AgentUpdateConflictResponse {
  @statusCode statusCode: 409;
  @header contentType: "application/problem+json";
  @body body: AgentUpdateProblem;
}

enum AgentUpdateSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/clusters/{clusterId}/agent-updates")
@tag("Agent updates")
interface AgentUpdates {
  /**
   * Ask the cluster's agent to change the image of its own container to the hub's manage image. The
   * request has no body: the image is the hub's. Returns at once with the update, requested; poll it
   * or follow the event stream until its state is final. One update of a cluster is open at a time;
   * one the rules refuse gets 409 with the rule. Nothing changes in the cluster until the agent takes
   * it. An update is never deleted; the newest 100 of a cluster are kept.
   */
  @operationId("createAgentUpdate")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: AgentUpdate;
      }
    | CommonErrors
    | ProblemResponse<404>
    | AgentUpdateConflictResponse
    | ProblemResponse<422>;

  /** List the cluster's agent updates, newest first by default. */
  @operationId("listAgentUpdates")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: AgentUpdateSort = AgentUpdateSort.createdAtDesc,
    @query(#{ explode: true }) state?: AgentUpdateState[],
  ): PageResponse<AgentUpdate> | CommonErrors | ProblemResponse<404>;

  /** Read one agent update. */
  @operationId("getAgentUpdate")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: AgentUpdate;
      }
    | CommonErrors
    | ProblemResponse<404>;
}
