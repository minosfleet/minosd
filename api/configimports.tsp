// Config imports: the cluster's whole configuration read on an operator's request, after Talos's
// own redaction, and saved as the cluster's intent in the whole form.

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
   * the proposal in the settings form is then a difference from that base. Absent: the agent takes
   * the version the cluster's configuration is closest to. An agent that cannot read against it
   * says so per machine (unknownContract), and the settings form is not proposed.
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

/** One part of a config import's proposal: the intent's text, or one targeted layer, of the whole form. */
model ConfigImportPart {
  /** The machines the part reaches: absent for the intent's text, which reaches every machine. */
  target?: IntentLayerTarget;

  /** The part as YAML text of the whole form; a save would keep it. */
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

/**
 * The intent the import proposes, in the whole form: the text and layers that together give every
 * machine read its own configuration back, with `!kept` where a value stays on the machine. A
 * value equal on every machine read goes to the text; equal on every machine of a role but not on
 * all, to that role's layer; the rest to the machine's own layer. A list is placed whole. Each
 * part is checked as a save would check it.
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

  /**
   * The form a save of this proposal writes: settings, unless whole was asked for, or no form was
   * and a machine read has no settings.
   */
  form: IntentForm;

  /** Only for the settings form: the contract of the Talos base the parts are a difference from. */
  contract?: TalosLine;

  /**
   * Only for the settings form: each version whose defaults the agent measured against the first
   * control plane read, sorted, with how many lines of settings it leaves; the fewest is the
   * version the cluster's configuration is closest to. One to import again with (contract).
   */
  @maxItems(16)
  contracts?: ConfigImportContractSize[];

  /**
   * Whether settings could be proposed; absent when whole was asked for, or no form was and the hub
   * failed to place the machines' settings. When it is not ready, a
   * proposal asked for as settings holds no parts and cannot be saved, and one asked for with no
   * form is of the whole form.
   */
  settings?: ConfigImportSettings;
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

/** Whether a config import's read gives a proposal in the settings form. New values may be added. */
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

/** What a config import's read gives in the settings form. */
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
@extension("x-enum-varnames", #["ConfigImportConflictNotReady", "ConfigImportConflictNotAvailable", "ConfigImportConflictRefusedParts", "ConfigImportConflictIntentChanged", "ConfigImportConflictNotWhole", "ConfigImportConflictNotCompared", "ConfigImportConflictMachineNotRead", "ConfigImportConflictMachineChanged", "ConfigImportConflictLineNotManaged", "ConfigImportConflictNotPreviewed", "ConfigImportConflictNotADifference", "ConfigImportConflictNotResolved", "ConfigImportConflictMachineCovered", "ConfigImportConflictDescribedCluster", "ConfigImportConflictTooLarge", "ConfigImportConflictSettingsNotReady", "ConfigImportConflictNotThisForm", "ConfigImportConflictNoVersions"])
enum ConfigImportConflict {
  /** The import is not ready yet. */
  notReady,

  /** The import failed or its values were dropped. */
  notAvailable,

  /** Some part would be refused at save: refusedParts lists them. */
  refusedParts,

  /** The cluster's intent changed after the import was read: import again. */
  intentChanged,

  /**
   * A preview or a resolution: the cluster's intent is not of the whole form, or it has none. Of the
   * settings form, a resolution only adds machines.
   */
  notWhole,

  /**
   * A preview: the machine has no comparison of the intent's current version yet, or one that
   * counted paths it did not name.
   */
  notCompared,

  /** A preview: the import did not read the machine. */
  machineNotRead,

  /**
   * A preview: the machine's current comparison names other differences than its read gives (a
   * change made since the read, or a comparison older than the read): import again, or wait for
   * the agent's next comparison.
   */
  machineChanged,

  /** A preview: the machine runs a Talos line the manage mode does not change. */
  lineNotManaged,

  /**
   * A preview the hub cannot make: the diff is too large, or the read or a path cannot be judged.
   */
  notPreviewed,

  /**
   * A resolution: a choice names a path that is not a difference of the machines it names now, or
   * machines that differ there unlike (another value, state or layer): read the differences again.
   */
  notADifference,

  /**
   * A resolution the hub cannot make: no edit of the intent's parts gives the chosen machines the
   * cluster's value and leaves every other path of every machine as it was, or the result is a
   * text the hub refuses (the detail says which).
   */
  notResolved,

  /** A resolution: a machine to add is already in the configuration. */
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
   * A save in the settings form, or a description: the read gives no settings to propose (a machine without settings,
   * or settings of different contracts); the proposal's settings says which.
   */
  settingsNotReady,

  /** The form asked for is neither whole nor settings: an import proposes those two. */
  notThisForm,

  /** A description: no machine of the cluster reports a released Talos or kubelet version to name. */
  noVersions,
}

/**
 * What applying the intent's current version would change on one machine, from an import's read
 * of it. Holds the cluster's configuration and the intent's text in clear, Talos's secrets
 * excepted: operators and admins of the cluster read it.
 */
model ConfigImportPreview {
  @maxLength(64)
  importId: string;

  @maxLength(64)
  machineId: string;

  /** The intent's version the machine's configuration is rendered from. */
  @minValue(1)
  intentVersion: int64;

  /**
   * When the agent read the machine. A preview is given only while the machine's current comparison
   * names the same differences as the read.
   */
  readAt: utcDateTime;

  /**
   * A unified diff of the machine's configuration as read ("a") and as the intent renders it
   * ("b"), in the same form: values that stay on the machine are written `!kept`, image fields
   * upgrades own are left out. Empty when the two are the same. Talos fills some fields in when
   * it takes a configuration: those are not in it.
   */
  @maxLength(4194304)
  diff: string;

  /** Lines the diff removes. */
  @minValue(0)
  removed: int32;

  /** Lines the diff adds. */
  @minValue(0)
  added: int32;

  /** The warnings of what changes on the machine's Talos line, as a request acknowledges them. */
  @maxItems(32)
  warnings: ApplyWarning[];

  /**
   * The paths that change and carry a warning or are never applied, those never applied first; a
   * request that changes one of them is refused.
   */
  @maxItems(100)
  paths: ApplyWarningPath[];

  /**
   * The hub's digest of what this preview was given on: the import, the intent's version and the
   * differences the machine's comparison names. A request echoes it in previewed, and is refused
   * when the machine is no longer compared so.
   */
  @pattern("^[0-9a-f]{64}$")
  previewDigest: string;
}

/** A machine at a difference of an import's read. */
model ConfigImportDifferenceMachine {
  @maxLength(64)
  machineId: string;

  /**
   * Since when the machine's comparisons have named the path in this state (its comparison's
   * since). Absent when its comparison does not name it so, or carries no time.
   */
  since?: utcDateTime;
}

/**
 * One difference of the import's read against the intent's current version, on the machines that
 * hold it alike: the same state, layer and values.
 */
model ConfigImportDifference {
  @maxLength(256)
  document: string;

  /** The field path, as a comparison names it; empty for a whole document on one side only. */
  @maxLength(1024)
  path: string;

  /** differs, absent (the cluster does not hold it) or extra (only the cluster holds it). */
  state: IntentPathState;

  /** The layer whose value the machines are held to; absent for the intent's text, an extra path and a whole document. */
  @maxLength(128)
  layerId?: string;

  @minItems(1)
  @maxItems(256)
  machines: ConfigImportDifferenceMachine[];

  /**
   * What the intent's version renders at the path, as YAML (the subtree under a field, the whole
   * document for a document); absent where it holds nothing there, or where valuesLeftOut.
   */
  @maxLength(65536)
  hub?: string;

  /**
   * What the import read on the machines at the path, as YAML, Talos's secrets written `!kept`;
   * absent where they hold nothing there or above it, or where valuesLeftOut.
   */
  @maxLength(65536)
  cluster?: string;

  /**
   * The machines hold no map at the path, but a value that is not a map above it (the version
   * sets a field under what they hold as a scalar or a list): cluster is that value, and this its
   * path.
   */
  @maxLength(1024)
  clusterAt?: string;

  /**
   * Neither value is given: one is longer than 64 KiB, or the answer's values passed 8 MiB. The
   * preview of a machine shows them.
   */
  valuesLeftOut?: boolean;
}

/**
 * The differences of an import's read against the intent's current version of the whole form,
 * computed by the hub from the read and the intent's texts at each call; stores nothing. Holds the
 * cluster's configuration in clear, Talos's secrets excepted: operators and admins of the cluster
 * read it.
 */
model ConfigImportDifferences {
  @maxLength(64)
  importId: string;

  @minValue(1)
  intentVersion: int64;

  readAt: utcDateTime;

  /** In the order the machines were read, each machine's documents before its fields. */
  @maxItems(1000)
  differences: ConfigImportDifference[];

  /** Differences beyond the list's bound (each counted once, whatever its machines). */
  @minValue(0)
  leftOut: int32;

  /** Machines the import read that the version does not cover (not in the configuration). */
  @maxItems(256)
  notCovered: string[];

  /** Machines the version covers that the import did not read. */
  @maxItems(256)
  notRead: string[];

  /**
   * Machines read and covered without a comparison of the current version (or one that counted
   * paths it did not name), or whose read the hub cannot compare: the hub cannot tell which label
   * layers reach them, or what differs, so their differences are not given.
   */
  @maxItems(256)
  notCompared: string[];
}

/** The cluster's value at one difference, to take into the intent for the machines named. */
model ConfigImportTake {
  @maxLength(256)
  document: string;

  /** As the differences name it; empty for a whole document. */
  @maxLength(1024)
  path: string;

  /** Machines that hold the difference alike (one entry of the differences, or part of one). */
  @minItems(1)
  @maxItems(256)
  machineIds: string[];
}

/**
 * What to take from an import's read into the intent. A difference not taken keeps the hub's
 * value: the next apply puts it back on the machine. A part the resolution edits is written anew:
 * its comments are not kept. A machine named whose current comparison names other differences than
 * the read is refused (machineChanged); a covered machine not named in that state keeps the parts
 * that reach it unedited, so values go to the named machines' own layers.
 */
model ConfigImportResolution {
  /** The cluster's current intent version; the resolution makes the next one. */
  @minValue(1)
  intentVersion: int64;

  /**
   * Each value goes into the part that set it, when every machine that part reaches is among the
   * machines named and was read and compared; else into each named machine's own layer (made
   * when it has none).
   */
  @maxItems(500)
  take?: ConfigImportTake[];

  /**
   * Machines the import read that the version does not cover: each one's values that differ from
   * what reaches it go into its own layer, and the version covers it, so the version made changes
   * nothing on it. The only choice in an intent of the settings form (take gets 409 notWhole): there
   * a value that differs from Talos's defaults counts too, by the agent's rendering in the read. It
   * is refused (409 notResolved) when the agent did not render the machine (an intent with layers
   * by labels or by a machine's keys), and when the version covers machines by a description's keys.
   */
  @maxItems(256)
  addMachines?: string[];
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

  /**
   * The form to save. Absent: the one getConfigImportProposal proposes when none is asked,
   * settings where the read gives every machine's, else whole. A save in the settings form writes
   * the contract with it; asked for by name it is refused (409 settingsNotReady) when that proposal
   * holds no parts.
   */
  form?: IntentForm;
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

    /**
     * The form to propose. Absent: settings, where the read gives every machine's; else whole, and
     * settings says why.
     */
    @query form?: IntentForm,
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
   * those settings. The way a described cluster moves from `base: imported`: its description alone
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
   * What applying the intent's current version would change on one machine the import read: the
   * diff of its configuration and the warnings to acknowledge. Computed by the hub from the read
   * and the intent's texts at each call; stores nothing. Operators and admins of the cluster.
   */
  @operationId("getConfigImportPreview")
  @get
  @route("/{id}/machines/{machineId}/preview")
  preview(...ClusterPath, @path id: string, @path machineId: string):
    | {
        @statusCode statusCode: 200;
        @body body: ConfigImportPreview;
      }
    | CommonErrors
    | ProblemResponse<404>
    | ConfigImportConflictResponse;

  /**
   * The differences of the import's read against the intent's current version, per path with the
   * machines that hold it alike and the values on both sides. Operators and admins of the cluster.
   */
  @operationId("getConfigImportDifferences")
  @get
  @route("/{id}/differences")
  differences(...ClusterPath, @path id: string):
    | {
        @statusCode statusCode: 200;
        @body body: ConfigImportDifferences;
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
   * Take values of the import's read into the intent and machines into its configuration, as the
   * next version. The hub renders every machine read and compared before and after: the chosen
   * paths of the chosen machines now give the cluster's value, and nothing else changes on any
   * machine. Operators and admins of the cluster.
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
   * Save the proposal as the cluster's intent, in the proposal's form: one new version holding its text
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
