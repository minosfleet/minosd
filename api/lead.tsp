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
 * A pending lead's writer sent a version that differed from the hub's reference: it was refused
 * and nothing of it was saved. A person may take it (takeOffer): the writer's next version that
 * compares as this one did is then saved and moves the lead.
 */
model LeadOffer {
  /** When the version that differed was refused. */
  at: utcDateTime;

  /** How many ways it differed; at most ten are named. */
  @minValue(1)
  count: int32;

  /**
   * How it differed, at most ten sentences and "and N more": versions, layer numbers and the
   * machines a layer reaches, never the text of the configuration. Empty for whoever may not read
   * the description's text (a viewer), as the machines' keys are of that text.
   */
  @maxItems(11)
  differences: string[];

  /** True once a person took this offer. */
  taken: boolean;
}

/**
 * Who leads a cluster's configuration: one writer at a time. Every cluster has one; the hub leads
 * until it is changed. A move to an external writer waits for its first equal version: it is
 * pending until the writer's token sends a description that renders as the hub's reference does,
 * with the same versions, contract and base and, when the base is generated, the same machines (the
 * reference is the cluster's description, or the export of its intent when it has none). A version
 * that differs is refused (409 leadNotEqual), and the hub keeps leading.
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

  /** The writer's last version that differed, while the lead is pending. */
  @visibility(Lifecycle.Read)
  offer?: LeadOffer;

  /**
   * True to take the pending lead's offer: send it with the same by, source and writerId and the
   * etag read with the offer, not "*", so that what is taken is what was seen (a newer offer
   * changes the etag: 412). 409 noOffer when there is none, or when the hub's side (its
   * description, or the intent when there is none) changed since the offer was compared with it.
   * A take binds the versions, the base, the machines of a generated one and the rendered layers;
   * the description's other fields are saved as the writer sends them.
   */
  @visibility(Lifecycle.Update)
  takeOffer?: boolean;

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

/** Why a change of the lead is refused (a write of the description under a lead is refused by its problem type: led-elsewhere or lead-not-equal). Clients must accept values not listed here. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["LeadConflictNotDescribable", "LeadConflictTokenNotFit", "LeadConflictNoOffer"])
enum LeadConflict {
  /**
   * The cluster's intent holds what a description cannot say (the export omits part of it): a move
   * to an external writer would lose it. Simplify the intent first.
   */
  notDescribable,

  /**
   * The token named is not one an external writer may hold: it must be of the kind api, limited to
   * the description of this cluster, not expired, and created by the caller unless the caller
   * is an admin of the fleet.
   */
  tokenNotFit,

  /** takeOffer was sent and the lead holds no offer to take. */
  noOffer,
}

/** A refusal about the lead, with the word that says which. */
model LeadProblem {
  ...Problem;
  conflict?: LeadConflict;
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
   * and the cluster's description, if any, stays as the hub's. Any change that leaves a writer's
   * token (back to the hub, or to another token) deletes that token. Only a person who signed in
   * may change the lead, not a token. The same lead again changes nothing and gets 200.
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
