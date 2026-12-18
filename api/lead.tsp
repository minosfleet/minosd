import "@typespec/http";
import "@typespec/openapi";
import "./common.tsp";
import "./access.tsp";

using Http;
using OpenAPI;

namespace Minosd;

// ---------------------------------------------------------------------------
// Who leads a cluster's configuration

/** Who changes a cluster's configuration. Clients must accept values not listed here. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["LeadByHub", "LeadByExternal"])
enum LeadBy {
  /** The hub: the console, minosctl and every client of the API with the right, as before. */
  hub,

  /**
   * A writer outside the hub (Git through CI, later Terraform): only its token sends versions of
   * the cluster's description; every other write of it gets 409.
   */
  external,
}

/** Where a lead stands. Clients must accept values not listed here. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["LeadActive", "LeadPending"])
enum LeadState {
  /** The lead is in effect. */
  active,

  /**
   * A move to an external writer that waits for the writer's first version equal to what the hub
   * holds: until then the hub still leads and nothing is refused.
   */
  pending,
}

/**
 * Who leads a cluster's configuration: one writer at a time. Every cluster has one; the hub leads
 * until it is changed. A move to an external writer waits for its first equal version: it is
 * pending until the writer's token sends a description that renders as the hub's reference does,
 * with the same versions and contract (the reference is the cluster's description, or the export
 * of its intent when it has none). A version that differs is refused (409 leadNotEqual), and the
 * hub keeps leading.
 */
model ClusterLead {
  @visibility(Lifecycle.Read)
  clusterId: string;

  @visibility(Lifecycle.Read, Lifecycle.Update)
  by: LeadBy;

  @visibility(Lifecycle.Read)
  state: LeadState;

  /**
   * For an external writer: a label of where the configuration is kept, as the owner writes it
   * ("git: org/repo", "terraform: workspace"), named in every refusal. Absent when the hub leads.
   */
  @visibility(Lifecycle.Read, Lifecycle.Update)
  @minLength(1)
  @maxLength(200)
  source?: string;

  /**
   * For an external writer: the id of the token that alone sends the cluster's description, one of
   * the kind api, limited to the description of this cluster. Absent when the hub leads. Moving the
   * lead back to the hub deletes this token.
   */
  @visibility(Lifecycle.Read, Lifecycle.Update)
  @minLength(1)
  @maxLength(128)
  writerId?: string;

  /** False when the writer's token is gone (deleted or expired): take the lead back to the hub. */
  @visibility(Lifecycle.Read)
  writerLive?: boolean;

  /** Who changed the lead last; absent while it was never changed. */
  @visibility(Lifecycle.Read)
  changedBy?: Actor;

  /** When the lead was last changed, or became active; absent while it was never changed. */
  @visibility(Lifecycle.Read)
  changedAt?: utcDateTime;

  /** Version tag of the lead. To replace, send it back in If-Match in double quotes. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

model ClusterLeadReplace is Replace<ClusterLead, "ClusterLeadReplace">;

/** Why a change of the lead or a write under one is refused. Clients must accept values not listed here. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["LeadConflictLedElsewhere", "LeadConflictLeadNotEqual", "LeadConflictNotDescribable", "LeadConflictTokenNotFit"])
enum LeadConflict {
  /** An external writer leads the cluster: only its token sends the description. */
  ledElsewhere,

  /**
   * The pending writer's version differs from the hub's reference: the detail says how. Nothing is
   * saved and the hub keeps leading.
   */
  leadNotEqual,

  /**
   * The cluster's intent holds what a description cannot say (the export omits part of it): a move
   * to an external writer would lose it. Simplify the intent first.
   */
  notDescribable,

  /**
   * The token named is not one an external writer may hold: it must be of the kind api, limited to
   * the description of this cluster, and not expired.
   */
  tokenNotFit,
}

/** A refusal about the lead, with the word that says which. */
model LeadProblem {
  ...Problem;
  conflict?: LeadConflict;

  /** The lead in effect when the refusal is about it. */
  lead?: ClusterLead;
}

@error
model LeadConflictResponse {
  @statusCode statusCode: 409;
  @header contentType: "application/problem+json";
  @body body: LeadProblem;
}

@route("/clusters/{clusterId}/lead")
@tag("Description")
interface ClusterLeads {
  /** Who leads the cluster's configuration. Read by a viewer of the cluster. */
  @operationId("getClusterLead")
  @get
  get(...ClusterPath): ETagged<200, ClusterLead> | CommonErrors | ProblemResponse<404>;

  /**
   * Change who leads. If-Match must carry the current etag. To an external writer: source and
   * writerId are required; the lead is pending until the writer's first equal version (409
   * notDescribable when the intent cannot be said as a description, 409 tokenNotFit for a token it
   * may not hold). Back to the hub: source and writerId must be absent; the lead is active at once,
   * the writer's token is deleted, and the cluster's description, if any, stays as the hub's. The
   * same lead again changes nothing and gets 200.
   */
  @operationId("replaceClusterLead")
  @put
  replace(...ClusterPath, ...IfMatchHeader, @bodyRoot lead: ClusterLeadReplace):
    | ETagged<200, ClusterLead>
    | CommonErrors
    | ProblemResponse<404>
    | LeadConflictResponse
    | ProblemResponse<412>
    | ProblemResponse<422>;
}
