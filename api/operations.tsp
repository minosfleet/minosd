// Long-running operations, and the stream of live updates.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

enum OperationKind {
  /** Ask the agent of a cluster for a full report now. */
  refresh,
}

enum OperationState {
  pending,
  running,
  succeeded,
  failed,
}

/**
 * A long-running piece of work started by an action on a resource. Poll it until its state is final.
 * A finished operation is kept for 30 days.
 */
model Operation {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  kind: OperationKind;

  /** The collection of the object the operation works on, for example "clusters". */
  targetType: string;

  targetId: string;
  state: OperationState;
  createdAt: utcDateTime;
  updatedAt: utcDateTime;

  /** Present when state is failed. */
  error?: Problem;
}

enum OperationSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/operations")
@tag("Operations")
interface Operations {
  /** List operations, newest first by default. */
  @operationId("listOperations")
  @get
  list(
    ...PageParams,
    @query sort?: OperationSort = OperationSort.createdAtDesc,
    @query(#{ explode: true }) kind?: OperationKind[],
    @query(#{ explode: true }) state?: OperationState[],
    @query(#{ explode: true }) targetId?: string[],
  ): PageResponse<Operation> | CommonErrors;

  /** Read the state of an operation. */
  @operationId("getOperation")
  @get
  @route("/{id}")
  get(@path id: string): {
    @statusCode statusCode: 200;
    @body body: Operation;
  } | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Live updates

/** The kinds of object an event can be about. */
enum ResourceKind {
  cluster,
  joinToken,
  machine,
  clusterHealth,
  change,
  user,
  roleBinding,
  token,
  auditEvent,
  operation,

  /** A cluster's intent; id is the intent's id. */
  clusterIntent,

  /** A targeted layer of a cluster's intent; id is the layer's id. */
  intentLayer,

  /** A machine's report against the intent; id is the machine's id. */
  intentReport,

  /** A cluster's one-time attach link. */
  attachLink,

  /** A cluster's apply request; id is the request's id. */
  applyRequest,

  /** A notification of the bell; id is the notification's id, and clusterId its cluster. */
  notification,

  /** A cluster's agent update; id is the update's id. */
  agentUpdate,

  /** A cluster's upgrade request; id is the request's id. */
  upgradeRequest,

  /** A cluster's config import; id is the import's id. Its values are not in the event. */
  configImport,

  /** A check of an upgrade; id is the check's id. */
  upgradeCheck,

  /** A cluster's description; id is the description's id. Its files are not in the event. */
  clusterDescription,

  /** Who leads a cluster's configuration, or its offer; id is the cluster's id. */
  clusterLead,
}

enum ResourceAction {
  created,
  updated,
  deleted,
}

/**
 * The data of an event named "resource": an object was created, changed or deleted. It carries no
 * field of the object: the client reads the object again if it shows it.
 */
model ResourceEvent {
  kind: ResourceKind;

  /** The object's id; for clusterHealth, the cluster's id. */
  id: string;

  action: ResourceAction;

  /** The cluster the object belongs to, when it belongs to one. */
  clusterId?: string;
}

/**
 * The data of an event named "reset": the stream cannot resume from the Last-Event-ID the client
 * sent, or the clusters the caller may read changed, so events were missed. The client reads again
 * whatever it shows.
 */
model ResetEvent {
  reason: string;
}

@route("/events")
@tag("Events")
interface Events {
  /**
   * A stream of server-sent events (text/event-stream) with live updates; one per browser tab.
   *
   * Each event has an `id`, an `event` name and one `data` line of JSON:
   *
   * - `event: resource`, data a ResourceEvent: an object was created, changed or deleted;
   * - `event: reset`, data a ResetEvent: events were missed, read everything again.
   *
   * A comment line (": keep-alive") is sent every 15 seconds while nothing happens. To resume after
   * a dropped connection, send the id of the last event received in Last-Event-ID; the hub keeps
   * recent events and sends a reset when it no longer has the ones after that id.
   *
   * Event ids are opaque strings, and an id belongs to one run of the hub: after the hub restarts,
   * an id it sent before is answered with a reset, never with a resume that would skip events. So
   * is an id it never sent.
   */
  @operationId("streamEvents")
  @get
  stream(
    /** Only events about these kinds of object. */
    @query(#{ explode: true }) kind?: ResourceKind[],

    /** The id of the last event the client received. */
    @header("Last-Event-ID") lastEventId?: string,
  ): {
    @statusCode statusCode: 200;
    @header contentType: "text/event-stream";
    @header("Cache-Control") cacheControl: "no-store";
    @body body: string;
  } | CommonErrors;
}
