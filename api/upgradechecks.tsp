// Checks of an upgrade before a request for it: the owner asks the agent of a
// cluster in the manage mode what a request would find now. The agent runs
// the start of a request, up to and with its plan, and changes nothing. What
// comes back are words of closed lists and the names of objects, never a value
// of a manifest and never the name of a Secret.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** Where a check of an upgrade is. New values may be added; a client shows the state's name for one it does not know. */
@extension(
  "x-enum-varnames",
  #["UpgradeCheckPending", "UpgradeCheckChecking", "UpgradeCheckReady", "UpgradeCheckFailed", "UpgradeCheckExpired"]
)
enum UpgradeCheckState {
  /** Made; the agent has not taken it yet. */
  pending,

  /** The agent is checking. */
  checking,

  /** The agent answered: refusedBecause, findings and manifests say what it found. */
  ready,

  /** The check ended without an answer: failure says why. It says nothing of the upgrade. */
  failed,

  /** An hour passed since the answer: it was dropped, and the check is made again. */
  expired,
}

/** Why a check of an upgrade ended without an answer. New values may be added; a client shows the word for one it does not know. */
@extension("x-enum-varnames", #["UpgradeCheckFailureAgentLost", "UpgradeCheckFailureTimedOut", "UpgradeCheckFailureSuperseded"])
enum UpgradeCheckFailure {
  /** The agent was not connected, or stopped answering, before it sent the answer. */
  agentLost,

  /** The agent did not end the check in five minutes. */
  timedOut,

  /** An upgrade request of the cluster was given to the agent meanwhile: it looks at everything itself. */
  superseded,
}

/** What an upgrade of Kubernetes finds that its version removes. */
@extension("x-enum-varnames", #["UpgradeFindingFlag", "UpgradeFindingFeatureGate", "UpgradeFindingAdmissionPlugin", "UpgradeFindingApi"])
enum UpgradeFindingKind {
  /** A flag a control plane component or a kubelet is given; the version does not know it, and the component does not start with it. */
  flag,

  /** A feature gate a component is given; the version does not know it, and the component does not start with it. */
  featureGate,

  /** An admission plugin the API server is given; the version does not know it, and the API server does not start with it. */
  admissionPlugin,

  /** A version of an API the version no longer serves, and objects of it the cluster holds. */
  api,
}

/** A machine a finding was made on. */
model UpgradeFindingMachine {
  /** The machine's address as the agent names it. */
  @minLength(1)
  @maxLength(64)
  machine: string;

  /** The hub's id of that machine, when the cluster's view has a machine at that address. */
  machineId?: string;
}

/**
 * Something the version removes and the cluster uses. A request is refused for it unless the caller
 * accepts it by its name (acceptedFindings of the request).
 */
model UpgradeFinding {
  /** What a request accepts it by: kind, component and value joined by `/`. The machines are not part of it. */
  @minLength(1)
  @maxLength(256)
  name: string;

  kind: UpgradeFindingKind;

  /** The component given the flag, the gate or the plugin. Absent for an API. */
  @maxLength(256)
  component?: string;

  /** The flag, the gate, the plugin, or the API as resource.version.group. */
  @maxLength(256)
  value: string;

  /** The machines it was found on; empty for an API. */
  @maxItems(256)
  machines: UpgradeFindingMachine[];

  /** How many objects of the API the cluster holds. Absent for the other kinds. */
  @minValue(1)
  objects?: int32;
}

/** What the sync of the bootstrap manifests would do with an object. */
@extension("x-enum-varnames", #["ManifestChangeCreate", "ManifestChangeChange", "ManifestChangeDelete"])
enum ManifestChangeAction {
  /** The object is not there: the sync creates it. */
  create,

  /** The object is there and differs from the manifest: the sync writes the manifest over it. */
  change,

  /** The sync of an earlier upgrade made the object, and no manifest names it now: the sync deletes it. */
  delete,
}

/** An object the sync of the bootstrap manifests would write: what it is, never what it holds. */
model ManifestChange {
  action: ManifestChangeAction;

  /** The object's API group. Absent for the core group. */
  @maxLength(253)
  group?: string;

  @minLength(1)
  @maxLength(253)
  kind: string;

  /** Absent for an object of no namespace. */
  @maxLength(253)
  `namespace`?: string;

  /** Absent for a Secret: a bootstrap token's name holds the token's id. */
  @maxLength(253)
  name?: string;
}

/**
 * A check of an upgrade: what a request for this version would find now, looked at by the cluster's
 * agent with the code that runs a request, and nothing changed. A request looks at everything again
 * before it changes any machine, so an answer is a preview, never a permission.
 *
 * The answer is kept for an hour, then dropped (expired). A cluster keeps its newest 20 checks.
 */
model UpgradeCheckRequest {
  /** Identifier assigned by the server; never given to another object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The cluster checked. */
  @visibility(Lifecycle.Read)
  clusterId: string;

  @visibility(Lifecycle.Read)
  kind: UpgradeKind;

  /** The version checked. */
  @visibility(Lifecycle.Read)
  @maxLength(64)
  toVersion: string;

  /** The check allows a pre-release toVersion. */
  @visibility(Lifecycle.Read)
  allowPreRelease: boolean;

  /** The machines checked, by id; absent for every machine of the cluster. */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machineIds?: string[];

  @visibility(Lifecycle.Read)
  state: UpgradeCheckState;

  /** Why the check has no answer, when state is failed. */
  @visibility(Lifecycle.Read)
  failure?: UpgradeCheckFailure;

  /**
   * State ready: the word a request made now would be refused with, findings aside: the words of
   * refusedBecause of an upgrade request. Absent when nothing would refuse it. With it, findings and
   * manifests may be incomplete: the agent stops where a request would.
   */
  @visibility(Lifecycle.Read)
  @pattern("^[a-zA-Z]{1,64}$")
  refusedBecause?: string;

  /** The machine refusedBecause is about. Absent when it is of the request whole. */
  @visibility(Lifecycle.Read)
  refusedOn?: UpgradeFindingMachine;

  /** State ready, kind kubernetes: what the version removes and the cluster uses. Empty before the answer. */
  @visibility(Lifecycle.Read)
  @maxItems(64)
  findings: UpgradeFinding[];

  /** There are more findings than the 64 named: a request cannot accept them all. */
  @visibility(Lifecycle.Read)
  findingsMore: boolean;

  /**
   * State ready, kind kubernetes: what the sync of the bootstrap manifests that ends a request would
   * write. The kube-proxy DaemonSet a request moves is among them. Empty before the answer.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  manifests: ManifestChange[];

  /** There are more manifests than the 256 named. */
  @visibility(Lifecycle.Read)
  manifestsMore: boolean;

  /** The agent could compare the manifests: false before the answer, with refusedBecause, for kind talos, and when they could not be read. */
  @visibility(Lifecycle.Read)
  manifestsRead: boolean;

  /** Who asked for the check. */
  @visibility(Lifecycle.Read)
  requestedBy: Actor;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /** When the hub received the answer. */
  @visibility(Lifecycle.Read)
  checkedAt?: utcDateTime;

  /** When the answer is dropped: an hour after it. Absent before it. */
  @visibility(Lifecycle.Read)
  expiresAt?: utcDateTime;
}

/** The fields a client sends to ask for a check of an upgrade. */
model UpgradeCheckRequestCreate {
  kind: UpgradeKind;

  /** The version to check, as toVersion of an upgrade request: the same rules refuse it (422). */
  @minLength(1)
  @maxLength(64)
  toVersion: string;

  /** Allow toVersion to be a pre-release. */
  allowPreRelease?: boolean = false;

  /** The machines a request would name, as machineIds of an upgrade request. Absent: every machine of the cluster. */
  @minItems(1)
  @maxItems(256)
  machineIds?: string[];
}

enum UpgradeCheckSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/clusters/{clusterId}/upgrade-checks")
@tag("Upgrade checks")
interface UpgradeChecks {
  /**
   * Ask the cluster's agent what an upgrade request for this version would find now. Returns at once,
   * pending; poll it or follow the event stream until it is ready or failed. Operators and admins of
   * the cluster. Nothing changes in the cluster. What refuses an upgrade request before it is given to
   * the agent refuses a check of it too, with the same conflict or rule; an agent of an earlier release,
   * which answers no check, gets 409 agentCannotCheck.
   */
  @operationId("createUpgradeCheck")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader, @bodyRoot request: UpgradeCheckRequestCreate):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: UpgradeCheckRequest;
      }
    | CommonErrors
    | ProblemResponse<404>
    | UpgradeConflictResponse
    | UpgradeCreateRefusedResponse;

  /** List the cluster's checks, newest first by default. */
  @operationId("listUpgradeChecks")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: UpgradeCheckSort = UpgradeCheckSort.createdAtDesc,
  ): PageResponse<UpgradeCheckRequest> | CommonErrors | ProblemResponse<404>;

  /** Read one check. */
  @operationId("getUpgradeCheck")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: UpgradeCheckRequest;
      }
    | CommonErrors
    | ProblemResponse<404>;

  /** Drop a check and its answer at once. Deleting a deleted check is 404. */
  @operationId("deleteUpgradeCheck")
  @delete
  @route("/{id}")
  delete(...ClusterPath, @path id: string): {
    @statusCode statusCode: 204;
  } | CommonErrors | ProblemResponse<404>;
}
