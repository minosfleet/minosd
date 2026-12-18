// Access to the hub: users, role bindings, hub-issued tokens and the audit log.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

// ---------------------------------------------------------------------------
// Users

/**
 * A person known to the hub, identified by the issuer and subject of their OpenID Connect identity.
 * A user is recorded at first sign-in, or created beforehand so that role bindings can name them.
 */
model User {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The issuer URL of the identity provider. Set on create. */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  @minLength(1)
  @maxLength(1024)
  issuer: string;

  /** The subject (the "sub" claim) at that issuer. Set on create. */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  @minLength(1)
  @maxLength(255)
  subject: string;

  @maxLength(255)
  displayName?: string;

  /** A disabled user cannot sign in, and their tokens stop working. */
  disabled: boolean;

  /** The e-mail address from the last sign-in, if the provider gave one. */
  @visibility(Lifecycle.Read)
  email?: string;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  @visibility(Lifecycle.Read)
  lastSignInAt?: utcDateTime;

  /**
   * The groups of the user's last sign-in that the hub would believe, by the rule of /me: the hub
   * learns of groups only at a sign-in and stops believing them after a time it is configured with,
   * and the list is then empty until the user signs in again. For a disabled user they are listed and
   * grant nothing until the user is enabled. Absent means none.
   */
  @visibility(Lifecycle.Read)
  groups?: string[];

  /**
   * The state of the groups claim at the last sign-in, which says why groups may be empty. Not given
   * when the hub has no record of it: the user has not signed in since the hub began to keep it.
   */
  @visibility(Lifecycle.Read)
  groupsClaim?: GroupsClaimState;

  /**
   * How many values of a present claim the hub left out at the last sign-in. Given together with
   * groupsClaim.
   */
  @visibility(Lifecycle.Read)
  @minValue(0)
  groupsLeftOut?: int32;

  /**
   * Whether this user is the hub's configured bootstrap admin: their issuer and subject are the ones
   * the hub was started with. The bootstrap admin is admin of the fleet by that setting, not by a role
   * binding, so no request removes it: it ends when the setting is removed and the hub restarted.
   */
  @visibility(Lifecycle.Read)
  bootstrapAdmin: boolean;

  /**
   * What the user is allowed now, by the rule the hub decides requests with, each part with where it
   * comes from: the user's own role bindings, the bindings of the groups listed in groups, and the
   * bootstrap admin. A binding that grants nothing (see RoleBinding.notInEffect) is not listed.
   * Empty when the user is disabled, and when nothing grants them anything. A token of the user holds
   * at most this.
   */
  @visibility(Lifecycle.Read)
  access: UserAccess[];

  /** Version tag of the fields a client writes. Send it back in If-Match, in double quotes. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

/** Where a part of a user's access comes from. */
enum AccessSource {
  /** A role binding that names the user. */
  user,

  /** A role binding that names one of the user's groups. */
  group,

  /** The hub's configured bootstrap admin: admin of the fleet by the hub's setting, not by a binding. */
  bootstrap,
}

/** One part of what a user is allowed now, and where it comes from. */
model UserAccess {
  role: Role;
  scope: Scope;

  /**
   * The clusters it covers: those it lists when scope is clusters, those whose labels match now when
   * scope is labels; empty when scope is fleet.
   */
  clusterIds: string[];

  /** The labels a cluster must have, each with its value, when scope is labels; absent otherwise. */
  clusterLabels?: ClusterLabelMatch;

  source: AccessSource;

  /** The role binding it comes from, when source is user or group. */
  roleBindingId?: string;

  /** The group whose binding it is, when source is group. */
  group?: string;
}

model UserCreate is Create<User, "UserCreate">;
model UserReplace is Replace<User, "UserReplace">;

enum UserSort {
  displayName: "displayName",
  displayNameDesc: "-displayName",
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/users")
@tag("Access")
interface Users {
  /**
   * Create a user before their first sign-in. 409 has two causes, which its detail tells apart:
   * a user with the same issuer and subject exists; or the user would be disabled and is the hub's
   * configured bootstrap admin, which no request makes disabled.
   */
  @operationId("createUser")
  @post
  create(...IdempotencyKeyHeader, @bodyRoot user: UserCreate):
    | ETaggedCreated<User>
    | CommonErrors
    | ProblemResponse<409>
    | ProblemResponse<422>;

  /** List users. */
  @operationId("listUsers")
  @get
  list(
    ...PageParams,
    @query sort?: UserSort = UserSort.createdAt,
    @query(#{ explode: true }) issuer?: string[],
    @query(#{ explode: true }) subject?: string[],
    @query disabled?: boolean,

    /**
     * A search: words separated by spaces, each found as a part, ignoring case, in the user's
     * display name, e-mail address, issuer, subject or state ("active" or "disabled").
     */
    @query @maxLength(200) q?: string,
  ): PageResponse<User> | CommonErrors;

  @operationId("getUser")
  @get
  @route("/{id}")
  get(@path id: string): ETagged<200, User> | CommonErrors | ProblemResponse<404>;

  /**
   * Replace the fields a client writes. If-Match must carry the current etag. Disabling one's own
   * user, or the user of the hub's configured bootstrap admin, is refused with 409: the hub never
   * lets a change shut out the person making it or the way back it was configured with.
   */
  @operationId("replaceUser")
  @put
  @route("/{id}")
  replace(@path id: string, ...IfMatchHeader, @bodyRoot user: UserReplace):
    | ETagged<200, User>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>;

  /**
   * Delete a user, their role bindings and their tokens. A second delete gives 404. Deleting one's
   * own user is refused with 409.
   */
  @operationId("deleteUser")
  @delete
  @route("/{id}")
  delete(@path id: string): NoContent | CommonErrors | ProblemResponse<404> | ProblemResponse<409>;
}

// ---------------------------------------------------------------------------
// Groups

/**
 * A group the hub has seen in the groups claim of a user's last sign-in. The hub keeps only each
 * user's last sign-in, so a group that no user's last sign-in carried is not listed, however often
 * it was seen before.
 */
model Group {
  /** The group exactly as the identity provider sent it: never shortened, folded or rewritten. */
  @minLength(1)
  @maxLength(255)
  name: string;

  /**
   * How many users the group grants access to now: users whose last sign-in carried it, who are not
   * disabled, and whose groups the hub still believes. It is 0 when every user who carries it is
   * disabled or signed in too long ago.
   */
  @minValue(0)
  users: int32;

  /** The latest sign-in of a user whose last sign-in carried the group. */
  lastSignInAt: utcDateTime;
}

enum GroupSort {
  name: "name",
  nameDesc: "-name",
  users: "users",
  usersDesc: "-users",
  lastSignInAt: "lastSignInAt",
  lastSignInAtDesc: "-lastSignInAt",
}

/**
 * The groups the hub has seen at sign-ins, to suggest a group for a role binding and to tell one that
 * no sign-in has carried. Read only: groups belong to the identity provider, and the hub learns of
 * them only from a person's sign-in, so there is nothing here to create, change or delete. A role
 * binding names a group whether or not it is listed.
 */
@route("/groups")
@tag("Access")
interface Groups {
  /** List the groups of users' last sign-ins, by name by default. Ties are broken by name. */
  @operationId("listGroups")
  @get
  list(
    ...PageParams,
    @query sort?: GroupSort = GroupSort.name,

    /** Groups whose name starts with this prefix, compared byte for byte. */
    @query @maxLength(255) namePrefix?: string,

    /** A search: words separated by spaces, each found as a part of the group's name, ignoring case. */
    @query @maxLength(200) q?: string,
  ): PageResponse<Group> | CommonErrors;
}

// ---------------------------------------------------------------------------
// Role bindings

/**
 * Roles, each including the one before: viewer reads, operator also changes clusters (attach,
 * detach, patches, apply, revert, upgrades, the hub's side of the manage switch),
 * admin also manages access. A role binding grants admin only with scope fleet, because managing
 * access is a right on the whole fleet.
 */
enum Role {
  viewer,
  operator,
  admin,
}

/** Which clusters a grant covers. */
enum Scope {
  /** Every cluster, also those attached later; clusterIds is empty. */
  fleet,

  /** Only the clusters in clusterIds. */
  clusters,

  /**
   * The clusters whose labels match clusterLabels at the moment of each request: a cluster that gains
   * the labels is covered, one that loses them is not. Only a role binding of role viewer or operator
   * takes it; a token refuses it with 422.
   */
  labels,
}

/**
 * What a cluster's labels must hold for a grant of scope labels: every key given, with exactly its
 * value. At least one key, at most 16; each key follows the rule of Labels (422 otherwise).
 */
@JsonSchema.minProperties(1)
@JsonSchema.maxProperties(16)
model ClusterLabelMatch is Record<LabelValue>;

enum SubjectKind {
  user,

  /** A group from the identity provider's groups claim. */
  group,
}

/** Who a role binding grants to. */
model Subject {
  kind: SubjectKind;

  /** The id of a user, or the name of a group as the identity provider sends it. */
  @minLength(1)
  @maxLength(255)
  id: string;
}

/** A grant of a role to a user or a group. Without one, a signed-in user has no access. */
model RoleBinding {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** Set on create; to grant to someone else, create another binding. */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  subject: Subject;

  role: Role;
  scope: Scope;

  /** The clusters the grant covers when scope is clusters; empty otherwise. */
  @maxItems(1000)
  clusterIds: string[];

  /**
   * The labels a cluster must have, each with its value, when scope is labels; absent otherwise. The
   * hub decides on the cluster's labels at each request. Changing a cluster's labels needs admin on
   * the fleet, so that nobody who may not manage access can move a cluster into a grant.
   */
  clusterLabels?: ClusterLabelMatch;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /**
   * Set when the binding is of a form the hub no longer accepts, which grants nothing: today only
   * adminOnClusters. The hub keeps such a binding until it is removed or replaced, and decides no
   * request on it.
   */
  @visibility(Lifecycle.Read)
  notInEffect?: RoleBindingFault;

  /** Version tag of the fields a client writes. Send it back in If-Match, in double quotes. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

/** Why a stored role binding grants nothing. */
enum RoleBindingFault {
  /**
   * Role admin with scope clusters: the hub no longer accepts it, because admin manages access, a right
   * on the whole fleet only. Made before the hub refused it; remove it, or replace it with admin on the
   * fleet or operator on its clusters.
   */
  adminOnClusters,
}

model RoleBindingCreate is Create<RoleBinding, "RoleBindingCreate">;
model RoleBindingReplace is Replace<RoleBinding, "RoleBindingReplace">;

enum RoleBindingSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/role-bindings")
@tag("Access")
interface RoleBindings {
  /**
   * Grant a role. Role admin with a scope other than fleet is refused with 422: admin is granted on
   * the fleet only.
   */
  @operationId("createRoleBinding")
  @post
  create(...IdempotencyKeyHeader, @bodyRoot binding: RoleBindingCreate):
    | ETaggedCreated<RoleBinding>
    | CommonErrors
    | ProblemResponse<422>;

  @operationId("listRoleBindings")
  @get
  list(
    ...PageParams,
    @query sort?: RoleBindingSort = RoleBindingSort.createdAt,
    @query(#{ explode: true }) subjectKind?: SubjectKind[],
    @query(#{ explode: true }) subjectId?: string[],
    @query(#{ explode: true }) role?: Role[],

    /**
     * Bindings that cover any of these clusters: by scope fleet, which covers every cluster, by
     * listing it, or by labels it has now.
     */
    @query(#{ explode: true }) clusterId?: string[],

    /**
     * A search: words separated by spaces, each found as a part, ignoring case, in the binding's
     * subject (a group's name; a user's id, display name or e-mail address), its kind ("user" or
     * "group"), role, scope, or the names of its clusters.
     */
    @query @maxLength(200) q?: string,
  ): PageResponse<RoleBinding> | CommonErrors;

  @operationId("getRoleBinding")
  @get
  @route("/{id}")
  get(@path id: string): ETagged<200, RoleBinding> | CommonErrors | ProblemResponse<404>;

  /**
   * Replace role and scope. If-Match must carry the current etag. Role admin with a scope other than
   * fleet is refused with 422, as on create.
   */
  @operationId("replaceRoleBinding")
  @put
  @route("/{id}")
  replace(@path id: string, ...IfMatchHeader, @bodyRoot binding: RoleBindingReplace):
    | ETagged<200, RoleBinding>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<412>
    | ProblemResponse<422>;

  @operationId("deleteRoleBinding")
  @delete
  @route("/{id}")
  delete(@path id: string): NoContent | CommonErrors | ProblemResponse<404>;
}

/** One grant through which a user or a group reaches a cluster. */
model ClusterAccessSource {
  /** user or group: a role binding of the subject; bootstrap: the hub's configured bootstrap admin. */
  source: AccessSource;

  role: Role;

  /** The scope of the role binding: fleet, clusters (it lists this cluster), or labels (they match now). */
  scope: Scope;

  /** The labels of the binding, when scope is labels. */
  clusterLabels?: ClusterLabelMatch;

  /** The role binding, when source is user or group. */
  roleBindingId?: string;
}

/** A user or a group that reaches a cluster now, with its role there and every grant it comes from. */
model ClusterAccessEntry {
  subject: Subject;

  /** A user's display name, or else e-mail address, when the hub has one. */
  @maxLength(255)
  name?: string;

  /**
   * The highest role the subject's own grants give on the cluster. A member of a group also holds
   * what the group's entry says, and a person's role is the highest of their entries.
   */
  role: Role;

  /** The grants, the highest role first. */
  @minItems(1)
  from: ClusterAccessSource[];
}

/** highestRole: admin first, then operator, then viewer; ties by subject, groups before users, each by id. */
enum ClusterAccessSort {
  highestRole: "highestRole",
  highestRoleDesc: "-highestRole",
}

@route("/clusters/{clusterId}/access")
@tag("Access")
interface ClusterAccess {
  /**
   * Who reaches the cluster now: every user and group with a role binding that covers it (by the
   * fleet, by listing it, or by labels it has now) and the bootstrap admin once they have signed in.
   * A disabled user and a binding that grants nothing are not listed. Read by a viewer of the
   * cluster.
   */
  @operationId("listClusterAccess")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: ClusterAccessSort = ClusterAccessSort.highestRole,
  ): PageResponse<ClusterAccessEntry> | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Tokens

/**
 * A token issued by the hub for minosctl, Terraform or CI. Its secret value is returned once, in the
 * response that creates it; the hub keeps only a hash. Every token expires. A token never grants
 * more than the user who created it holds. All fields are set on create; to change one, create a
 * new token and delete the old one.
 */
model Token {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read, Lifecycle.Create)
  @minLength(1)
  @maxLength(255)
  description: string;

  @visibility(Lifecycle.Read, Lifecycle.Create)
  role: Role;

  /** Fleet or clusters: a token takes no scope labels (422). */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  scope: Scope;

  /** The clusters the token covers when scope is clusters; empty when scope is fleet. */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  @maxItems(1000)
  clusterIds: string[];

  /** When the token stops working: at most 366 days after it is created. */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  expiresAt: utcDateTime;

  /**
   * What the token may do beyond its role and scope: absent, all its role allows; description, only
   * read the cluster, its intent, description and export, and create or replace its description,
   * the writer of an external lead (CI). A token limited to the description is of role operator and
   * scope clusters, with exactly one cluster (422 otherwise).
   */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  limit?: TokenLimit;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /** The user who created it. */
  @visibility(Lifecycle.Read)
  createdBy?: string;

  @visibility(Lifecycle.Read)
  lastUsedAt?: utcDateTime;

  /** What issued the token. */
  @visibility(Lifecycle.Read)
  kind: TokenKind;
}

/** What a token is limited to beyond its role and scope. Clients must accept values not listed here. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["TokenLimitDescription"])
enum TokenLimit {
  /** The description of its one cluster: the writer of an external lead. */
  description,
}

/** What issued a token. */
enum TokenKind {
  /** A person, through createToken. */
  api,

  /**
   * The hub, at the end of `minosctl login` (exchangeLoginCode). It stands for the person who signed
   * in, as a browser session does: its role reads admin and its scope fleet, and at every use it
   * grants what the person holds then, never more. It ends the hub's session lifetime after it was
   * issued, whether it is used or not (it has no idle limit), and it may create tokens of the kind
   * api.
   */
  login,
}

model TokenCreate is Create<Token, "TokenCreate">;

/** A token as it is created: the only response that carries its secret value. */
model TokenIssued {
  ...Token;

  /** The bearer value. Shown only here; no read returns it. */
  @visibility(Lifecycle.Read)
  secret: string;
}

enum TokenSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
  expiresAt: "expiresAt",
  expiresAtDesc: "-expiresAt",
}

@route("/tokens")
@tag("Access")
interface Tokens {
  /**
   * Issue a token. The response is the only place its secret value appears. A retry with the same
   * Idempotency-Key and body creates nothing and gets 409, naming the token the first request
   * created: the secret is not shown a second time.
   */
  @operationId("createToken")
  @post
  create(...IdempotencyKeyHeader, @bodyRoot token: TokenCreate):
    | CreatedOnce<TokenIssued>
    | CommonErrors
    | ProblemResponse<409>
    | ProblemResponse<422>;

  @operationId("listTokens")
  @get
  list(
    ...PageParams,
    @query sort?: TokenSort = TokenSort.createdAt,
    @query(#{ explode: true }) role?: Role[],
    @query(#{ explode: true }) createdBy?: string[],
  ): PageResponse<Token> | CommonErrors;

  /** Read one token, without its secret value. */
  @operationId("getToken")
  @get
  @route("/{id}")
  get(@path id: string): {
    @statusCode statusCode: 200;
    @body body: Token;
  } | CommonErrors | ProblemResponse<404>;

  /** Revoke a token. A second delete gives 404. */
  @operationId("deleteToken")
  @delete
  @route("/{id}")
  delete(@path id: string): NoContent | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Login tokens

/** What minosctl sends to turn the one-time code of a browser sign-in into a token. */
model LoginCodeExchange {
  /** The one-time code the hub sent to minosctl's loopback address at the end of the sign-in. */
  @minLength(1)
  @maxLength(128)
  code: string;

  /** The PKCE code verifier (RFC 7636) whose S256 challenge minosctl sent when it started the sign-in. */
  @minLength(43)
  @maxLength(128)
  @pattern("^[A-Za-z0-9._~-]+$")
  codeVerifier: string;

  /** The port on 127.0.0.1 that minosctl listened on and named when it started the sign-in. */
  @minValue(1024)
  @maxValue(65535)
  port: int32;
}

@route("/login-tokens")
@tag("Access")
interface LoginTokens {
  /**
   * Finish `minosctl login`: exchange the one-time code of a browser sign-in, with the verifier of
   * its PKCE challenge, for a token of the kind login. It takes no credential: the code and the
   * verifier are the credential. A code works once, for about two minutes, only with the verifier and
   * the port it was issued for. Every request whose body the contract accepts uses the code up, and a
   * code that does not work, for whatever reason, gets 400 with one fixed detail; a body the contract
   * refuses gets the contract's 400 and leaves the code as it was. The response is the only place the
   * token's secret value appears.
   */
  @operationId("exchangeLoginCode")
  @post
  @useAuth(NoAuth)
  exchange(@bodyRoot body: LoginCodeExchange): {
    @statusCode statusCode: 200;

    /** The body carries a value that is shown once: no cache, shared or private, may keep it. */
    @header("Cache-Control") cacheControl: "no-store";

    @body body: TokenIssued;
  } | ProblemResponse<400> | ProblemResponse<500> | ProblemResponse<503>;
}

// ---------------------------------------------------------------------------
// The caller

/** How the caller presented themselves. */
enum CallerKind {
  /** A person signed in through the browser, with the hub's session cookie. */
  user,

  /** A token the hub issued. */
  token,
}

/**
 * A role on every cluster or on the listed ones, as the hub decides it for this caller now. A role
 * binding of scope labels is shown here as the clusters it covers now, with scope clusters.
 */
model Grant {
  role: Role;
  scope: Scope;

  /** The clusters the grant covers when scope is clusters; empty when scope is fleet. */
  clusterIds: string[];
}

/**
 * What the hub found in the ID token's groups claim (the claim the hub is configured to read) at the
 * person's last sign-in. Only a present claim gives groups.
 */
enum GroupsClaimState {
  /** The claim was a list of strings or one string. Values the hub could not take are counted in groupsLeftOut. */
  present,

  /** The ID token did not have the claim: the provider does not send it to this client, or not without a scope. */
  absent,

  /**
   * The ID token named the claim in `_claim_names`: the provider sent it as an aggregated or
   * distributed claim, to be fetched elsewhere. The hub never fetches it and takes no groups.
   */
  distributed,

  /** The claim was neither a string nor a list. The hub takes no groups. */
  malformed,
}

/** The signed-in person, as the identity provider described them at their last sign-in. */
model CallerPerson {
  /** The issuer URL of the identity provider. */
  issuer: string;

  /** The subject (the "sub" claim) at that issuer. */
  subject: string;

  displayName?: string;
  email?: string;

  /**
   * The groups of the person's last sign-in that the hub still takes into account. The hub learns of
   * groups only at a sign-in, and stops believing them after a time it is configured with: the list
   * is then empty until the person signs in again.
   */
  groups: string[];

  /**
   * The state of the groups claim at the last sign-in, which says why groups may be empty. Not given
   * when the hub has no record of it: the person has not signed in since the hub began to keep it.
   * It describes that sign-in also after its groups have stopped counting.
   */
  groupsClaim?: GroupsClaimState;

  /**
   * How many values of a present claim the hub left out: not text, empty, longer than 255 bytes, or
   * past the first 200. Given together with groupsClaim.
   */
  @minValue(0)
  groupsLeftOut?: int32;
}

/**
 * The hub-issued token that made the call, by its id: never its secret value. (Named "issued"
 * because no property of a response is named like a credential.)
 */
model CallerIssued {
  id: string;
  description: string;
}

/**
 * Who the caller is and what they may do, as the hub established it for this one request. It
 * carries no credential: no session, no token value, nothing of the identity provider's tokens.
 */
model Caller {
  kind: CallerKind;

  /** The user id: the signed-in person, or the user who created the token. */
  userId: string;

  /** Present when kind is user. */
  person?: CallerPerson;

  /** Present when kind is token. */
  issued?: CallerIssued;

  /**
   * What the caller may do. A person holds their role bindings, those of their groups, and any grant
   * the hub is configured with. A token holds what both its own grant and its creator allow now,
   * never more than its creator. Empty when the caller may do nothing yet.
   */
  grants: Grant[];

  /**
   * When the credential stops working by itself: for a token its expiry; for a session the earlier of
   * its fixed end and the end of its idle time, counted from its last recorded use. The hub records a
   * use at most once a minute, so between recordings this may be up to a minute early.
   */
  expiresAt: utcDateTime;
}

@route("/me")
@tag("Access")
interface Me {
  /**
   * Read who the caller is and what they may do. Any accepted credential may call it, also one that
   * is granted nothing. Without one the answer is 401: there is no anonymous caller.
   */
  @operationId("getMe")
  @get
  get(): {
    @statusCode statusCode: 200;
    @body body: Caller;
  } | CommonErrors;
}

// ---------------------------------------------------------------------------
// Audit log

enum ActorKind {
  user,
  token,

  /** The hub itself, for example a scheduled job. */
  system,

  /**
   * A caller the hub cannot name. A request without a valid credential is refused and leaves no
   * entry, so this kind appears only where the hub runs without sign-in.
   */
  anonymous,
}

/** Who did something. */
model Actor {
  kind: ActorKind;

  /** The user or token id; absent for system and anonymous. */
  @maxLength(128)
  id?: string;

  /**
   * How a person reads who it was: a user's e-mail address from their last sign-in, else their
   * display name, as the hub's record of the user holds it when the object is read (an
   * Idempotency-Key replay included). Both are as the identity provider sent them, not verified by
   * the hub: a person who can change their e-mail at the provider can show another's, so a client
   * shows the id beside it. Given on an intent's savedBy, an apply request's and an upgrade
   * request's requestedBy and canceledBy, and an audit event's actor, to whoever may read that object; absent for tokens,
   * system, anonymous, a user with neither, and a user the hub no longer has. A client shows the id
   * when it is absent.
   */
  @visibility(Lifecycle.Read)
  @maxLength(255)
  name?: string;
}

/** The object an audited action was about. */
model AuditResource {
  /** The resource collection, for example "clusters". */
  @maxLength(64)
  type: string;

  /**
   * The object, when the call made or found one. The id in the path of a call that found nothing is
   * not recorded: it is something the caller typed.
   */
  @maxLength(128)
  id?: string;
}

enum AuditOutcome {
  success,
  denied,
  failed,
}

/**
 * One entry of the audit log: a change, a sign-in or sign-out, or an attempt that failed or was
 * denied. The log is append-only: no operation changes or deletes an entry. Request bodies are never
 * recorded.
 *
 * Only a caller with an accepted credential leaves an entry. A request without one (401), one whose
 * credential could not be checked (503), and a request that matches no operation, are not recorded,
 * so that nobody can write to the log without a credential. A call that changes nothing whatever it
 * answers (validateIntentText, formatIntentText, a dry run of revertClusterIntent) is not recorded
 * either, unless it was refused before it ran (a 400 of the contract's checks, a 403). Every string of an entry is bounded.
 */
model AuditEvent {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  time: utcDateTime;
  actor: Actor;

  /** The client address as the hub saw it. */
  @maxLength(64)
  sourceAddress?: string;

  /** The User-Agent of the request, cut to 256 bytes. */
  @maxLength(256)
  userAgent?: string;

  /** What was done: the operationId of the API call, or "signIn", "signOut". */
  @maxLength(64)
  action: string;

  resource?: AuditResource;

  /** The request id, for matching with the hub's logs. */
  @maxLength(128)
  requestId?: string;

  outcome: AuditOutcome;

  /** The HTTP status of the response. */
  @minValue(100)
  @maxValue(599)
  status: int32;

  /**
   * Why it was denied or failed; for an entry of the action changeClusterLabels, the role bindings
   * whose reach the change of a cluster's labels changed.
   */
  @maxLength(256)
  reason?: string;
}

enum AuditEventSort {
  time: "time",
  timeDesc: "-time",
}

@route("/audit-events")
@tag("Access")
interface AuditEvents {
  /** List the audit log, newest first by default. */
  @operationId("listAuditEvents")
  @get
  list(
    ...PageParams,
    @query sort?: AuditEventSort = AuditEventSort.timeDesc,
    @query(#{ explode: true }) action?: string[],
    @query(#{ explode: true }) actorId?: string[],
    @query(#{ explode: true }) resourceType?: string[],
    @query(#{ explode: true }) resourceId?: string[],
    @query(#{ explode: true }) outcome?: AuditOutcome[],

    /** Entries at or after this time. */
    @query since?: utcDateTime,

    /** Entries before this time. */
    @query until?: utcDateTime,

    /**
     * A search: words separated by spaces, each found as a part, ignoring case, in the entry's
     * action, actor (its kind and id, and a user's display name or e-mail address), resource type
     * or id, outcome or reason.
     */
    @query @maxLength(200) q?: string,
  ): PageResponse<AuditEvent> | CommonErrors;

  @operationId("getAuditEvent")
  @get
  @route("/{id}")
  get(@path id: string): {
    @statusCode statusCode: 200;
    @body body: AuditEvent;
  } | CommonErrors | ProblemResponse<404>;
}
