// A cluster's description: the owner's files of minosd's own format (minosd.io/v1alpha1, kind
// Cluster), kept by the hub exactly as written and rendered into the cluster's intent.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** One file of a cluster's description. */
model DescriptionFile {
  /**
   * The file's path relative to the description file's directory, as the description names it, in
   * the clean form (no "." element, no "//", no trailing "/"), never leaving that directory, with no
   * element that starts with a dot (so that a pull never writes into .git). The description file is
   * named by its own name.
   */
  @minLength(1)
  @maxLength(1024)
  path: string;

  /**
   * The file's text, byte for byte as it was saved, comments and order included. Absent for a
   * viewer: only operators and admins of the cluster read the owner's text.
   */
  @maxLength(1048576)
  text?: string;
}

/** The versions a description names, as written in it. */
model DescriptionVersions {
  @maxLength(64) talos: string;
  @maxLength(64) kubernetes: string;

  /** Talos's configuration contract the layers are validated for, as "v1.14". */
  @maxLength(64) contract: string;
}

/**
 * A cluster's description, as its owner wrote it: the description file and the layer files it
 * names, which a pull gives back unchanged. The hub keeps it only when nothing in it is refused or
 * invalid. It holds no secret of the cluster: the files are refused where the intent refuses text
 * (key material anywhere, a field Talos redacts in a layer), a file at the path the description
 * names for its secrets bundle is refused, and so is a machine named by its UUID. Saving it makes
 * the cluster's intent its rendering (see createClusterDescription); the hub applies the intent
 * only as an apply request asks.
 */
model ClusterDescription {
  /** The description's id: a new one each time a description is created for the cluster. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  @visibility(Lifecycle.Read)
  clusterId: string;

  /** The path of the description file among files. */
  @minLength(1)
  @maxLength(1024)
  file: string;

  /**
   * The description file and every layer file it names, each once, in the order they were sent, at
   * most 100 layers. The request is at most 1 MiB whole. No other file: the hub refuses a file no
   * layer names.
   */
  @minItems(1)
  @maxItems(101)
  files: DescriptionFile[];

  /** The cluster's name as the description gives it (metadata.name). */
  @visibility(Lifecycle.Read)
  @maxLength(253)
  name: string;

  @visibility(Lifecycle.Read)
  versions: DescriptionVersions;

  /**
   * The machines the description lists, in the file's order, as the hub reads them from the files at
   * each read. Empty for a description this hub can no longer read or now refuses.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machines: DescriptionMachine[];

  /**
   * The description's layers, in the file's order, as the hub reads them from the files at each read.
   * Empty for a description this hub can no longer read or now refuses.
   */
  @visibility(Lifecycle.Read)
  @maxItems(100)
  layers: DescriptionLayer[];

  /**
   * The described machines whose agent found them of the other role than the description the hub
   * keeps gives: their own and group layers reach no machine, and while such a layer stands the hub
   * refuses every apply request of the cluster. Given by a read of the description only; empty when
   * the agent said none, or when the hub now refuses the kept files.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  roleMismatches?: DescriptionRoleMismatch[];

  /**
   * The described machines that no one machine of the cluster is matched to, in the file's order,
   * with how the agent last found their keys: such a machine's layers reach none, and it gets no
   * apply. `unknown` while the agent has not said it for the keys as they are now. Absent when
   * the hub now refuses the kept files, one of an earlier release's `base: imported` among them.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  unmatched?: DescriptionUnmatched[];

  /**
   * The number of this description among the cluster's: 1 for the first save, one more for each
   * save that changes a file. Never used twice for one cluster, also after a delete.
   */
  @visibility(Lifecycle.Read)
  @minValue(1)
  version: int64;

  /** Who saved this version. */
  @visibility(Lifecycle.Read)
  savedBy: Actor;

  /** When this version was saved. */
  @visibility(Lifecycle.Read)
  savedAt: utcDateTime;

  /** When the description was first created for the cluster. */
  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /**
   * Version tag of the description. To replace, send it back in If-Match in double quotes, exactly
   * as the ETag header carries it. Random, drawn at each save that gives a version.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

/** A machine a description lists: its name, the one key it is matched by, its role and groups. */
model DescriptionMachine {
  @maxLength(63) name: string;

  /** What the machine is matched by: hostname, address, mac or serial (a hub never keeps a UUID). */
  @maxLength(16) matchedBy: string;

  /** Its value as the file gives it. */
  @maxLength(253) value: string;

  role: MachineRole;

  @maxItems(64)
  groups: string[];
}

/** A described machine its agent found of the other role than the description gives. */
model DescriptionRoleMismatch {
  /** The machine's name in the description the hub keeps. */
  @maxLength(63) name: string;

  /** The keys the machine is matched by, as the hub keeps them. */
  match: IntentLayerMatch;

  /** The role the description gives it. */
  described: MachineRole;

  /** The role the machine is, as its agent read it from Talos. */
  actual: MachineRole;
}

/** A described machine that no one machine of the cluster is matched to. */
model DescriptionUnmatched {
  /** The machine's name in the description. */
  @maxLength(63) name: string;

  /** How its keys stand against the cluster's machines; never matched. */
  state: IntentMatchState;
}

/** Where a description's layer goes. */
enum DescriptionLayerTarget {
  all,
  role,
  group,
  machine,
}

/** A layer of a description: where it goes and the file it names. */
model DescriptionLayer {
  to: DescriptionLayerTarget;

  /** The role, group or machine it names; absent for all. */
  @maxLength(63)
  name?: string;

  @maxLength(1024) file: string;

  /** The paths the layer replaces rather than merges. */
  @maxItems(64)
  replace: string[];
}

/** The fields a client sends to create or replace a description. */
model ClusterDescriptionWrite {
  /** The path of the description file among files. */
  @minLength(1)
  @maxLength(1024)
  file: string;

  /** The description file and every layer file it names, each once. */
  @minItems(1)
  @maxItems(101)
  files: DescriptionFile[];
}

/** One thing wrong with a description sent. */
model DescriptionProblemPart {
  /**
   * Where: a file's path, then a field of the description or a layer and its line; absent for the
   * whole request (its size).
   */
  @maxLength(2048)
  where?: string;

  /**
   * What is wrong. A refusal of key material, of a field where a cluster secret lives, or of a
   * machine's UUID names the line and the reason, never a value. Other problems may quote the text
   * as sent: a name, a key, a message of Talos's validation.
   */
  @maxLength(4096)
  what: string;
}

/**
 * Problem details of a refused save of a description (422): the problems of the first stage that
 * has any, at most 100. The stages: the paths and the size; then key material in any file and a
 * machine's UUID, found before the description is read further, so that no later problem quotes
 * them; then the rest. A refused value is never repeated.
 */
model DescriptionProblem {
  ...Problem;

  @maxItems(100)
  problems?: DescriptionProblemPart[];
}

/** A refused save of a description. */
@error
model DescriptionRefusedResponse {
  @statusCode statusCode: 422;
  @header contentType: "application/problem+json";
  @body body: DescriptionProblem;
}

/** One thing the check of a description found, for the machines it stands on. */
model DescriptionCheckProblem {
  severity: IntentValidationSeverity;

  /**
   * The layer file that says it, or the description file when no one layer does (two layers that do
   * not go together).
   */
  @minLength(1)
  @maxLength(1024)
  file: string;

  /** The line of that file, from 1, when one line says it. */
  @minValue(1)
  line?: int32;

  /** The document and the path of the field, as IntentValidationProblem gives them. */
  @maxLength(256)
  document?: string;

  @maxLength(1024)
  path?: string;

  /**
   * Talos's own message, or what the line's schema says in words. A message of Talos may quote a value
   * of the text, as the text itself does.
   */
  @maxLength(4096)
  message: string;

  /** Where a field moved to, when it did. */
  @maxLength(512)
  hint?: string;

  /** The described machines it stands on, by their names, in the file's order. */
  @minItems(1)
  @maxItems(256)
  machines: string[];
}

/** What the hub's check of a description found. */
model DescriptionCheck {
  /**
   * The problems, errors first, then in the order of the layers and the lines; at most 100. With an error a
   * machine cannot be given the description's settings: a save takes them, and an apply is refused. Empty: every described machine can.
   */
  @maxItems(100)
  problems: DescriptionCheckProblem[];

  /**
   * The described machines whose own documents the hub does not know, by name: no one machine of the
   * cluster has their key, as far as the hub can tell, or its agent has not said what it holds. They are
   * checked as the others are, for the Talos line the description names.
   */
  @maxItems(256)
  unseen: string[];

  /**
   * The described machines whose Talos line this hub does not check (it checks 1.13 and 1.14), by
   * name.
   */
  @maxItems(256)
  unchecked: string[];
}

@route("/clusters/{clusterId}/description/check")
@tag("Description")
interface ClusterDescriptionChecks {
  /**
   * Check a description before it is saved, and save nothing: what a save would refuse is answered as
   * the save answers it (422), and then each described machine's layers, merged as the agent merges
   * them, are validated with Talos for that machine: its role, its Talos line, and what Talos generates under
   * the description's contract, which is what its agent builds from. So a layer that a machine cannot take is an error here,
   * with its file and line, before any apply is refused for it. The last word is still the agent's comparison, which has the
   * machine's configuration whole. `minosctl config plan` asks it, so that a pipeline fails before
   * the merge. It is not recorded in the audit log. A check that takes longer than the hub allows
   * gets 503.
   */
  @operationId("checkClusterDescription")
  @post
  check(...ClusterPath, @bodyRoot description: ClusterDescriptionWrite): {
    @statusCode statusCode: 200;
    @body body: DescriptionCheck;
  } | CommonErrors | ProblemResponse<404> | DescriptionRefusedResponse;
}

@route("/clusters/{clusterId}/description")
@tag("Description")
interface ClusterDescriptions {
  /**
   * Save the cluster's description. Nothing changes in the cluster. The cluster's intent becomes the
   * description's rendering, its next version: no text of its own, one layer per
   * target (a pair of role layers for `to: all`, a match layer for each member of a group and for
   * each machine), each machine given the layers in the description's order. From then on only the
   * description writes the intent: every other write of it gets 409, of the problem type
   * https://minosd.io/problems/described-cluster (and the word describedCluster where the problem
   * has one), until the description is deleted. A cluster that already has a description gets 409: the client reads it,
   * and replaces it with its etag. An intent of an old form (oldForm) is replaced as any. A description with anything refused or invalid gets
   * 422 with every problem, also one the intent could not hold once rendered (`replace`, more than
   * 100 layers, or layer text that with 512 bytes for each layer passes the 256 KiB the agent reads of
   * an intent at once).
   *
   * While an external writer leads the cluster (getClusterLead), only its token writes the
   * description: any other create, replace or delete gets 409 of the problem type
   * https://minosd.io/problems/led-elsewhere. While a move to one is pending, its token's version
   * that differs from the hub's gets 409 of the problem type https://minosd.io/problems/lead-not-equal,
   * saving nothing; its first equal version is saved and moves the lead.
   */
  @operationId("createClusterDescription")
  @post
  create(
    ...ClusterPath,
    ...IdempotencyKeyHeader,
    @bodyRoot description: ClusterDescriptionWrite,
  ):
    | ETaggedCreated<ClusterDescription>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | DescriptionRefusedResponse;

  /**
   * Read the cluster's description. A cluster without one gets 404. A viewer of the cluster reads
   * it without the files' text; operators and admins read the files as they were saved. A stored
   * description this hub would now refuse is read without the files' text: replace it.
   */
  @operationId("getClusterDescription")
  @get
  get(...ClusterPath): ETagged<200, ClusterDescription> | CommonErrors | ProblemResponse<404>;

  /**
   * Replace the description: every file at once. If-Match must carry the current etag. The same
   * files, path, text and order, keep the version and the intent; anything else gets the next
   * version, and the intent the rendering of it, as on create (409 over an intent of the whole
   * form). A description with anything refused or invalid gets 422 with every problem.
   */
  @operationId("replaceClusterDescription")
  @put
  replace(
    ...ClusterPath,
    ...IfMatchHeader,
    @bodyRoot description: ClusterDescriptionWrite,
  ):
    | ETagged<200, ClusterDescription>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>
    | DescriptionRefusedResponse;

  /**
   * Delete the cluster's description. Nothing changes in the cluster, and the intent stays as it
   * was last rendered; it may then be written again through the intent's own operations. A cluster without a description, also a second time, gets 404. With If-Match the delete is
   * of the version its caller read: a version saved since gets 412, and the description stays.
   */
  @operationId("deleteClusterDescription")
  @delete
  delete(...ClusterPath, ...IfMatchOptionalHeader):
    | NoContent
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>;
}

/**
 * Why part of a cluster's intent is not in its export. New values may be added; a client shows the
 * detail for a value it does not know.
 */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["ExportOmittedOldForm", "ExportOmittedLabelsLayer", "ExportOmittedRefusedText", "ExportOmittedMachineGone", "ExportOmittedMatchUnresolved", "ExportOmittedMachineWithoutKey", "ExportOmittedNoMachineCovered"])
enum DescriptionExportOmission {
  /** The intent is of an old form (oldForm), which a description does not hold. */
  oldForm,

  /** A layer for node labels: a description has no group by labels yet. */
  labelsLayer,

  /** This hub now refuses the configuration's text for all machines: replace it first. */
  refusedText,

  /** A layer for one machine that the hub no longer sees in the cluster, or lists under no name. */
  machineGone,

  /** A layer for a machine named by keys that the agent has not matched to one machine. */
  matchUnresolved,

  /** A machine of the cluster with no host name and no address the hub could name it by. */
  machineWithoutKey,

  /** Settings that cover no machine: a description over a generated base names those it covers. */
  noMachineCovered,
}

/** One part of a cluster's intent that its export leaves out. Never repeats a text. */
model DescriptionExportOmitted {
  omission: DescriptionExportOmission;

  /** The layer left out; absent for the intent's own text and for a machine. */
  @maxLength(128)
  layerId?: string;

  /** The machine left out of spec.machines, for machineWithoutKey. */
  @maxLength(128)
  machineId?: string;

  /** What was left out and why, in words. */
  @maxLength(1024)
  detail: string;
}

/**
 * A cluster's intent rendered as description files: a starting point the owner reviews, commits and
 * pushes. Nothing is stored. The intent's own text is a layer `to: all`, a role layer `to: {role}`,
 * a layer for one machine `to: {machine}`; every machine the hub sees is listed under
 * spec.machines, named and matched by its host name (by its address when its host name did not
 * leave the cluster in clear, or is shared), with its role; the newest Talos
 * version and the newest kubelet version the machines run, released versions only. An intent is
 * exported as `base: generated`, over its own contract, with the machines it
 * covers and no other, and its texts keep their tags; spec.endpoint is not named, since a hub does
 * not know it: a push needs none, a render does. What has no
 * place in the format is not guessed: it is listed in omitted, and partial is true.
 */
model DescriptionExport {
  /** The description file's path among files: "cluster.yaml". */
  @maxLength(1024)
  file: string;

  /**
   * The description file first, then the layer files it names. A viewer of the cluster reads them
   * without their text, as for the description.
   */
  @maxItems(102)
  files: DescriptionFile[];

  /** The intent's version the export was made from; absent when the cluster has no intent. */
  @minValue(1)
  intentVersion?: int64;

  /** Whether anything of the intent was left out (omitted is not empty). */
  partial: boolean;

  @maxItems(256)
  omitted: DescriptionExportOmitted[];
}

@route("/clusters/{clusterId}/description/export")
@tag("Description")
interface ClusterDescriptionExports {
  /**
   * Render the cluster's intent as description files, also when the cluster has no description.
   * Nothing is stored and nothing changes in the cluster. The first push of the files replaces the
   * intent, whatever version it is then, with their rendering, which gives every listed machine the
   * same layers for what was exported (push with --replace-config in minosctl). An intent larger
   * than a description holds (101 files, 100 layers once rendered) exports to files a push refuses,
   * with the reason. A cluster where no machine reports a released Talos version, or none a released kubelet version,
   * gets 409: the files would have no versions to name.
   */
  @operationId("getClusterDescriptionExport")
  @get
  get(...ClusterPath): DescriptionExport | CommonErrors | ProblemResponse<404> | ProblemResponse<409>;
}
