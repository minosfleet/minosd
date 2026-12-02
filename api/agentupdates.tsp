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
    "AgentUpdateReasonHubImageChanged"
  ]
)
enum AgentUpdateReason {
  /** The agent refused: it runs in the observe mode. */
  observeMode,

  /** The agent refused: the image is not pinned by digest. */
  imageNotPinned,

  /** The agent refused: the image is of another repository (registry and name) than the image it runs. */
  otherRepository,

  /** The agent refused: it runs that image already. */
  sameImage,

  /** The agent refused: its Deployment is not there, or is not the one attach writes (its mark, its one container). */
  notAttach,

  /** The agent refused: it could not read its own Deployment. */
  unreadable,

  /** The agent refused: its Deployment changed after it read it (the owner changed it): nothing was overwritten. */
  deploymentChanged,

  /**
   * The agent refused: the cluster does not let it change its own Deployment. The manage mode was
   * switched on by an older minosctl: switch the mode on again with minosctl to allow updates.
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
}

/**
 * The owner's request that the cluster's agent change the image of its own container to the hub's
 * manage image. Only for a cluster whose agent is in the manage mode (which the owner sets in the
 * cluster; the hub cannot) and says the image it runs. The agent changes only that image, of the same
 * repository and pinned by digest, in its own Deployment, and refuses anything else.
 *
 * The agent's Deployment is Recreate: the old pod goes before the new one starts. If the new image
 * does not start, the cluster has no agent and is shown disconnected, and minosd cannot roll back;
 * the owner puts the previous image back with `minosctl manage on` (fromImage) or
 * `kubectl rollout undo`. Talos and Kubernetes are untouched.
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

  /** The hub's manage image (`agent-manage-image`) when the update was asked for. */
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
    "AgentUpdateConflictApplyOpen"
  ]
)
enum AgentUpdateConflict {
  /** The cluster's agent observes, or has not said its mode in a session: an observe agent is updated by running attach again. */
  agentObserves,

  /** The cluster's agent has not said in its session which image it runs (an agent of an earlier version): update it with `minosctl manage on`. */
  imageUnknown,

  /** This hub has no manage image configured (`agent-manage-image`). */
  noManageImage,

  /** The agent runs the hub's manage image already. */
  sameImage,

  /** The hub's manage image is of another repository than the image the agent runs: the agent would refuse it; update it with `minosctl manage on`. */
  otherRepository,

  /** Another agent update of the cluster is not finished. */
  updateOpen,

  /** An apply request of the cluster is not finished: its run would end with the agent's pod. */
  applyOpen,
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
