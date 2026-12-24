// Config imports: the cluster's whole configuration read on an operator's request, after Talos's
// own redaction, and saved as the cluster's intent.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** Where a config import is. New values may be added; a client shows the state's name for one it does not know. */
@extension("x-enum-varnames", #["ConfigImportStatePending", "ConfigImportStateReading", "ConfigImportStateReady", "ConfigImportStateFailed", "ConfigImportStateExpired"])
enum ConfigImportState {
  /** Made; the agent has not taken it yet. */
  pending,

  /** The agent is reading the machines. */
  reading,

  /** Every machine asked for was read, or said why not: the proposal can be read and saved. */
  ready,

  /** The import ended without a proposal: failure says why. */
  failed,

  /** The values were dropped (an hour after the read): the import can no longer be read or saved. */
  expired,
}

/** Why a config import failed. New values may be added; a client shows the detail for one it does not know. */
@extension("x-enum-varnames", #["ConfigImportFailureImportForbidden", "ConfigImportFailureAgentTooOld", "ConfigImportFailureAgentLost", "ConfigImportFailureNoMachineRead", "ConfigImportFailureTooLarge", "ConfigImportFailureReadRefused"])
enum ConfigImportFailure {
  /** The cluster's owner forbade imports in the cluster (the agent's setting): nothing was read. */
  importForbidden,

  /** The cluster's agent does not read configurations for imports: it is older than this hub. */
  agentTooOld,

  /** The agent was not connected, or stopped answering, before it sent the read. */
  agentLost,

  /** No machine asked for could be read. */
  noMachineRead,

  /** The read is larger than the hub takes (the detail gives the bound). */
  tooLarge,

  /** The hub refused what the agent sent, twice: a read that does not fit the import. The hub's log names the rule. Importing again is safe; when it fails the same way, update the agent or the hub. */
  readRefused,
}

/** Why one machine was not read. New values may be added. */
@extension("x-enum-varnames", #["ConfigImportMachineReasonUnreachable", "ConfigImportMachineReasonUnreadable", "ConfigImportMachineReasonPrivateKey", "ConfigImportMachineReasonSecretCopied"])
enum ConfigImportMachineReason {
  /** The agent could not reach the machine's Talos API. */
  unreachable,

  /** The machine's configuration could not be read or parsed by the agent's Talos library. */
  unreadable,

  /** The machine's configuration holds a private key outside a field Talos redacts: nothing of it was sent. */
  privateKey,

  /** A value Talos redacts is also written where Talos does not redact it (a file, an environment, an argument): nothing of it was sent. */
  secretCopied,
}

/** One machine of a config import. */
model ConfigImportMachine {
  /** The machine, by its id among the cluster's machines. */
  machineId: string;

  /** True when its configuration was read and is in the proposal. */
  read: boolean;

  /** Why it was not read, when read is false. */
  reason?: ConfigImportMachineReason;
}

/**
 * The cluster's whole configuration read on an operator's request. The agent reads every machine
 * asked for, removes every value Talos's own redaction removes and every value the cluster's
 * identity is made of, leaves out the image fields that upgrades own, and sends the rest. The
 * owner's free text (files, environments, manifests, extension configuration) is sent as written:
 * a secret the owner wrote there is the owner's text, as in the intent. A machine whose
 * configuration holds a private key outside a redacted field is not sent at all. The hub keeps
 * the values for one hour after the read, then drops them (expired); only operators and admins of
 * the cluster read them. A cluster keeps its newest 20 imports.
 */
model ConfigImport {
  /** Identifier assigned by the server; never given to another object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The cluster read. */
  @visibility(Lifecycle.Read)
  clusterId: string;

  @visibility(Lifecycle.Read)
  state: ConfigImportState;

  /** Why the import failed, when state is failed. */
  @visibility(Lifecycle.Read)
  failure?: ConfigImportFailure;

  /** The machines asked for, by id; absent when every machine of the cluster was. */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machineIds?: string[];

  /**
   * The Talos version whose defaults the machines' settings were asked to be read against; absent
   * when the agent takes the one the cluster's configuration is closest to.
   */
  @visibility(Lifecycle.Read)
  contract?: TalosLine;

  /** Each machine asked for and whether it was read; empty until the agent sent the read. */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machines: ConfigImportMachine[];

  /** Who made the import. */
  @visibility(Lifecycle.Read)
  requestedBy: Actor;

  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /** When the hub received the read. */
  @visibility(Lifecycle.Read)
  readAt?: utcDateTime;

  /** When the values are dropped: an hour after the read. Absent before the read. */
  @visibility(Lifecycle.Read)
  expiresAt?: utcDateTime;
}

/** The fields a client sends to make an import. */
model ConfigImportCreate {
  /**
   * The machines to read, by id, each once; each a machine of the cluster when the import is made.
   * Absent: every machine of the cluster.
   */
  @minItems(1)
  @maxItems(256)
  machineIds?: string[];

  /**
   * Read the machines' settings against Talos's defaults of this version, a line this hub knows:
   * the proposal is then a difference from that base. Absent: the agent takes
   * the version the cluster's configuration is closest to. An agent that cannot read against it
   * says so per machine (unknownContract), and nothing is proposed.
   */
  contract?: TalosLine;
}

/** Why a value of a machine's configuration is not in the proposal's text as a value. */
@extension("x-enum-varnames", #["ConfigImportKeptReasonSecret", "ConfigImportKeptReasonIdentity", "ConfigImportKeptReasonOwnedByUpgrades"])
enum ConfigImportKeptReason {
  /** Talos's own redaction removes it: it stays on the machine and the text marks it `!kept`. */
  secret,

  /** The cluster's identity (its id, name and endpoint, a machine's type): it stays on the machine and the text marks it `!kept`. */
  identity,

  /** An image the Kubernetes or Talos upgrades own: not in the text at all, taken from the machine at every apply. */
  ownedByUpgrades,
}

/** A path whose value stays on the machines. */
model ConfigImportKept {
  /**
   * The document, as the intent's paths name it: its kind, "kind/name" for a named document,
   * "v1alpha1" for the machine configuration.
   */
  @maxLength(256)
  document: string;

  /** The field path in the document, as the intent's paths are written. */
  @maxLength(1024)
  path: string;

  reason: ConfigImportKeptReason;

  /** On how many of the machines read. */
  @minValue(1)
  machines: int32;
}

/** One part of a config import's proposal: the intent's text, or one targeted layer. */
model ConfigImportPart {
  /** The machines the part reaches: absent for the intent's text, which reaches every machine. */
  target?: IntentLayerTarget;

  /** The part as YAML text; a save would keep it. */
  @minLength(1)
  @maxLength(262144)
  patches: string;

  /**
   * The field paths the text names: 0 for a part that only keeps documents
   * its machines hold with no field the text writes (a document of its
   * header alone).
   */
  @minValue(0)
  paths: int32;

  /** The machines the part reaches. */
  @minValue(1)
  machines: int32;
}

/** Why a part is not in the proposal. */
// The Go names say whose values they are: "refused" alone is also a field of the intent.
@extension("x-enum-varnames", #["IntentImportPartRefused", "IntentImportPartNotWritten"])
enum IntentImportPartRefusal {
  /** A save would refuse the part's text: refused lists the refused parts. */
  refused,

  /**
   * The part's values cannot be written as one text: the report has a value at a path and another
   * value under it (a path that is both a value and a map). No text is made; nothing of it is saved.
   */
  notWritten,
}

/** A part left out of the proposal, with why. */
model IntentImportRefusedPart {
  /** The machines the part would have reached: absent for the intent's text. */
  target?: IntentLayerTarget;

  /** Why the part is left out. */
  reason: IntentImportPartRefusal;

  /** For refused: the refused parts of the part's text, as a save would list them; never a value. Empty otherwise. */
  @maxItems(100)
  refused: IntentRefusedPart[];
}

/**
 * The intent the import proposes: the differences from the defaults Talos generates for one version
 * (contract) that together give every machine read its own configuration back, with `!kept` where a
 * value stays on the machine. A value equal on every machine read goes to the text; equal on every
 * machine of a role but not on all, to that role's layer; the rest to the machine's own layer. A list
 * is placed whole. Each part is checked as a save would check it. When a machine gave no settings,
 * settings says why and there are no parts.
 */
model ConfigImportProposal {
  importId: string;
  clusterId: string;
  readAt: utcDateTime;

  /** The intent version the save would replace; absent when the cluster has no intent. */
  replacesVersion?: int64;

  /** The parts, in the order they take effect: the text, then the role layers, then the machines' layers by machine id. */
  @maxItems(101)
  parts: ConfigImportPart[];

  /** Parts a save would refuse, with why; a proposal with any cannot be saved. */
  @maxItems(101)
  refusedParts: IntentImportRefusedPart[];

  /** The paths whose values stay on the machines, by document and path. At most 4096. */
  @maxItems(4096)
  kept: ConfigImportKept[];

  /** The machines read: the version the save makes covers them (a machine not covered is left by Apply). */
  @minItems(1)
  @maxItems(256)
  machineIds: string[];

  /** What applying the proposal would change on the machines read, before it is saved. */
  check: ConfigImportCheck;

  /** The contract of the Talos base the parts are a difference from; absent when settings is not ready. */
  contract?: TalosLine;

  /**
   * Each version whose defaults the agent measured against the first
   * control plane read, sorted, with how many lines of settings it leaves; the fewest is the
   * version the cluster's configuration is closest to. One to import again with (contract).
   */
  @maxItems(16)
  contracts?: ConfigImportContractSize[];

  /** Whether settings could be proposed. When not ready, the proposal holds no parts and cannot be saved. */
  settings: ConfigImportSettings;
}

/** How far one version's defaults are from a machine's configuration, as the agent measured. */
model ConfigImportContractSize {
  contract: TalosLine;

  /** Lines of settings the difference from that version's defaults takes. */
  @minValue(0)
  lines: int32;

  /**
   * True when the hub would refuse the settings of that version: the difference would hold a value
   * Talos redacts, and an import against it gives no settings.
   */
  refused: boolean;
}

/** Whether a config import's read gives a proposal. New values may be added. */
@extension("x-enum-varnames", #["ConfigImportSettingsReady", "ConfigImportSettingsMissing", "ConfigImportSettingsMixedContracts"])
enum ConfigImportSettingsState {
  /** Every machine read has settings of one contract: the parts are proposed. */
  ready,

  /** A machine read has no settings: without lists it with the agent's reason. */
  settingsMissing,

  /** The machines' settings are of different contracts (contracts lists them): differences from different bases. */
  mixedContracts,
}

/** A machine read without settings. */
model ConfigImportSettingsWithout {
  @maxLength(64)
  machineId: string;

  /** The agent's or the hub's word for why; absent from an agent that sends no settings. */
  @maxLength(64)
  reason?: string;
}

/** Whether a config import's read gives settings to propose, and why not. */
model ConfigImportSettings {
  state: ConfigImportSettingsState;

  /** On settingsMissing: the machines without settings. */
  @maxItems(256)
  without?: ConfigImportSettingsWithout[];

  /** On mixedContracts: the contracts the machines name, sorted. */
  @maxItems(16)
  contracts?: TalosLine[];
}

/**
 * The proposal held against its own read: each machine read is rendered from the parts that reach
 * it and compared with its read, as the cluster's comparison compares. Ids and counts only.
 */
model ConfigImportCheck {
  /** Machines on which applying the proposal would change nothing. */
  @minValue(0)
  unchanged: int32;

  /** Machines on which it would change something, with how many paths. */
  @maxItems(256)
  changing: ConfigImportCheckMachine[];

  /** Machines the hub could not render or compare, by id. */
  @maxItems(256)
  notChecked: string[];
}

/** A machine applying a proposal would change. */
model ConfigImportCheckMachine {
  @maxLength(64)
  machineId: string;

  /** The paths that would change. */
  @minValue(1)
  paths: int32;
}

/** Why a config import cannot be read as a proposal or saved (409). New values may be added. */
@extension("x-enum-varnames", #["ConfigImportConflictNotReady", "ConfigImportConflictNotAvailable", "ConfigImportConflictRefusedParts", "ConfigImportConflictIntentChanged", "ConfigImportConflictNoIntent", "ConfigImportConflictNotResolved", "ConfigImportConflictMachineCovered", "ConfigImportConflictDescribedCluster", "ConfigImportConflictTooLarge", "ConfigImportConflictSettingsNotReady", "ConfigImportConflictNoVersions"])
enum ConfigImportConflict {
  /** The import is not ready yet. */
  notReady,

  /** The import failed or its values were dropped. */
  notAvailable,

  /** Some part would be refused at save: refusedParts lists them. */
  refusedParts,

  /** The cluster's intent changed after the import was read: import again. */
  intentChanged,

  /** Machines are added to an intent, and the cluster has none, or one of an old form: save the import instead. */
  noIntent,

  /**
   * The machines cannot be added: the agent did not render one of them in the import, no edit gives
   * one its own configuration and leaves the others as they were, or the result is a text the hub
   * refuses (the detail says which).
   */
  notResolved,

  /** A machine to add is already in the configuration. */
  machineCovered,

  /**
   * The cluster has a description: only the description writes its intent. Push the description,
   * or delete it first.
   */
  describedCluster,

  /**
   * A save: the intent made from the import would be more than the cluster's agent reads at once
   * (the detail gives the sizes; the problem type is https://minosd.io/problems/intent-too-large).
   */
  tooLarge,

  /**
   * A save, or a description: the read gives no settings to propose (a machine without settings,
   * or settings of different contracts); the proposal's settings says which.
   */
  settingsNotReady,

  /** A description: no machine of the cluster reports a released Talos or kubelet version to name. */
  noVersions,
}

/** The machines to add to the intent from an import's read. */
model ConfigImportResolution {
  /** The cluster's current intent version; the resolution makes the next one. */
  @minValue(1)
  intentVersion: int64;

  /**
   * Machines the import read that the version does not cover: each one's values that differ from
   * what reaches it, Talos's defaults included, by the agent's rendering in the read, go into its
   * own layer, and the version covers it, so the version made changes nothing on it. Refused (409
   * notResolved) when the agent did not render the machine (an intent with layers by labels or by a
   * machine's keys), and when the version covers machines by a description's keys.
   */
  @minItems(1)
  @maxItems(256)
  addMachines: string[];
}

/** One part of the intent a resolution changes or makes. */
model ConfigImportResolutionPart {
  /** The layer changed; absent for the intent's text and for a layer made. */
  @maxLength(64)
  layerId?: string;

  /** For a layer made: the machine it is for. */
  @maxLength(64)
  machineId?: string;

  /** The part's text after the resolution; empty where the part is left with nothing. */
  @maxLength(1048576)
  text: string;
}

/**
 * The parts a resolution would change, computed and checked as a resolution is, and not saved.
 * Holds the cluster's configuration in clear, Talos's secrets excepted.
 */
model ConfigImportResolutionPlan {
  @minValue(1)
  intentVersion: int64;

  @maxItems(101)
  parts: ConfigImportResolutionPart[];
}

model ConfigImportProblem {
  ...Problem;
  conflict: ConfigImportConflict;
}

@error
model ConfigImportConflictResponse {
  @statusCode statusCode: 409;
  @header contentType: "application/problem+json";
  @body body: ConfigImportProblem;
}

/** The fields a client sends to save an import. */
model ConfigImportSave {
  /**
   * The cluster's current intent version, when it has one: the save replaces that intent whole
   * (its text and every layer). Absent when the cluster has no intent.
   */
  @minValue(1)
  intentVersion?: int64;
}

enum ConfigImportSort {
  createdAt: "createdAt",
  createdAtDesc: "-createdAt",
}

@route("/clusters/{clusterId}/config-imports")
@tag("Config imports")
interface ConfigImports {
  /**
   * Ask the cluster's agent to read the machines' configurations for an import. Returns at once,
   * pending; poll it until ready or failed. Operators and admins of the cluster. Nothing changes in
   * the cluster.
   */
  @operationId("createConfigImport")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader, @bodyRoot request: ConfigImportCreate):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: ConfigImport;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<422>;

  /** List the cluster's imports, newest first. */
  @operationId("listConfigImports")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: ConfigImportSort = ConfigImportSort.createdAtDesc,
  ): PageResponse<ConfigImport> | CommonErrors | ProblemResponse<404>;

  /** Read one import. */
  @operationId("getConfigImport")
  @get
  @route("/{id}")
  get(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: ConfigImport;
      }
    | CommonErrors
    | ProblemResponse<404>;

  /** Drop an import and its values at once. Deleting a deleted import is 404. */
  @operationId("deleteConfigImport")
  @delete
  @route("/{id}")
  delete(...ClusterPath, @path id: string): {
    @statusCode statusCode: 204;
  } | CommonErrors | ProblemResponse<404>;

  /**
   * The intent the import proposes. Operators and admins of the cluster: it holds the cluster's
   * configuration in clear, Talos's secrets excepted.
   */
  @operationId("getConfigImportProposal")
  @get
  @route("/{id}/proposal")
  proposal(
    ...ClusterPath,
    @path id: string,
  ):
    | {
        @statusCode statusCode: 200;
        @body body: ConfigImportProposal;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ConfigImportConflictResponse;

  /**
   * The settings the import proposes as the files of a cluster description over `base: generated`:
   * the machines read, and the texts with their tags, as the export of a cluster whose intent is
   * those settings. The way a described cluster moves from the `base: imported` of an earlier release: its description alone
   * writes its intent, so nothing is saved here; the files are reviewed and pushed. Made at each
   * read; stores nothing. intentVersion is the version a push would replace. Operators and admins
   * of the cluster.
   */
  @operationId("getConfigImportDescription")
  @get
  @route("/{id}/description")
  description(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: DescriptionExport;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ConfigImportConflictResponse;

  /**
   * What a resolution would change, without saving it. Operators and admins of the cluster.
   */
  @operationId("planConfigImportResolution")
  @post
  @route("/{id}/resolution-plan")
  planResolution(...ClusterPath, @path id: string, @bodyRoot request: ConfigImportResolution):
    | {
        @statusCode statusCode: 200;
        @body body: ConfigImportResolutionPlan;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ConfigImportConflictResponse
    | IntentRefusedResponse;

  /**
   * Add machines the import read to the intent, as its next version. The hub renders every machine
   * before and after: nothing changes on any machine. Operators and admins of the cluster.
   */
  @operationId("resolveConfigImport")
  @post
  @route("/{id}/resolution")
  resolve(...ClusterPath, @path id: string, ...IdempotencyKeyHeader, @bodyRoot request: ConfigImportResolution):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: ClusterIntent;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ConfigImportConflictResponse
    | IntentRefusedResponse;

  /**
   * Save the proposal as the cluster's intent: one new version holding its text
   * and every layer, replacing the intent's text and layers when the cluster has one
   * (intentVersion must name it). Operators and admins of the cluster.
   */
  @operationId("saveConfigImport")
  @post
  @route("/{id}/save")
  save(...ClusterPath, @path id: string, ...IdempotencyKeyHeader, @bodyRoot request: ConfigImportSave):
    | {
        @statusCode statusCode: 201;
        @header("Location") location: string;
        @body body: ClusterIntent;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ConfigImportConflictResponse
    | IntentRefusedResponse;
}
