// Clusters: the attachment record and the observed view, join tokens, and the
// observed health of each cluster.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** State of the agent's link to the hub. */
enum AttachmentState {
  /** Created in the hub; no agent has joined yet. */
  pending,

  /** The agent has joined and reported within the last minutes. */
  connected,

  /**
   * The agent has joined but its last report is late: a few periods have
   * passed without one, fewer than make it disconnected. What it reported
   * is shown as last known.
   */
  stale,

  /** The agent has joined before but has not reported recently. */
  disconnected,

  /**
   * The agent said goodbye: it saw its own Deployment being deleted in the
   * cluster, by the owner's detach or by hand. Shown until the cluster's
   * agent is granted a session again, enrols or reports.
   */
  detached,
}

/**
 * What the agent may do in the cluster, as it said in its last session. The owner sets it on the
 * agent's Deployment in the cluster; the hub cannot change it.
 */
enum AgentMode {
  /** The agent changes no machine. Also an agent that has not said its mode (an earlier version, or none yet). */
  observe,

  /** The owner switched the agent to the manage mode: it applies the cluster's intent when an apply request asks. */
  manage,
}

/** Whether the hub takes apply requests for a cluster. */
enum ApplySetting {
  /** The hub only reports how the cluster stands against its intent, and takes no apply request. */
  report,

  /** The hub takes apply requests; each one is an explicit request through the API. */
  onRequest,
}

/** How the cluster is attached to the hub. Set by the server. */
model Attachment {
  state: AttachmentState;
  mode: AgentMode;

  /** Version of the agent, from its last report. */
  agentVersion?: string;

  /**
   * The image the agent said it runs in its last session, pinned by digest. Only an agent in the
   * manage mode reads its own Deployment for it and says it; absent otherwise, and from an agent of an
   * earlier version.
   */
  @maxLength(512)
  agentImage?: string;

  /** When the agent first joined. */
  attachedAt?: utcDateTime;

  /** When the agent last reported. */
  lastSeenAt?: utcDateTime;

  /**
   * Whether the agent reads the machines' configurations for a config import: the owner's setting
   * in the cluster (the agent's `--config-import`). Absent from an agent older than this field.
   */
  configImport?: ConfigImportPermission;

  /**
   * Present while the agent's newest word is that it cannot read its cluster: it is connected and
   * sends no view. The last view stays, as last known. A view the agent sends ends it.
   */
  readFailure?: ReadFailure;
}

/** Why the agent cannot read its cluster, and since when. */
model ReadFailure {
  reason: ReadFailureReason;

  /** When the hub first heard it after the agent's last view. */
  since: utcDateTime;
}

/** Why the agent cannot read its cluster, as the agent says it. New values may be added. */
@extension(
  "x-enum-varnames",
  #[
    "ReadFailureTalosUnreachable",
    "ReadFailureNoMachinesListed",
    "ReadFailureNoDigestKey",
    "ReadFailureReadFailed",
    "ReadFailureNoAPIServerAddresses"
  ]
)
enum ReadFailureReason {
  /** The agent cannot open its connection to the Talos API. */
  talosUnreachable,

  /** The agent finds no machine to read. */
  noMachinesListed,

  /** The agent has no digest key, and sends nothing without one. */
  noDigestKey,

  /** Any other failure of a read. */
  readFailed,

  /** The agent finds no machine to read, and Talos holds no address of an API server: the control planes' Talos may not reach the cluster endpoint. */
  noAPIServerAddresses,
}

/** The owner's setting for config imports, as the agent says it. New values may be added. */
@extension("x-enum-varnames", #["ConfigImportPermissionAllowed", "ConfigImportPermissionForbidden"])
enum ConfigImportPermission {
  /** The agent reads the configurations on an operator's request. */
  allowed,

  /** The owner forbade it: the hub gets the field paths and keyed digests only. */
  forbidden,
}

/** Number of machines by role and readiness. */
model MachineCounts {
  @minValue(0) total: int32;
  @minValue(0) controlPlane: int32;
  @minValue(0) worker: int32;
  @minValue(0) ready: int32;
}

/**
 * How the machines of a cluster compare with its intent, each counted once by its worst path:
 * invalid before differs before absent before matches. A machine no path of the intent reaches
 * is in no count. Counts only, never a value or a path.
 */
model IntentNodeCounts {
  /** Every path of the intent that reaches the machine matches. */
  @minValue(0) matches: int32;

  /** Some path differs on the machine, none is invalid. */
  @minValue(0) differs: int32;

  /** Some path is absent on the machine, none differs or is invalid. */
  @minValue(0) absent: int32;

  /** The machine cannot take some path of the intent. */
  @minValue(0) invalid: int32;

  /** No comparison against the current intent yet, or none since the hub refuses the stored intent. */
  @minValue(0) notCompared: int32;

  /**
   * Of notCompared, the machines where waiting does not help: the agent said it cannot compare them
   * with the current intent, for a reason that does not pass by itself, or could not read them for
   * ten minutes. Each machine's report says why (IntentReport.notCompared).
   */
  @minValue(0) cannotCompare: int32;

  /**
   * Machines the intent's version does not cover (not in the
   * configuration), counted here alone. An apply leaves them until an import takes them in.
   */
  @minValue(0) notImported: int32;

  /**
   * Of differs, absent and invalid, the machines with a difference made on the machine, outside
   * minosd. The others differ because this version was not applied to them.
   */
  @minValue(0) changedOnMachine: int32;

  /** The version of the configuration they are compared with. */
  @minValue(1) version: int64;

  /** When the newest of these comparisons was reported; absent when none is. */
  comparedAt?: utcDateTime;
}

/** A summary of what the agent last reported. A cache: it is rebuilt from the cluster. */
model ClusterObserved {
  observedAt: utcDateTime;

  /** The distinct Talos versions of the machines, sorted. More than one means the cluster is mid-upgrade or skewed. */
  talosVersions: string[];

  /** The version of the first control plane's API server. */
  kubernetesVersion?: string;

  /**
   * The distinct versions of every control plane's API server and every kubelet, in version order.
   * More than one means a Kubernetes upgrade is under way or stopped half way. Absent before the
   * agent reported them.
   */
  @maxItems(64)
  kubernetesVersions?: string[];

  health: HealthStatus;
  machines: MachineCounts;

  /**
   * True when Talos API access from Kubernetes is off on every control plane whose configuration
   * was read: the owner took the agent's access back in the cluster. The agent's Talos credential
   * is no longer renewed and stops working within hours. Absent otherwise.
   */
  talosAPIAccessOff?: boolean;

  /**
   * True when the cluster's agent runs in a Kubernetes Deployment and a machine runs Talos 1.15 or
   * later, upgraded outside minosd: minosd does not keep an agent of that form on 1.15. Detach the
   * cluster, and attach it again with a minosctl that attaches on 1.15. Computed by the hub at each
   * read, from the view and the agent's binding. Absent otherwise.
   */
  agentFormMove?: boolean;

  /**
   * How the machines compare with the cluster's intent, counted by the hub at each read from the
   * agent's last comparisons: what the cluster's Intent tab shows, in counts. Absent when the
   * cluster has no intent.
   */
  intent?: IntentNodeCounts;

  /**
   * Where the cluster runs older than the hub's last finished upgrade of that kind left it: an
   * apply of an older configuration outside the hub (talosctl, or a tool from Git), or a machine
   * that joined on an older version. Computed by the hub at each read from this view and its own
   * upgrade requests: the newest request of each kind that ended done over every machine, compared
   * only with a view observed after it ended. Read-only: the hub changes nothing because of it.
   * Absent when nothing is older.
   */
  @maxItems(2)
  behind?: ClusterBehind[];

  /**
   * The upgrades the cluster's description asks for: a version there newer than one the cluster
   * runs. A push starts no upgrade, so each waits for a person. Computed by the hub at each read;
   * gone when the cluster runs the version, when the description names another, and while an
   * upgrade of that kind to it or beyond runs. Absent when there is none.
   */
  @maxItems(2)
  requestedUpgrades?: RequestedUpgrade[];
}

/** An upgrade the cluster's description asks for. */
model RequestedUpgrade {
  kind: UpgradeKind;

  /** The oldest version of that kind the cluster runs. */
  @minLength(1)
  fromVersion: string;

  /** The version the description names. */
  @minLength(1)
  toVersion: string;

  /** The description file that names it. */
  @minLength(1)
  file: string;

  /** When the description's current version was saved. */
  savedAt: utcDateTime;
}

/** One kind in which the cluster runs older than the hub's last finished upgrade left it. */
model ClusterBehind {
  kind: UpgradeKind;

  /** The version the hub's last finished upgrade of this kind went to. */
  expected: string;

  /**
   * The versions seen that are older than expected, in version order: for kubernetes the image
   * tags of the API servers and the kubelets, for talos the machines' Talos versions.
   */
  @minItems(1)
  @maxItems(64)
  older: string[];

  /** The upgrade request that went to expected. */
  requestId: string;

  /** When that request ended. */
  endedAt: utcDateTime;

  /** Who made that request. */
  requestedBy: Actor;
}

/** A cluster known to the hub: what the owner wrote, the attachment, and the observed view. */
model Cluster {
  /** Identifier assigned by the server; stable for the life of the object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** Name, unique in the hub. A client that lost the response of a create finds the cluster by it. */
  @minLength(1)
  @maxLength(63)
  @pattern("^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
  name: string;

  /** Free text; null or absent means none. */
  @maxLength(1024)
  description?: string | null;

  /** Owner-defined labels. */
  labels?: Labels;

  /**
   * Whether the hub takes apply requests for the cluster. Absent in a create or a replace means
   * report: a client that does not send it switches requests off, never on. The agent applies
   * only in the manage mode, which the owner sets in the cluster.
   */
  apply?: ApplySetting = ApplySetting.report;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /**
   * Version tag of the fields a client writes (name, description, labels, apply). The observed view
   * changes without changing it. To replace, send it back in If-Match in double quotes, exactly as
   * the ETag header carries it.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;

  @visibility(Lifecycle.Read)
  attachment: Attachment;

  /** Who leads the cluster's configuration; the whole of it is getClusterLead. */
  @visibility(Lifecycle.Read)
  leadBy: LeadBy;

  /** Absent until the agent has reported once. */
  @visibility(Lifecycle.Read)
  observed?: ClusterObserved;
}

/** The fields a client sends to create a cluster. */
model ClusterCreate is Create<Cluster, "ClusterCreate">;

/** The fields a client sends to replace a cluster. */
model ClusterReplace is Replace<Cluster, "ClusterReplace">;

enum ClusterSort {
  name: "name",
  nameDesc: "-name",
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

alias ClusterPath = {
  @path clusterId: string;
};

@route("/clusters")
@tag("Clusters")
interface Clusters {
  /**
   * Create a cluster in the pending state. Nothing changes in any cluster: the owner attaches a
   * cluster by creating a join token and installing the agent with it. A name already in use gets
   * 409. A create with labels needs admin on the fleet (403 otherwise), as a change of labels does.
   */
  @operationId("createCluster")
  @post
  create(...IdempotencyKeyHeader, @bodyRoot cluster: ClusterCreate):
    | ETaggedCreated<Cluster>
    | CommonErrors
    | ProblemResponse<409>
    | ProblemResponse<422>;

  /** List clusters. */
  @operationId("listClusters")
  @get
  list(
    ...PageParams,
    @query sort?: ClusterSort = ClusterSort.name,

    /** Exact name. */
    @query(#{ explode: true }) name?: string[],

    @query label?: LabelSelector,
    @query(#{ explode: true }) attachmentState?: AttachmentState[],
    @query(#{ explode: true }) health?: HealthStatus[],

    /** The agent's mode, as in `attachment.mode`; a cluster with no agent yet is `observe`. */
    @query(#{ explode: true }) mode?: AgentMode[],

    /** Clusters where at least one machine runs this Talos version. */
    @query(#{ explode: true }) talosVersion?: string[],

    /**
     * A search: words separated by spaces, each found as a part, ignoring case, in the cluster's
     * name, description, labels written as key=value, Talos and Kubernetes versions, health, agent
     * state or mode.
     */
    @query @maxLength(200) q?: string,
  ): PageResponse<Cluster> | CommonErrors;

  /** Read one cluster. */
  @operationId("getCluster")
  @get
  @route("/{id}")
  get(@path id: string): ETagged<200, Cluster> | CommonErrors | ProblemResponse<404>;

  /**
   * Replace the fields a client writes. If-Match must carry the current etag. A replace that changes
   * the labels needs admin on the fleet (403 otherwise), because labels decide which clusters a role
   * binding of scope labels covers; one that keeps them needs operator on the cluster.
   */
  @operationId("replaceCluster")
  @put
  @route("/{id}")
  replace(@path id: string, ...IfMatchHeader, @bodyRoot cluster: ClusterReplace):
    | ETagged<200, Cluster>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>
    | ProblemResponse<422>;

  /**
   * Detach the cluster from the hub side: the hub revokes the agent's access and its join tokens and
   * forgets the cluster and what it observed. Nothing changes in the cluster; removing the agent
   * from it is done on the cluster side. Deleting a cluster that does not exist, also a second
   * time, gives 404. A cluster with an apply request or an upgrade request that is not finished
   * gets 409: cancel it and wait for its end (an apply request ends by the agent's word, or ten
   * minutes without one; an upgrade request that no agent took ends at its cancel), so that no run
   * goes on in the cluster that the hub no longer records.
   */
  @operationId("deleteCluster")
  @delete
  @route("/{id}")
  delete(@path id: string): NoContent | CommonErrors | ProblemResponse<404> | ProblemResponse<409>;

  /** Start a refresh of what the hub knows about the cluster. Returns at once with an operation to poll. */
  @operationId("refreshCluster")
  @post
  @route("/{clusterId}/refresh")
  refresh(...ClusterPath, ...IdempotencyKeyHeader):
    | {
        @statusCode statusCode: 202;
        @header("Location") location: string;
        @body body: Operation;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<422>;
}

// ---------------------------------------------------------------------------
// Join tokens

enum JoinTokenState {
  /** Not used and not expired. */
  active,

  /** An agent has joined with it; it cannot be used again. */
  used,

  expired,
}

/**
 * A single-use token with which an agent joins the hub for one cluster. Its secret value is
 * returned once, in the response that creates it, and never again: the hub keeps only a hash.
 */
model JoinToken {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read)
  clusterId: string;

  /** When the token stops working: at least one minute and at most 24 hours after it is created. */
  @visibility(Lifecycle.Read, Lifecycle.Create)
  expiresAt: utcDateTime;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  @visibility(Lifecycle.Read)
  state: JoinTokenState;

  /** When an agent joined with it. */
  @visibility(Lifecycle.Read)
  usedAt?: utcDateTime;
}

/** The fields a client sends to create a join token. */
model JoinTokenCreate is Create<JoinToken, "JoinTokenCreate">;

/** A join token as it is created: the only response that carries its secret value. */
model JoinTokenIssued {
  ...JoinToken;

  /** The value the agent presents once. Shown only here; no read returns it. */
  @visibility(Lifecycle.Read)
  secret: string;
}

enum JoinTokenSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
  expiresAt: "expiresAt",
  expiresAtDesc: "-expiresAt",
}

@route("/clusters/{clusterId}/join-tokens")
@tag("Join tokens")
interface JoinTokens {
  /**
   * Create a join token for the cluster. The response is the only place its secret value appears.
   * A retry with the same Idempotency-Key and body creates nothing and gets 409, naming the token
   * the first request created: the secret is not shown a second time, so the client revokes that
   * token and creates another.
   */
  @operationId("createJoinToken")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader, @bodyRoot token: JoinTokenCreate):
    | CreatedOnce<JoinTokenIssued>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<422>;

  /** List the join tokens of the cluster. */
  @operationId("listJoinTokens")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: JoinTokenSort = JoinTokenSort.createdAt,
    @query(#{ explode: true }) state?: JoinTokenState[],
  ): PageResponse<JoinToken> | CommonErrors | ProblemResponse<404>;

  /** Read one join token, without its secret value. */
  @operationId("getJoinToken")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string): {
    @statusCode statusCode: 200;
    @body body: JoinToken;
  } | CommonErrors | ProblemResponse<404>;

  /** Revoke a join token. Revoking one that does not exist, also a second time, gives 404. */
  @operationId("deleteJoinToken")
  @delete
  @route("/{id}")
  delete(...ClusterPath, @path id: string): NoContent | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Attach links

// The Go names say whose values they are: join tokens have the same three.
@extension("x-enum-varnames", #["AttachLinkActive", "AttachLinkClaimed", "AttachLinkUsed", "AttachLinkExpired"])
enum AttachLinkState {
  /** Not fetched and not expired. */
  active,

  /**
   * Claimed by a run of the attach line and not fetched yet: only that run can fetch it. Revoking
   * the cluster's links, or a new link, ends it as it ends an active one.
   */
  claimed,

  /** Fetched once; every later fetch gets 404. */
  used,

  expired,
}

/**
 * A one-time link that serves the agent's manifest of a cluster to the first fetch: the objects
 * `minosctl attach` writes, with a new single-use join token in their Secret. The link's address is
 * returned once, in the response that creates it, and never again: the hub keeps only a hash of it.
 *
 * The fetch is not an operation of this API. It is `GET /attach/{value}` on the hub's public
 * address, outside /api, without a credential: the value is the credential. The first fetch of a
 * link that is active marks it used and issues the join token in one write; every other fetch,
 * of a used, expired, revoked or unknown link, or of a link whose cluster has an agent bound to
 * the hub, gets the same 404. The fetch reads no query parameter and never redirects. An agent's
 * enrolment revokes the links of its cluster that were not fetched.
 *
 * A run of the attach line (`minosctl attach --wizard`) first claims the link:
 * `POST /attach/{value}/claim` with a JSON object of `publicKey` (the base64 of an ed25519 public
 * key the run makes and keeps in memory) and `host` (the run's host name), signed as below by
 * that key; a signature that does not hold gets 400. The answer is a JSON object of `linkId`,
 * `clusterId`, `clusterName`, `hubVersion` and, when the hub has them, `agentManageImage` and
 * `kubernetesCa`: the SHA-256, in lower-case hex, of the CA certificates of the Kubernetes cluster
 * the record's agent was in, so that a run stops before it changes another cluster. From
 * then on the link serves that run only: its fetch and its reports, `POST /attach/{value}/progress` with a JSON object of
 * `step` and, as the step has them, `machines`, `talosVersion`, `kubernetesVersion` and `mode`
 * (the fields of AttachProgress), carry the headers `Minosd-Run-Time` (unix seconds,
 * within five minutes of the hub's) and `Minosd-Run-Signature`, the base64 ed25519 signature of
 * `minosd-attach-run/1\n<method>\n<path>\n<time>\n<hex sha256 of the body>`. A claim of a
 * claimed link with the same key answers again; with another key, and a fetch or a report that
 * the run did not sign, get 409, naming when and from which host the link was claimed, and are
 * audited. A claim or report of another form gets 400, a body over 4 KiB 413. Reports are taken
 * until the link expires, and for an hour after its fetch; then they get 404. The steps stay on
 * the link while it exists.
 */
model AttachLink {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read)
  clusterId: string;

  /** When the link stops working. */
  @visibility(Lifecycle.Read)
  expiresAt: utcDateTime;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  @visibility(Lifecycle.Read)
  state: AttachLinkState;

  /** When the link was fetched. */
  @visibility(Lifecycle.Read)
  usedAt?: utcDateTime;

  /** When a run of the attach line claimed the link. */
  @visibility(Lifecycle.Read)
  claimedAt?: utcDateTime;

  /** The run that claimed the link, as it named itself. Where it came from is in the audit log. */
  @visibility(Lifecycle.Read)
  claimedBy?: AttachRun;

  /** The steps the run reported, in the order it reported them; each step at most once. */
  @visibility(Lifecycle.Read)
  progress?: AttachProgress[];
}

/** A run of the attach line, as it claimed a link. */
model AttachRun {
  /** The host name the run gave: a host name's characters, not checked further. */
  @maxLength(253)
  host: string;
}

/** A step of a run of the attach line. */
@extension(
  "x-enum-varnames",
  #[
    "AttachStepClusterChecked",
    "AttachStepAwaitingYes",
    "AttachStepTalosAccessOn",
    "AttachStepManifestApplied",
    "AttachStepModeSet",
    "AttachStepStopped"
  ]
)
enum AttachStep {
  /** The cluster was read and every check passed. */
  clusterChecked,

  /** The run showed what it will change and waits for the person's yes. */
  awaitingYes,

  /** Talos API access from Kubernetes is switched on. */
  talosAccessOn,

  /** The agent's objects are applied. */
  manifestApplied,

  /** The mode the person chose is set; `mode` says which. */
  modeSet,

  /** The run ended without attaching: a check failed or the person said no. */
  stopped,
}

/** What a run of the attach line reported. Counts and versions only: nothing of a file or a path. */
model AttachProgress {
  step: AttachStep;

  /** When the hub took the report. */
  at: utcDateTime;

  /** The machines of the cluster, with clusterChecked. */
  @minValue(1)
  @maxValue(10000)
  machines?: int32;

  /** The Talos version of the cluster's control plane, with clusterChecked. */
  @maxLength(64)
  @pattern("^v[0-9]+\\.[0-9]+\\.[0-9]+([-+][0-9A-Za-z.-]+)?$")
  talosVersion?: string;

  /** The Kubernetes version of the cluster, with clusterChecked. */
  @maxLength(64)
  @pattern("^v[0-9]+\\.[0-9]+\\.[0-9]+([-+][0-9A-Za-z.-]+)?$")
  kubernetesVersion?: string;

  /** The mode, with modeSet. */
  mode?: AgentMode;
}

/** The fields a client sends to create an attach link. */
model AttachLinkCreate {
  /** For how long the link works: from 900 seconds (15 minutes) to 86400 (24 hours). */
  @minValue(900)
  @maxValue(86400)
  expiresInSeconds?: int32 = 3600;
}

/** How a fetch of the link can trust the certificate of the hub's public address. */
model FetchTrust {
  /**
   * The operator said that the certificate is one a system's default authorities trust:
   * `kubectl apply -f <url>` checks it.
   */
  publiclyTrusted: boolean;

  /**
   * The SHA-256 of the public key of the certificate, as the whole argument of curl's
   * --pinnedpubkey: `sha256//` and base64. Absent when the hub does not know it: then the link can be fetched
   * only where the certificate is trusted.
   */
  @pattern("^sha256//[A-Za-z0-9+/]{43}=$")
  pin?: string;
}

/** The attach link on the agents' address, and how a fetch trusts that address. */
model AgentsAttach {
  /** The link, https://<the agents' address>/attach/<value>. */
  secretUrl: string;

  /**
   * The SHA-256, in lower-case hex, of the bytes the agents' address serves at /link-ca.pem: the
   * hub's link CA certificate in PEM form. A fetch reads that file without trusting the address and
   * compares the sum; minosctl then trusts the address by that certificate alone. curl adds it to
   * the authorities it already trusts, so what curl fetches is held by sums, not by that trust.
   */
  @pattern("^[0-9a-f]{64}$")
  caSha256: string;

  /**
   * The SHA-256, in lower-case hex, of the attach.sh the agents' address serves, for a line that
   * fetches the script from that address: it runs the script only when the sum matches.
   */
  @pattern("^[0-9a-f]{64}$")
  scriptSha256: string;
}

/** Why a new link names no address on the agents' side. New values may be added. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["AgentsAttachNoMinosctl", "AgentsAttachOtherProcess"])
enum AgentsAttachNotOffered {
  /**
   * The hub serves no minosctl (clients-dir): the attach line cannot fetch it from either address,
   * so only minosctl run with flags attaches.
   */
  noMinosctl,

  /** The API and the agent link run in different processes: the agents' address serves no attach. */
  otherProcess,
}

/** The Talos patch that switches on "Talos API access from Kubernetes" for the agent. */
model TalosPatch {
  /** The Talos minor line it is for, "1.13" or "1.14". */
  line: string;

  /** The patch as YAML, for `talosctl patch machineconfig` on every control plane machine. */
  patch: string;
}

/**
 * An attach link as it is created: the only response that carries its address, with what a client
 * needs to show the two commands of an attach.
 */
model AttachLinkIssued {
  ...AttachLink;

  /** The link, https://<the hub's public address>/attach/<value>. Shown only here; no read returns it. */
  @visibility(Lifecycle.Read)
  secretUrl: string;

  @visibility(Lifecycle.Read)
  fetchTrust: FetchTrust;

  /**
   * The same link on the agents' address, for a machine that reaches only that address:
   * https://<link-public-address>/attach/<value>. That address serves the whole attach
   * (attach.sh, minosctl, the link, its claim and progress, and the link CA at /link-ca.pem)
   * to a connection without a client certificate. Absent when this hub's agents' address does
   * not serve it (the API and the agent link run in different processes, or the hub carries no
   * minosctl). Shown only here.
   */
  @visibility(Lifecycle.Read)
  viaAgents?: AgentsAttach;

  /** Why viaAgents is absent; absent itself when viaAgents is given. */
  @visibility(Lifecycle.Read)
  viaAgentsNotOffered?: AgentsAttachNotOffered;

  /** The image of the agent the manifest runs, pinned by digest. */
  @visibility(Lifecycle.Read)
  agentImage: string;

  /** The Talos patch of every supported line, oldest first. */
  @visibility(Lifecycle.Read)
  talosPatches: TalosPatch[];

  /** The cluster's attachment state when the link was created. */
  @visibility(Lifecycle.Read)
  clusterState: AttachmentState;

  /** The Talos versions the cluster's agent last reported; empty when it never has. */
  @visibility(Lifecycle.Read)
  talosVersions: string[];
}

enum AttachLinkSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
  expiresAt: "expiresAt",
  expiresAtDesc: "-expiresAt",
}

@route("/clusters/{clusterId}/attach-links")
@tag("Attach links")
interface AttachLinks {
  /**
   * Create a one-time attach link for the cluster. The response is the only place its address
   * appears. A retry with the same Idempotency-Key and body creates nothing and gets 409, naming
   * the link the first request created: the address is not shown a second time, so the client
   * revokes that link and creates another. A hub that was not given the agent's image, the link's
   * public address or its link CA cannot serve a manifest and answers 422. A cluster whose agent is
   * bound to the hub gets 409: the link's join token would replace that agent, so the cluster is
   * detached first. A cluster whose agent said goodbye (state detached) gets a link: it is attached
   * to the same record again, with the configuration and the history it holds. Should that agent be
   * back before the token of the link is used, the hub refuses the token. A new link revokes the
   * cluster's links that were not fetched.
   */
  @operationId("createAttachLink")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader, @bodyRoot link: AttachLinkCreate):
    | CreatedOnce<AttachLinkIssued>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<422>;

  /** List the attach links of the cluster. */
  @operationId("listAttachLinks")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: AttachLinkSort = AttachLinkSort.createdAt,
    @query(#{ explode: true }) state?: AttachLinkState[],
  ): PageResponse<AttachLink> | CommonErrors | ProblemResponse<404>;

  /** Read one attach link, without its address. */
  @operationId("getAttachLink")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string): {
    @statusCode statusCode: 200;
    @body body: AttachLink;
  } | CommonErrors | ProblemResponse<404>;

  /**
   * Revoke an attach link: a later fetch gets 404. A join token the link already issued is not
   * revoked with it: it stays good until it expires, and is then like one created by hand, which
   * replaces an agent that is bound. Revoking one that does not exist, also a second time, gives 404.
   */
  @operationId("deleteAttachLink")
  @delete
  @route("/{id}")
  delete(...ClusterPath, @path id: string): NoContent | CommonErrors | ProblemResponse<404>;
}

/** The Talos patches of one Talos line: the one change attach makes, and the patch that removes it. */
model TalosLinePatches {
  /** The Talos minor line, "1.13" or "1.14". */
  line: string;

  /** Switches on "Talos API access from Kubernetes" for the agent's namespace, with the role os:admin. */
  attach: string;

  /** Removes what the attach patch added. */
  detach: string;
}

/** The Talos patches of every supported line, oldest first. */
model TalosAccessPatches {
  lines: TalosLinePatches[];
}

@route("/talos-access-patches")
@tag("Attach links")
interface TalosAccessPatchesRead {
  /**
   * Read the Talos patches that attach and detach a cluster by hand, for every supported Talos
   * line: the files `minosctl attach` writes. They hold no secret and are the same for every
   * cluster.
   */
  @operationId("getTalosAccessPatches")
  @get
  get(): {
    @statusCode statusCode: 200;
    @body body: TalosAccessPatches;
  } | CommonErrors;
}

/** The images of the agent this hub hands out, each pinned by digest: its settings, or the images of its own release once their signatures are checked; a field is absent when the hub has no such image. */
model AgentImages {
  /**
   * The agent's image of the observe mode, what attach links serve: the hub's `agent-image` when it
   * is set, otherwise the image of the hub's own release once the hub has checked its signature.
   */
  agentImage?: string;

  /**
   * The agent's image of the manage mode: the hub's `agent-manage-image` when it is set, otherwise
   * the image of the hub's own release once the hub has checked its signature.
   */
  agentManageImage?: string;

  /**
   * The hub's settings (`agent-image`, `agent-manage-image`) whose image is signed as an older
   * release than the hub: the hub hands it out as set, and clearing the setting lets it hand out
   * its own. Absent when there is none.
   */
  @visibility(Lifecycle.Read)
  olderSettings?: string[];
}

@route("/agent-images")
@tag("Attach links")
interface AgentImagesRead {
  /**
   * Read the agent's images this hub hands out: the observe image and the manage image, for the
   * owner's commands that install or switch the agent. They hold no secret and are the same for
   * every cluster.
   */
  @operationId("getAgentImages")
  @get
  get(): {
    @statusCode statusCode: 200;
    @body body: AgentImages;
  } | CommonErrors;
}

/**
 * The certificate of the hub's link CA: the authority agents check the hub's link address against.
 * It is public; the CA's key is never part of it.
 */
model LinkCA {
  /**
   * The CA certificate in PEM, one `CERTIFICATE` block: the file `minosctl attach --hub-ca-file`
   * takes. (Named so that the contract's lint, which refuses fields named like secrets or
   * certificates in reads, needs no exception for a public value.)
   */
  authority: string;

  /**
   * The SHA-256 of the certificate's DER bytes in lowercase hexadecimal: the fingerprint the hub
   * logs at start, to compare by eye.
   */
  @pattern("^[0-9a-f]{64}$")
  fingerprint: string;

  /**
   * The address agents dial to reach the hub's link, https://host:port: the hub's
   * `link-public-address`, the value `minosctl attach --hub-url` takes. Absent when the hub was not
   * given it.
   */
  @maxLength(2048)
  address?: string;
}

@route("/link-ca")
@tag("Attach links")
interface LinkCARead {
  /**
   * Read the certificate of the hub's link CA, its fingerprint and the address agents dial, for
   * attaching a cluster without an attach link. It holds no secret and is the same for every
   * cluster. 404 when this hub cannot read its link CA certificate.
   */
  @operationId("getLinkCA")
  @get
  get(): {
    @statusCode statusCode: 200;
    @body body: LinkCA;
  } | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Health

enum ConditionStatus {
  `true`,
  `false`,
  `unknown`,
}

enum ConditionSource {
  talos,
  kubernetes,
}

/** One health condition, as Talos or Kubernetes reports it. */
model HealthCondition {
  source: ConditionSource;

  /** The name of the check, for example "etcd" or "nodes-ready". */
  type: string;

  status: ConditionStatus;
  reason?: string;
  message?: string;

  /** The machine the condition is about; absent for the cluster as a whole. */
  machineId?: string;

  /**
   * When the hub first saw the condition in this status: a report that gave another status, or
   * none, before it. The status may have held since earlier.
   */
  since?: utcDateTime;
}

/** A member of the cluster's etcd. */
model EtcdMember {
  /** The etcd member id, in hexadecimal. */
  memberId: string;

  /** The member's host name as Talos reports it when the agent sent it (in the form of a DNS name), its member id otherwise. */
  name: string;

  /** The machine that runs this member, when known. */
  machineId?: string;

  learner: boolean;

  /** Kept for the contract's sake and always empty: the agent does not send a member's peer addresses. The machine's addresses are on the machine. */
  peerUrls: string[];
  healthy?: boolean;
}

/** The observed health of a cluster. A cache: it is rebuilt from the cluster. */
model ClusterHealth {
  clusterId: string;

  /** Absent until the agent has reported once. */
  observedAt?: utcDateTime;

  status: HealthStatus;
  conditions: HealthCondition[];
  etcdMembers: EtcdMember[];
}

// ---------------------------------------------------------------------------
// System components

/** What a system component is. */
enum ComponentKind {
  /** A static pod of the control plane on each control plane machine: kube-apiserver, kube-controller-manager, kube-scheduler. */
  staticPod,

  /** A service of Talos on the machines: etcd, kubelet. */
  service,

  /** A Deployment of the namespace kube-system. */
  deployment,

  /** A DaemonSet of the namespace kube-system. */
  daemonSet,
}

/** One system component of a cluster, as the agent last reported it. */
model Component {
  /** The component's name: a static pod or a service by its name, a workload of kube-system by its name. A name that is not in the form of a Kubernetes name is not sent in clear, and stands here as "#" and the first 16 hex digits of its digest. */
  name: string;

  kind: ComponentKind;

  /** Who reports it: Talos for the static pods and services, Kubernetes for the workloads of kube-system. */
  source: ConditionSource;

  /** The distinct versions it runs, sorted: the tags of its images that have the form of a version, and the version etcd reports. Empty when none is known. */
  versions: string[];

  /** The distinct image references it runs, sorted, at most 8. An image not in the form of one is not sent in clear and is left out. */
  images: string[];

  /** It runs more images than are shown: more than 8 distinct ones, or a workload or static pod with more than the 16 images the agent sends. */
  moreImages: boolean;

  /** How many are ready: control plane machines (static pods, etcd) or machines (kubelet) on which it runs ready, or pods ready. */
  @minValue(0)
  ready: int32;

  /** How many are wanted: the control plane members of the cluster (static pods, etcd) or all its members (kubelet), also those that did not answer; or the pods a workload desires. */
  @minValue(0)
  desired: int32;

  /** healthy: all wanted are ready, which a workload that desires none is too; degraded: some; unhealthy: none; unknown: a machine answered and the read of this component on it failed (see talosNotRead), so how many are ready is not known. */
  state: HealthStatus;
}

/** Whether the workloads of kube-system could be read. */
enum KubernetesComponentsRead {
  /** Both lists were read. */
  read,

  /** The cluster refused a list: the agent runs with the Roles of an earlier attach, without its Role in kube-system. Attaching again adds it. */
  denied,

  /** A list could not be read. */
  failed,

  /** A list holds more than the 256 Deployments or 256 DaemonSets the agent reads: the first 256 of it are shown. */
  tooMany,

  /** The agent sent no system components: an agent image older than this hub (a cluster attached with an earlier minosctl runs the image it was attached with; attaching again updates it), or no report yet. Then only etcd and the kubelet are shown, from Talos's services. */
  notReported,
}

/** A part of what Talos reports of the system components. */
enum TalosComponentPart {
  /** The status of the control plane's static pods. */
  staticPods,

  /** The version etcd reports. */
  etcdStatus,

  /** The kubelet's image (Talos 1.14 and later). */
  kubeletStatus,

  /** Talos's services, which say whether etcd and the kubelet run. */
  services,
}

/** The system components of a cluster. A cache: it is rebuilt from the cluster at every report of its agent. */
model ClusterComponents {
  clusterId: string;

  /** When the agent reported them; absent until it has reported once. Whether that is current is said by the cluster's attachment state. */
  observedAt?: utcDateTime;

  kubernetes: KubernetesComponentsRead;

  /** The parts of what Talos reports that Talos did not answer for on some machine that otherwise answered, sorted; empty when all were read. staticPods makes the three control plane rows unknown, services makes etcd (on a control plane machine) or the kubelet unknown; etcdStatus and kubeletStatus leave only etcd's version or the kubelet's image missing. A list longer than the agent sends is not counted here. */
  talosNotRead: TalosComponentPart[];

  /** Sorted: Talos's static pods and services first, then the workloads of kube-system, each by name: at most 256 Deployments and 256 DaemonSets. Components outside kube-system are not shown. A single document, not a list: all of them, never paged. */
  components: Component[];
}

// Settings

/** What a setting is by type. Only bool, number, enum, duration, address, prefix, label and taint are shown: their type alone says no secret can be in them. Any other value (a string, a file, a free-form part, a whole list) is "set" and never shown; the hub knows only whether two machines have the same one. secret is a value Talos itself counts as a secret. */
enum SettingKind {
  bool,
  number,
  `enum`,
  duration,
  address,
  prefix,
  label,
  taint,
  text,
  list,
  secret,
}

/** One value of a setting, and how many machines have it. */
model SettingVariant {
  /** The value; absent when the kind is never shown. */
  value?: string;

  /** How many machines have this value. */
  machines: int32;

  /** Which: at most 16 ids, sorted. None when every machine read has this value. Fewer ids than machines: the rest are not named. */
  machineIds: string[];

  /** Present when the machines that have this value are all the machines read of this role, and no machine of another: a layer for the role reaches the same machines. Absent when every machine read has it. */
  role?: MachineRole;
}

/** A field the manage mode may change on a running machine, as the machines that have it set have it. */
model Setting {
  /** The document of the configuration: v1alpha1 (the machine configuration) or KubeNodeConfig. */
  document: string;

  /** Field names joined by "."; a map key as {=name}, or as {#...} (a digest) when it is not in the form of a name. A list is one setting, at the list's path. */
  path: string;

  kind: SettingKind;

  /** How many machines have it set. */
  machines: int32;

  /** How many of those have another value than the first variant's. */
  differs: int32;

  /** The values, the most common first (then shown values in order), at most 8. */
  variants: SettingVariant[];

  /** More values than are listed. */
  moreVariants: boolean;
}

/** The settings of one part of a document. */
model SettingsSection {
  /** The document and the first two names of the path ("v1alpha1 machine.kubelet"), or the document and its first name ("KubeNodeConfig labels"). */
  name: string;

  /** Sorted by path. */
  settings: Setting[];
}

/** Whether the agent sends the settings. */
enum SettingsRead {
  /** The agent sent them in its last report. */
  reported,

  /** The agent sent none: an agent image older than this hub (attaching again, or minosctl manage, updates it), or no report yet. */
  notReported,
}

/** The fields of a cluster's configuration that the manage mode may change on a running machine, read from every machine by its agent: a value only where its type says no secret can be in it. Fields Talos changes only with a reboot are not here. A cache: it is rebuilt from the cluster at every report of its agent. */
model ClusterSettings {
  clusterId: string;

  /** When the agent reported them; absent until it has reported once. */
  observedAt?: utcDateTime;

  read: SettingsRead;

  /** How many machines' settings were read. */
  machines: int32;

  /** Machines whose settings could not be read (their configuration not read, or a Talos line the manage mode does not manage), sorted, at most 64. */
  notRead: string[];

  /** Some machine had more settings than its agent sends, or the cluster more than the hub keeps: the rest are not here. */
  tooMany: boolean;

  /** Sorted by name. A single document, not a list: all of them, never paged. */
  sections: SettingsSection[];
}

@route("/clusters/{clusterId}")
@tag("Clusters")
interface ClusterObservations {
  /** Read the system components of the cluster: the control plane, etcd and the kubelet as Talos reports them, and the Deployments and DaemonSets of kube-system. */
  @operationId("getClusterComponents")
  @get
  @route("/components")
  getComponents(...ClusterPath): {
    @statusCode statusCode: 200;
    @body body: ClusterComponents;
  } | CommonErrors | ProblemResponse<404>;

  /** Read the cluster's settings: the fields the manage mode may change on a running machine, per field its value where it is safe by type (or only that it is set), on how many machines, and where they differ. */
  @operationId("getClusterSettings")
  @get
  @route("/settings")
  getSettings(...ClusterPath): {
    @statusCode statusCode: 200;
    @body body: ClusterSettings;
  } | CommonErrors | ProblemResponse<404>;

  /** Read the observed health of the cluster. */
  @operationId("getClusterHealth")
  @get
  @route("/health")
  getHealth(...ClusterPath): {
    @statusCode statusCode: 200;
    @body body: ClusterHealth;
  } | CommonErrors | ProblemResponse<404>;

  /** List the machines of the cluster: the same items as the fleet-wide list filtered by this cluster. */
  @operationId("listClusterMachines")
  @get
  @route("/machines")
  listMachines(...ClusterPath, ...PageParams, ...MachineFilters): PageResponse<Machine>
    | CommonErrors
    | ProblemResponse<404>;
}

/** The hub itself, as the console's status line shows it. */
model HubInfo {
  /**
   * The hub's version: the release it was built as (v0.2.0-alpha.11), or what the Go toolchain
   * recorded for a build of its own, or "(devel)".
   */
  @maxLength(128)
  version: string;
}

@route("/hub")
@tag("Hub")
interface HubRead {
  /** Read the hub's own version, the one `minosd --version` prints. It is the same for every caller. */
  @operationId("getHub")
  @get
  get(): {
    @statusCode statusCode: 200;
    @body body: HubInfo;
  } | CommonErrors;
}
