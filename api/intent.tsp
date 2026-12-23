// The owner's intent for a cluster: Talos patches the owner declares
// through the API, and what the agent in the cluster reports when it
// compares each machine's configuration against them. Only the field paths
// the intent names and a state per path leave the cluster, never a value.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

// ---------------------------------------------------------------------------
// The intent

/**
 * The owner's intent for one cluster: Talos configuration patches in the strategic-merge form, as
 * YAML text, one or more documents separated by "---". A cluster has at most one intent. The hub
 * keeps it as the owner declared it; the agent in the cluster compares every machine's
 * configuration against it and changes nothing.
 *
 * A save is refused (422, with the refused parts listed) for the cluster's own secrets and no other
 * content: a field that Talos redacts when it shows a configuration (CA keys, machine and cluster
 * tokens, the bootstrap token, service-account and encryption keys, a registry's password, auth and
 * identity token, a registry client's key, a WireGuard key, a disk passphrase, and whatever else the
 * Talos version the hub is built with redacts), also when the text leaves it empty; a document that
 * exists to carry a secret (RegistryAuthConfig), whatever it holds; a CRI
 * fragment's content that names a registry credential (a key auth, password, identitytoken,
 * identity_token, token, registrytoken or Authorization at any depth, in any case, or a headers
 * table under a registry; where the content is not TOML, such a word written as a key); and a
 * private key anywhere in the text, comments included: a PEM block of any type but a certificate, a
 * certificate request, a revocation list, a public key or a signature, a PEM header the hub cannot
 * read to its end, the base64 of either, or a binary scalar. Everything else the owner writes,
 * free-form fields included (files, environments, manifests and their headers, pods, extension
 * service configuration, untyped configuration objects, any other CRI fragment), is the owner's text: the
 * hub stores it as written and gives it back only to operators and admins of the cluster. A viewer
 * reads the intent without its text and its digest; the paths and the comparison's states are read
 * by every viewer of the cluster, and a path names the keys and document names the owner wrote
 * (environment variable names, label keys, header and argument names). A private key is
 * recognised by its PEM header or one level of base64 of it only: a key in another encoding, or a
 * value of a field Talos redacts written into a free-form field, is kept as the owner's text. The
 * manage mode does not apply the free-form fields: they are stored and compared. A save is also refused when the text is a JSON 6902 patch, is not
 * YAML, holds a strategic-merge directive other than the removal of a node label or taint, or holds a document that is not a Talos configuration
 * document.
 * Only LF and CRLF line ends are accepted; a text with another line break, a byte-order mark, a
 * control character or bytes that are not UTF-8 is refused as not YAML.
 */
model ClusterIntent {
  /**
   * Identifier assigned by the server. A new one each time an intent is created for the cluster,
   * also after the previous one was deleted; never given to another object.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The cluster the intent is for. */
  @visibility(Lifecycle.Read)
  clusterId: string;

  /**
   * The patches that reach every machine, as YAML text in the strategic-merge form of Talos.
   * Returned exactly as it was saved, comments and order included. Absent when the intent has no
   * such text (it holds only targeted layers), when this hub refuses the stored text (refused):
   * nothing of such a text is served to any reader, and for a viewer: only operators and admins of
   * the cluster read the text.
   */
  @minLength(1)
  @maxLength(262144)
  patches?: string;

  /**
   * Present when this hub refuses the stored text, as it would refuse a new save of it: the text
   * was saved before the hub learned to refuse it (a later hub, or one built with a later Talos
   * version that redacts a field the text names). Lists the refused parts as the paths read does,
   * never a value. The text is not served; the owner replaces it with a new one, with the etag.
   */
  @visibility(Lifecycle.Read)
  @maxItems(100)
  refused?: IntentRefusedPart[];

  /**
   * What applying the intent (its text and every layer) means through the manage mode, per Talos line
   * of the cluster's machines, in ascending order: the warnings an apply request acknowledges and the
   * paths never applied. A path that every machine already holds, as the agent's current reports
   * say, carries no warning; a report of an earlier version counts only for the documents both
   * versions set alike in every part, path and value. Without a current report of every machine, every path counts.
   * A path that changed on a machine (changedOnMachine) is named with overwritesChange. Computed
   * at each read, never stored; absent when the hub refuses the stored intent, and for a viewer.
   */
  @visibility(Lifecycle.Read)
  @maxItems(8)
  applyWarnings?: ApplyWarningsLine[];

  /**
   * The fields this part removes: Talos's "$patch: delete" on each, applied after the text. Only the
   * revert of an apply writes them (revertClusterIntent); no client sends one. A text removes a node
   * label or taint itself with the same directive, kept in the text; any other strategic-merge
   * directive is refused (patchDirective). A write of this part's text drops them.
   * Absent for none.
   */
  @visibility(Lifecycle.Read)
  @maxItems(1000)
  removals?: IntentRemoval[];

  /**
   * How the text and layers are read. patches: strategic-merge patches over each machine's own
   * configuration, as before config imports. whole: the machines' whole configuration, saved from a
   * config import: a line removed is removed from the machines, a narrower layer replaces a
   * broader one's value, and `!kept` marks a value that stays on the machine. settings: differences
   * from Talos's generated base of the intent's contract, saved from a config import: Talos patches
   * with `!replace` (a value replaced whole), `!remove` (a value removed) and `!kept`; a line
   * removed goes back to Talos's default. Clients must accept values not listed here.
   */
  @visibility(Lifecycle.Read)
  form: IntentForm;

  /**
   * Only for the settings form: the version contract of the Talos base the text and layers are a
   * difference from, a Talos minor line as "1.14". Kept with each version; the intent's
   * creation or a save of a config import's settings sets it.
   */
  @visibility(Lifecycle.Read)
  contract?: TalosLine;

  /**
   * The version of the cluster's description, when the hub keeps one: the intent is then the
   * rendering of that description and only a push of it writes the intent. Absent otherwise.
   */
  @visibility(Lifecycle.Read)
  @minValue(1)
  descriptionVersion?: int64;

  /**
   * Only for the whole and the settings form: the machines the intent covers, the machines of the
   * config import it was saved from. An apply reaches no other machine; a machine that joined later is
   * not in the configuration until it is added from an import's read (resolveConfigImport, addMachines),
   * or the cluster is imported again, which replaces the text and every layer. An intent saved from a cluster description of `base: generated` covers instead the
   * machines its described machines match now, as the agent last said: the list is read at each
   * read, and a machine that matches a described machine later is covered from then.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machineIds?: string[];

  /**
   * The number of this version among the cluster's intents: 1 for the first save, one more for each
   * save that changes the text and for each write of a targeted layer. Never used twice for one
   * cluster, also after a delete, so a report that names a version names one text and one set of
   * layers.
   */
  @visibility(Lifecycle.Read)
  @minValue(1)
  version: int64;

  /**
   * The SHA-256 of the text as saved (its UTF-8 bytes), in the form "sha256:" and 64 hex digits.
   * Absent with the text when there is none, when this hub refuses the stored text (refused), and
   * for a viewer: an unkeyed hash of a text would let a reader who knows the rest of it confirm a
   * guessed value.
   */
  @visibility(Lifecycle.Read)
  @pattern("^sha256:[0-9a-f]{64}$")
  digest?: string;

  /** Who saved this version. */
  @visibility(Lifecycle.Read)
  savedBy: Actor;

  /** When this version was saved. */
  @visibility(Lifecycle.Read)
  savedAt: utcDateTime;

  /** When the intent was first created for the cluster. */
  @visibility(Lifecycle.Read)
  createdAt: utcDateTime;

  /**
   * Version tag of the intent. To replace, send it back in If-Match in double quotes, exactly as the
   * ETag header carries it. Random, drawn at each save that gives a version, a write of a targeted
   * layer included: it says nothing of the text, so it is given also when the text is refused.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

/** How an intent's text and layers are read (see ClusterIntent.form). */
@extension("x-enum-varnames", #["IntentFormPatches", "IntentFormWhole", "IntentFormSettings"])
enum IntentForm {
  patches,
  whole,
  settings,
}

/** The fields a client sends to create an intent. */
model ClusterIntentCreate {
  /**
   * The patches that reach every machine, as YAML text in the strategic-merge form of Talos. Absent
   * for an intent that holds only targeted layers.
   */
  @minLength(1)
  @maxLength(262144)
  patches?: string;

  /**
   * The Talos version whose defaults the text is a difference from, a line this hub knows (else
   * 422). A new intent is of the settings form: without a contract the create gets 422, which names
   * the import of the cluster's configuration (createConfigImport). It covers no machine yet, since
   * what a text does not say goes back to Talos's default and nobody has read the machines: an apply
   * gets 409 machineNotImported until a config import's read adds them (resolveConfigImport,
   * addMachines), or an import is saved.
   */
  contract?: TalosLine;
}

/** The fields a client sends to replace an intent. */
model ClusterIntentReplace {
  /**
   * The patches that reach every machine, as YAML text in the strategic-merge form of Talos. Absent
   * to keep only the targeted layers: the intent then has no text.
   */
  @minLength(1)
  @maxLength(262144)
  patches?: string;
}

/** Why a part of an intent's text was refused. */
enum IntentRefusalReason {
  /**
   * The part holds a private key: a PEM block of any type but a certificate, a certificate request,
   * a revocation list, a public key or a signature, a PEM header the hub cannot read to its end, one
   * level of base64 of either, or a binary scalar. Found anywhere in the text, comments included. Before this
   * hub, also a credential by its form or its name (a bootstrap token, a URL with user information,
   * a NAME=value or a field named like a secret): not given by this hub.
   */
  keyMaterial,

  /**
   * The part names a field that Talos redacts when it shows a configuration: the agent compares on
   * a redacted copy, where such a field could only ever differ. An empty value there is refused
   * too: Talos's merge skips an empty value, so it says nothing, and redaction skips it, so the
   * field is found by the hub filling it in. Which fields Talos redacts is what the Talos version
   * the hub is built with redacts: a hub built with a later one may refuse a text an earlier hub
   * kept (see the refused paths of listIntentPaths).
   */
  redactedPath,

  /** A JSON 6902 patch: Talos refuses them on a configuration of more than one document. */
  json6902,

  /**
   * The text, or this document of it, is not YAML, or is YAML the hub does not take: an anchor or
   * alias, a key given twice in one mapping, or a tag other than YAML's standard ones (!!str,
   * !!int, !!float, !!bool, !!null, !!timestamp, !!map, !!seq; !!binary is key material). In an
   * intent of the whole form, also a key, kind or name that holds a control character.
   */
  notYaml,

  /**
   * A YAML document that is not a Talos configuration document (no apiVersion and kind, or v1alpha1
   * that is not a machine configuration; in an intent of the whole form, a machine configuration
   * without "version: v1alpha1", or a document removal of a kind Talos does not know).
   */
  notConfigDocument,

  /**
   * A second document of the same kind and name (or a second v1alpha1 document): Talos holds one of
   * each. Merge it into the earlier one; the part's line is the second's.
   */
  duplicateDocument,

  /** The text holds no document at all (only comments or blank lines). */
  empty,

  /**
   * A strategic-merge directive: a key that starts with "$", such as "$patch: delete". An intent
   * says what a machine's configuration has; a directive says what to remove or how to merge. The
   * one taken: "$patch: delete" alone as the value of one key of a node's labels or taints (the
   * KubeNodeConfig document's labels and taints, the machine configuration's machine.nodeLabels and
   * machine.nodeTaints), which removes that key. In an intent of the whole form the text takes
   * none (a line left out is removed), and a layer takes "$patch: delete" alone as the value of a
   * field, or beside a document's header alone (apiVersion v1alpha1, a kind Talos knows, its name if
   * it has one), which removes what a broader part sets there; never at, under or above a field
   * Talos redacts, the cluster's identity or an image upgrades own, at a header key, inside a
   * list, for the machine configuration's document or for a kind that holds such a field.
   */
  patchDirective,

  /**
   * The text names more field paths than a report holds (1000), or a field path or document name
   * longer than its bound, or the text holds more empty values the hub cannot tell apart from
   * what Talos redacts than it checks (64 loads in all, for the whole text).
   */
  limit,

  /**
   * The part is a document that exists to carry a secret (RegistryAuthConfig),
   * refused whatever it holds, or a CRI fragment's content that names a registry credential. Before this hub, also a free-form field refused whatever it held (an
   * environment, files, manifests, pods, request headers, untyped configuration): those are the
   * owner's text now and are not refused.
   */
  secretField,

  /**
   * In an intent of the whole form: a value is written `!kept` where no value stays on the
   * machine. Only a field Talos's own redaction changes and the cluster's identity are kept.
   */
  keptMisplaced,

  /**
   * In an intent of the whole form: the cluster's identity (its certificate authorities, id, name
   * and endpoint, a machine's type) is written as a value; it stays on the machine, written `!kept`.
   */
  identityValue,

  /**
   * In an intent of the whole or the settings form: an image the Talos and Kubernetes upgrades own
   * is written.
   */
  ownedByUpgrades,

  /**
   * In an intent of the patches form: a document of its header alone (apiVersion, kind, and its
   * name when the kind has one). It names no field, so the hub could not compare it, though for
   * some kinds the document itself is the setting (a dummy link). Give it a field, with its usual
   * value if need be (for a kernel module, "parameters: []"). The part's line is the document's first line. Before this hub such a
   * document was passed over, and Talos's patcher could add it to a machine with nothing applied.
   */
  headerOnly,

  /**
   * In an intent of the settings form: a field Talos does not know, by the newest Talos line this
   * hub knows; the part names its line and its path. Before this hub such a text was answered with
   * notYaml at line 1.
   */
  unknownField,

  /**
   * In an intent of the settings form: a value Talos cannot read as its field's (a number where a
   * map stands); the part names its line and its path. Before this hub: notYaml at line 1.
   */
  invalidValue,
}

/** One refused part of an intent's text. Never carries the refused value. */
model IntentRefusedPart {
  /** The line of the text where the refused part starts, counted from 1. */
  @minValue(1)
  line: int32;

  /**
   * The field path of the refused part in its document, when it is known: field names joined by
   * dots, a name that holds a dot, a quote, a bracket or a space in double quotes, an element of a list as
   * [n] counted from 0. A key that itself holds a private key is never named: the path then stops
   * at its parent.
   */
  @maxLength(1024)
  path?: string;

  reason: IntentRefusalReason;
}

/**
 * Problem details of a refused save of an intent (422). When the text itself was refused, refused
 * lists the parts in the order of the text, at most the first 100; it is absent when the 422 has
 * another cause (an Idempotency-Key sent before with another body). Neither the detail nor a part
 * ever repeats a value of the text.
 */
model IntentProblem {
  ...Problem;

  @maxItems(100)
  refused?: IntentRefusedPart[];
}

/** A refused save of an intent. */
@error
model IntentRefusedResponse {
  @statusCode statusCode: 422;
  @header contentType: "application/problem+json";
  @body body: IntentProblem;
}

@route("/clusters/{clusterId}/intent")
@tag("Intent")
interface ClusterIntents {
  /**
   * Declare the cluster's intent. Nothing changes in the cluster: the agent compares against it.
   * A cluster that already has an intent gets 409; the client reads it, and replaces it with its
   * etag. A text that is refused gets 422 with the refused parts. A body without patches declares
   * an intent that holds only targeted layers.
   */
  @operationId("createClusterIntent")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader, @bodyRoot intent: ClusterIntentCreate):
    | ETaggedCreated<ClusterIntent>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | IntentRefusedResponse;

  /**
   * Read the cluster's intent. A cluster without one gets 404. A stored text this hub refuses is
   * read without its patches, with the refused parts: replace it. A viewer of the cluster reads the
   * intent without its patches and digest; operators and admins read them.
   */
  @operationId("getClusterIntent")
  @get
  get(...ClusterPath): ETagged<200, ClusterIntent> | CommonErrors | ProblemResponse<404>;

  /**
   * Replace the text. If-Match must carry the current etag. A text equal to the current one (or
   * none, when there is none) keeps the version; a different one gets the next version. A text this
   * hub refuses gets 422, also when it equals the stored one. The targeted layers stay as they are;
   * a text that would make the intent pass what its agent reads at once (IntentLayer) gets 409.
   * The intent keeps its form: on one of the whole form the text is read in the whole form.
   */
  @operationId("replaceClusterIntent")
  @put
  replace(...ClusterPath, ...IfMatchHeader, @bodyRoot intent: ClusterIntentReplace):
    | ETagged<200, ClusterIntent>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>
    | IntentRefusedResponse;

  /**
   * Delete the cluster's intent with its targeted layers: the agent stops comparing, and the reports
   * go. Nothing changes in the cluster. A cluster without an intent, also a second time, gets 404.
   * With If-Match the delete is of the version its caller read: another version saved since gets
   * 412, and the intent stays.
   */
  @operationId("deleteClusterIntent")
  @delete
  delete(...ClusterPath, ...IfMatchOptionalHeader):
    | NoContent
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>;
}

// ---------------------------------------------------------------------------
// Targeted layers of the intent

/** Reaches every machine of a role. */
model IntentLayerRoleTarget {
  // The Go names say whose values they are: "role" alone is also a name of the access resources.
  @extension("x-enum-varnames", #["IntentLayerTargetRole"])
  kind: "role";
  /** The role, as a machine's role reads. */
  role: MachineRole;
}

/**
 * Node labels: at least one key and value, at most 64, with the key rule of Labels. A machine is
 * reached when its Kubernetes Node has every label given, with that value.
 */
@JsonSchema.minProperties(1)
@JsonSchema.maxProperties(64)
model IntentLayerLabels is Record<LabelValue>;

/**
 * Reaches the machines whose Kubernetes Node has every label given, with that value. The labels
 * are those the agent read before a comparison or a rollout began: a layer never selects machines
 * by labels that the same rollout sets.
 */
model IntentLayerLabelsTarget {
  // The Go names say whose values they are: "labels" alone is also a name of the access resources.
  @extension("x-enum-varnames", #["IntentLayerTargetLabels"])
  kind: "labels";
  labels: IntentLayerLabels;
}

/** Reaches one machine. It must be a machine of the cluster when the layer is saved. */
model IntentLayerMachineTarget {
  // The Go names say whose values they are: "machine" alone is also a name of the access resources.
  @extension("x-enum-varnames", #["IntentLayerTargetMachine"])
  kind: "machine";

  @minLength(1)
  @maxLength(128)
  machineId: string;
}

/**
 * The keys a machine is named by, the owner's own names for it: each key given must be the
 * machine's, a key not given is not compared. At least one. The agent compares them in the cluster
 * with what it reads of each machine; none of a machine's keys leaves the cluster. A machine's
 * SMBIOS UUID is not a key here: it is the secret input of the key Talos derives for disks
 * encrypted with nodeID, and this hub never takes it.
 */
model IntentLayerMatch {
  /**
   * The machine's host name, as Talos says it: its short name or its full name with the domain,
   * compared exactly. A short name that is also another machine's full name matches both, and the
   * layer reaches neither: give the full name, or another key.
   */
  @minLength(1)
  @maxLength(253)
  hostname?: string;

  /** The address the hub names the machine by (its node IP), an IPv4 or IPv6 address. */
  @minLength(2)
  @maxLength(45)
  address?: string;

  /**
   * A MAC address: six pairs of hex digits, separated by colons or dashes, in either case. The
   * permanent address of a physical link of the machine, or its hardware address where the driver
   * gives none. Kept in lowercase with colons.
   */
  @pattern("^[0-9A-Fa-f]{2}([:-][0-9A-Fa-f]{2}){5}$")
  mac?: string;

  /**
   * The system serial number (SMBIOS), compared exactly. A placeholder that many machines carry
   * ("To Be Filled By O.E.M.", "Default string", "0123456789", all zeros) is refused.
   */
  @minLength(1)
  @maxLength(128)
  serial?: string;
}

/**
 * Reaches the one machine that has every key given, as the cluster's agent matches them. When no
 * machine has them, or several do, or the agent has not matched them yet, or the one machine is
 * not of the role given, the layer reaches no machine and no apply request is made on the intent
 * (machineLayerUnresolved). Of the rank of a machine target. Only in an intent of the patches or
 * the settings form.
 */
model IntentLayerMatchTarget {
  // The Go names say whose values they are: "match" alone is also a name of other resources.
  @extension("x-enum-varnames", #["IntentLayerTargetMatch"])
  kind: "match";

  match: IntentLayerMatch;

  /**
   * The role the owner says the machine has (a cluster description writes the role it gives the
   * machine). Not a key: once the keys give one machine, the agent reads the machine's own type
   * from Talos, and the layer reaches the machine only when it is this role (otherRole when it is
   * the other).
   */
  role?: MachineRole;
}

/** Which machines a layer reaches. */
@discriminated(#{ envelope: "none", discriminatorPropertyName: "kind" })
union IntentLayerTarget {
  role: IntentLayerRoleTarget,
  labels: IntentLayerLabelsTarget,
  machine: IntentLayerMachineTarget,
  match: IntentLayerMatchTarget,
}

/** How the keys of a layer stand against the cluster's machines. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["IntentMatchMatched", "IntentMatchNone", "IntentMatchSeveral", "IntentMatchUnread", "IntentMatchUnknown", "IntentMatchOtherRole", "IntentMatchAgentOutdated"])
enum IntentMatchState {
  /** Exactly one machine has every key given. */
  matched,

  /** No machine has every key given. */
  none,

  /** More than one machine has every key given. */
  several,

  /**
   * The keys of a machine could not be read: which machine is meant cannot be told. Also when the
   * target gives a role and the type of the one machine the keys give could not be read.
   */
  unread,

  /**
   * The agent has not said it for these keys yet: they were just written, or the agent has not
   * compared since.
   */
  `unknown`,

  /**
   * Exactly one machine has every key given, and it is not of the role the target gives (a
   * machine described as a worker that is a control plane, or the other way round): the layer
   * reaches no machine. machineIds names that machine.
   */
  otherRole,

  /**
   * The target gives a role and the cluster's agent is older than the hub: it matches keys only and
   * cannot hold the layer to the role, so the layer reaches no machine until the agent is updated.
   */
  agentOutdated,
}

/**
 * Which machine a layer's keys match, as the cluster's agent last said it for the keys as they are
 * now. Values may be added: a client shows one it does not know as unknown.
 */
model IntentLayerMatched {
  state: IntentMatchState;

  /**
   * The machines that have every key given: the one when matched or otherRole, each when several
   * (at most 256), none otherwise.
   */
  @maxItems(256)
  machineIds: string[];

  /** When the agent said it; absent when unknown. */
  at?: utcDateTime;
}

/**
 * A targeted layer of a cluster's intent: Talos patches, as the intent's text, that reach only the
 * machines of its target. The intent's own text reaches every machine; layers then take effect by
 * rank, a narrower target over a broader one on the same field: roles, then labels, then a machine;
 * inside one rank by position, then by id. Each write of a layer gives the intent its next version.
 * Every rule of the intent's text applies to a layer's text, refusals included. A cluster has at
 * most 100 layers, and their texts hold at most 1 MiB together. The intent's text and its layers,
 * with each layer's id, target and digest, are at most 266240 bytes as the hub sends them to the
 * cluster's agent (256 KiB and 4 KiB more), the most an agent reads at once: a write past it gets
 * 409 of the problem type https://minosd.io/problems/intent-too-large, and the intent stays as it
 * was. A layer's delete is never refused for it.
 */
model IntentLayer {
  /** Identifier assigned by the server; never given to another object. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The cluster the layer is for. */
  @visibility(Lifecycle.Read)
  clusterId: string;

  target: IntentLayerTarget;

  /**
   * The patches, as YAML text in the strategic-merge form of Talos, under the rules of the intent's
   * text. Returned exactly as it was saved. Absent when this hub refuses the stored text (refused),
   * for a layer of removals only, which the revert of an apply leaves of a layer the reverted
   * version added, and for a viewer: only operators and admins of the cluster read the text.
   */
  @minLength(1)
  @maxLength(262144)
  patches?: string;

  /** Present when this hub refuses the stored text, as on the intent's read. */
  @visibility(Lifecycle.Read)
  @maxItems(100)
  refused?: IntentRefusedPart[];

  /**
   * The fields this part removes: Talos's "$patch: delete" on each, applied after the text. Only the
   * revert of an apply writes them (revertClusterIntent); no client sends one. A text removes a node
   * label or taint itself with the same directive, kept in the text; any other strategic-merge
   * directive is refused (patchDirective). A write of this part's text drops them.
   * Absent for none.
   */
  @visibility(Lifecycle.Read)
  @maxItems(1000)
  removals?: IntentRemoval[];

  /** Only for a layer whose target is match: which machine its keys match. */
  @visibility(Lifecycle.Read)
  matched?: IntentLayerMatched;

  /** The order among layers of one rank: lower first, so a higher one wins on the same field. */
  position: int32;

  /** Who saved the layer last. */
  @visibility(Lifecycle.Read)
  savedBy: Actor;

  /** When the layer was saved last. */
  @visibility(Lifecycle.Read)
  savedAt: utcDateTime;

  /**
   * Version tag of the layer. To replace, send it back in If-Match in double quotes, exactly as the
   * ETag header carries it. Random, drawn at each save.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

/** The fields a client sends to create or replace a layer. */
model IntentLayerWrite {
  target: IntentLayerTarget;

  /** The patches, as YAML text in the strategic-merge form of Talos. */
  @minLength(1)
  @maxLength(262144)
  patches: string;

  /** The order among layers of one rank; 0 when absent. */
  position?: int32;
}

/**
 * The order of a list of layers: "order" is the order they take effect in, by rank (role, labels,
 * machine), then position; ties by id.
 */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["IntentLayerOrder", "IntentLayerOrderDesc"])
enum IntentLayerSort {
  order: "order",
  orderDesc: "-order",
}

@route("/clusters/{clusterId}/intent/layers")
@tag("Intent")
interface IntentLayers {
  /**
   * List the cluster's targeted layers in the order they take effect: by rank (role, labels,
   * machine), then position, then id. A cluster without an intent has none.
   */
  @operationId("listIntentLayers")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: IntentLayerSort = IntentLayerSort.order,
  ): PageResponse<IntentLayer> | CommonErrors | ProblemResponse<404>;

  /**
   * Add a targeted layer. A cluster without an intent gets 409: an import or createClusterIntent
   * starts it. The intent gets its next version. A text that is refused gets 422 with the refused parts; a machine target that names
   * no machine of the cluster, or labels that break the key rule, get 422 without them. A cluster
   * that holds 100 layers, or whose layers' texts would pass 1 MiB together, or whose intent would
   * pass what its agent reads at once (IntentLayer), gets 409. On an intent
   * of the whole form the text is read in the whole form, and may remove what broader parts set
   * (patchDirective).
   */
  @operationId("createIntentLayer")
  @post
  create(...ClusterPath, ...IdempotencyKeyHeader, @bodyRoot layer: IntentLayerWrite):
    | ETaggedCreated<IntentLayer>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | IntentRefusedResponse;

  /** Read one layer. */
  @operationId("getIntentLayer")
  @get
  get(...ClusterPath, ...IntentLayerPath): ETagged<200, IntentLayer> | CommonErrors | ProblemResponse<404>;

  /**
   * Replace a layer: its target, text and position. If-Match must carry the layer's etag. The same
   * target, text and position keep the layer and the intent's version; anything else gives the intent
   * its next version. The refusals of create apply.
   */
  @operationId("replaceIntentLayer")
  @put
  replace(...ClusterPath, ...IntentLayerPath, ...IfMatchHeader, @bodyRoot layer: IntentLayerWrite):
    | ETagged<200, IntentLayer>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>
    | IntentRefusedResponse;

  /**
   * Delete a layer; the intent gets its next version. A layer that is not there gets 404. With
   * If-Match the delete is of the layer as its caller read it: a layer saved since gets 412 and
   * stays.
   */
  @operationId("deleteIntentLayer")
  @delete
  delete(...ClusterPath, ...IntentLayerPath, ...IfMatchOptionalHeader):
    | NoContent
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>;
}

model IntentLayerPath {
  /** The layer's id. */
  @path
  @minLength(1)
  @maxLength(128)
  layerId: string;
}

// ---------------------------------------------------------------------------
// The versions of the intent

/**
 * One saved version of a cluster's intent: a record of what the owner asked the hub for, kept by the
 * hub and never changed. Every save that gives the intent a new version (a create, and a replace
 * with another text) keeps one. The hub keeps the newest 100 versions of a cluster, the current one
 * among them, and beside them the last two an apply left a machine holding; deleting the intent
 * keeps them, deleting the cluster removes them. It is not the
 * cluster's configuration: what was applied lives in the cluster.
 */
model ClusterIntentVersion {
  /**
   * Identifier assigned by the server: the cluster's id and the version, joined by an at sign. Never
   * given to another object, since neither a cluster's id nor a version of its intent is given
   * twice. The read of one version is addressed by its version.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The cluster the intent is for. */
  @visibility(Lifecycle.Read)
  clusterId: string;

  /** The number of this version among the cluster's intents, as the intent's version gave it. */
  @visibility(Lifecycle.Read)
  @minValue(1)
  version: int64;

  /** How this version's text and layers are read, as the intent's form gave it. */
  @visibility(Lifecycle.Read)
  form: IntentForm;

  /** Only for the settings form: the version's contract, as the intent's contract gave it. */
  @visibility(Lifecycle.Read)
  contract?: TalosLine;

  /**
   * Only for the whole and the settings form, in a read of one version: the machines it covers. For a
   * version saved from a cluster description of `base: generated`, the machines its described
   * machines match now, not when it was saved.
   */
  @visibility(Lifecycle.Read)
  @maxItems(256)
  machineIds?: string[];

  /**
   * The text as it was saved. Only in the read of one version, never in the list; absent when this
   * hub refuses the text (refused), and for a viewer, as on the intent's read.
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  @maxLength(262144)
  patches?: string;

  /**
   * The SHA-256 of the text as saved, in the form "sha256:" and 64 hex digits. Absent when this hub
   * refuses the text (refused), and for a viewer, as on the intent's read.
   */
  @visibility(Lifecycle.Read)
  @pattern("^sha256:[0-9a-f]{64}$")
  digest?: string;

  /**
   * Present when this hub refuses the kept text, as it would refuse a new save of it: the parts by
   * line, path and reason, never a value. The text and its digest are then not served.
   */
  @visibility(Lifecycle.Read)
  @maxItems(100)
  refused?: IntentRefusedPart[];

  /** The fields the text removed at this version, as on the intent's read. Only in the read of one version. */
  @visibility(Lifecycle.Read)
  @maxItems(1000)
  removals?: IntentRemoval[];

  /**
   * The targeted layers of this version, as they were when it was saved, in the order they take
   * effect. Only in the read of one version, never in the list. A kept layer text this hub refuses
   * is served without its text, with its refused parts.
   */
  @visibility(Lifecycle.Read)
  @maxItems(100)
  layers?: ClusterIntentVersionLayer[];

  /** Who saved this version. */
  @visibility(Lifecycle.Read)
  savedBy: Actor;

  /** When this version was saved. */
  @visibility(Lifecycle.Read)
  savedAt: utcDateTime;
}

/** A targeted layer as a kept version of the intent holds it. Never changed. */
model ClusterIntentVersionLayer {
  /** The layer's id. */
  @minLength(1)
  id: string;

  target: IntentLayerTarget;

  /** The layer's text as it was saved; absent when this hub refuses it (refused), and for a viewer. */
  @minLength(1)
  @maxLength(262144)
  patches?: string;

  /** Present when this hub refuses the kept text: the parts by line, path and reason, never a value. */
  @maxItems(100)
  refused?: IntentRefusedPart[];

  /** The fields the layer removed at this version, as on the layer's read. */
  @maxItems(1000)
  removals?: IntentRemoval[];

  position: int32;

  /** Who saved the layer. */
  savedBy: Actor;

  /** When the layer was saved. */
  savedAt: utcDateTime;
}

// The Go names say whose values they are: "version" alone would name nothing.
@extension("x-enum-varnames", #["IntentVersionAscending", "IntentVersionDescending"])
enum IntentVersionSort {
  version: "version",
  versionDesc: "-version",
}

@route("/clusters/{clusterId}/intent/versions")
@tag("Intent")
interface ClusterIntentVersions {
  /**
   * List the kept versions of the cluster's intent, without their text. The newest first by
   * default. A cluster that never had an intent has none; the versions stay after the intent is
   * deleted.
   */
  @operationId("listClusterIntentVersions")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: IntentVersionSort = IntentVersionSort.versionDesc,
  ): PageResponse<ClusterIntentVersion> | CommonErrors | ProblemResponse<404>;

  /**
   * Read one kept version with its text. A version the cluster never had, or one no longer kept
   * (beyond the newest 100 and the last two applied), gets 404. A kept text this hub refuses is read without its text and
   * digest, with the refused parts.
   */
  @operationId("getClusterIntentVersion")
  @get
  get(
    ...ClusterPath,

    /** The version's number. */
    @path @minValue(1) version: int64,
  ): {
    @statusCode statusCode: 200;
    @body body: ClusterIntentVersion;
  } | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// What the agent reports

/** How one field path of the intent stands on one machine. */
// The Go names say whose values they are: "absent" is also a groups-claim state.
@extension("x-enum-varnames", #["IntentMatches", "IntentDiffers", "IntentAbsent", "IntentInvalid", "IntentExtra"])
enum IntentPathState {
  /**
   * The machine's configuration has what the intent sets; for a field the intent removes, the
   * machine's configuration does not have it. A value that Talos's merge takes whole (a
   * list it replaces, such as the pod and service subnets, or the value of an extraArgs key) is
   * equal, a list in the same order; a path under a field the merge replaces whole is judged at that
   * field, against all the intent sets under it; any other list holds every element the intent names.
   */
  matches,

  /**
   * The machine has the field with something else: a value that Talos's merge takes whole is not
   * equal, or is not equal at the field above it that the merge replaces whole, or another list lacks
   * an element the intent names.
   */
  differs,

  /** The machine's configuration does not have the field at all. */
  absent,

  /**
   * The intent cannot be applied to this machine: the patched configuration fails validation, or
   * the machine's Talos version does not know the document. The message says which.
   */
  invalid,

  /**
   * Only for an intent of the whole form: the machine's configuration has the field and the
   * configuration the intent gives the machine does not, so an apply would remove it. Named only
   * while the cluster allows config imports (the name is the machine's own); the path is the
   * machine's, the layer none.
   */
  extra,
}

/** The state of one field path the intent names, on one machine. */
model IntentPathResult {
  /** The configuration document: its kind, and for a named document "kind/name" ("v1alpha1" for the machine configuration). */
  @maxLength(256)
  document: string;

  /**
   * The field path in the document: field names joined by dots, a name that holds a dot, a quote, a
   * bracket or a space in double quotes. A list is one path, judged as a whole. Empty for a whole
   * document of the whole form that is on one side only: absent when the text adds it, extra when
   * the text removes it.
   */
  @maxLength(1024)
  path: string;

  state: IntentPathState;

  /** Only when state is invalid: the validation message, which names fields and never a value. */
  @maxLength(512)
  message?: string;

  /**
   * The targeted layer the path came from: of the layers that reach the machine and name the path,
   * the last in the order they take effect, whose value the machine is held to. Absent for the
   * intent's own text, a path only the machine holds and a whole document.
   */
  @maxLength(128)
  layerId?: string;

  /**
   * Since when the machine's comparisons have named the path in this state, as the hub received
   * them, across versions of the intent, for as long as the machine is compared without a break: a
   * machine not compared (a read that failed, a reboot) starts again, so the difference may be
   * older. Absent for a path that matches, and for a difference a report kept before the hub kept
   * the time already named, for as long as its state stays.
   */
  @visibility(Lifecycle.Read)
  since?: utcDateTime;

  /**
   * True when the comparison came to name the path in this state while the intent stayed at the
   * version compared: the machine changed (talosctl, a person), not a save of the intent. Kept while
   * the state stays, also over a pass that could not compare the machine (it rebooted): the next
   * comparison is held against the last one. An apply puts the intent's value over that change. Also
   * true when the machine's values changed again while the same paths stayed in the same states:
   * the agent says that one of them changed, not which, so each is marked. A hint, not a record: a
   * second change made while another path began or ceased to differ, or beside a save while or
   * after an apply ran in the cluster, is not marked.
   */
  @visibility(Lifecycle.Read)
  changedOnMachine?: boolean;

  /**
   * Only for an intent of the settings form: true where no setting gives the path a value, so the
   * machine is held to Talos's default there (the base of the intent's contract): an apply takes a
   * value only the machine holds away and puts a value that differs back to that default. A line
   * deleted from the settings reads so. An empty map, a null or an empty string gives no value: a
   * path at or under one is marked, under a layer too, also where the empty map itself stays (a
   * free-form map), so that it is never left unmarked.
   */
  @visibility(Lifecycle.Read)
  talosDefault?: boolean;
}

/** Against what a machine's report was made. */
enum IntentComparison {
  /** Against the intent as it is now. */
  current,

  /** Against an earlier version of the intent; the agent has not compared the current one yet. */
  outdated,

  /**
   * Not compared: the cluster has no intent, the agent has not reported a comparison for this
   * machine yet, or the hub refuses the stored intent (its paths list the refused parts).
   */
  none,
}

/** Why the agent could not compare a machine with the current version of the intent. */
enum IntentNotComparedReason {
  /**
   * The machine, or a control plane the comparison needs, could not be read. The agent tries again
   * in its next period.
   */
  notRead,

  /**
   * This agent cannot give the intent to the machine's configuration, or cannot judge its Talos
   * version.
   */
  notJudged,

  /** The configuration is larger than the agent reads, or has more fields than a report holds. */
  tooLarge,

  /** No part of the intent reaches the machine: there is nothing to compare. */
  nothingReaches,

  /** The agent's checks refuse this version: the agent may be older than the hub. */
  intentRefused,

  /** The hub refused the comparison the agent made. */
  reportRefused,

  /** A value Talos keeps secret is also written in the configuration where Talos does not hide it. */
  secretElsewhere,

  /** The agent said that it could not compare the machine and not why: it is of an earlier version. */
  notSaid,
}

/** That a machine could not be compared with the current version, why, and since when. */
model IntentNotCompared {
  reason: IntentNotComparedReason;

  /** When the agent first said so of this version for this reason, with no comparison since. */
  since: utcDateTime;
}

/**
 * How a machine stands against its cluster's intent, as the agent last reported it. A cache: it is
 * rebuilt from the cluster. It names only the field paths of the intent and a state for each, never
 * a value of the machine's configuration and never a path the intent does not name.
 */
model IntentReport {
  machineId: string;
  clusterId: string;
  hostname: string;
  comparison: IntentComparison;

  /**
   * Only when comparison is none: the agent tried this version on the machine and could not compare
   * it. Absent while the agent has not said so: the comparison is still to come.
   */
  notCompared?: IntentNotCompared;

  /** The version of the intent the report was made against; absent when comparison is none. */
  @minValue(1)
  intentVersion?: int64;

  /**
   * The digest of the intent the report was made against; absent when comparison is none or
   * outdated (the text of an outdated report is not held to be judged). Of the text when the
   * intent has no targeted layers; otherwise of the text and its layers together, so that it is not
   * the intent's digest. Absent for a viewer, as the intent's digest is.
   */
  @pattern("^sha256:[0-9a-f]{64}$")
  intentDigest?: string;

  /** The machine's Talos version when it was compared; the paths are judged by its minor version. */
  talosVersion?: string;

  /**
   * When the hub last received this comparison from the agent; absent when comparison is none. The
   * same comparison received again moves it at most once a minute, so it can be up to a minute
   * earlier than the last receipt.
   */
  reportedAt?: utcDateTime;

  /**
   * One entry per field path the intent names, in the order of the intent; for an intent of the
   * whole or settings form only the paths that do not match. Empty when comparison is
   * none or outdated: the text an outdated report was made against is no longer held, so the hub
   * cannot judge it and shows none of its states.
   */
  @maxItems(1000)
  paths: IntentPathResult[];

  /**
   * Only for an intent of the whole form, when comparison is current: the fields the machine has and
   * the intent does not that the agent counted and did not name (the cluster does not allow config
   * imports, or the report was full). An apply would remove them; absent when there are none.
   */
  @minValue(1)
  unnamedExtra?: int32;
}

/**
 * One field path of the cluster's intent, with the number of machines in each state. Counted by
 * the hub against the current version: a machine whose report is outdated or missing counts as not
 * compared.
 */
model IntentPathSummary {
  /** The place of the path in the intent, from 1, in the order of the text, then of its layers. */
  @minValue(1)
  position: int32;

  /** The document, with its name as the owner wrote it ("kind/name"); read by every viewer. */
  @maxLength(256)
  document: string;

  /**
   * The field path, with the map keys the owner wrote (environment variable names, label keys,
   * header and argument names); read by every viewer of the cluster, never with a value.
   */
  @maxLength(1024)
  path: string;

  /**
   * The targeted layer the path is of; absent for the intent's own text. The paths of the text come
   * first, then those of each layer in the order they take effect. A machine is counted only for the
   * paths that reach it: one whose current report names a path under another layer, or does not
   * name it, is not counted for it; a path of a layer for one machine counts no other machine as
   * not compared.
   */
  @maxLength(128)
  layerId?: string;

  @minValue(0) matches: int32;
  @minValue(0) differs: int32;
  @minValue(0) absent: int32;
  @minValue(0) invalid: int32;

  /** Machines of the cluster without a report against the current version. */
  @minValue(0)
  notCompared: int32;

  /**
   * Present when this hub refuses the stored text at this part, as it would refuse a new save of
   * it: the intent was saved before the hub learned to refuse it (a later hub, or one built with a
   * later Talos version that redacts a field the text names), and must be replaced. Such an item
   * names the refused part (its document and path when known, empty otherwise) instead of a path
   * of the intent, and never its value. While the hub refuses the text, the list holds only the
   * refused parts, nothing of the text is served (the intent's read carries refused instead of
   * patches) or given to the agent, and no report stands against it: every machine counts as not
   * compared. Reports kept from before are deleted when the owner replaces the text.
   */
  refused?: IntentRefusalReason;
}

enum IntentPathSort {
  position: "position",
  positionDesc: "-position",
  path: "path",
  pathDesc: "-path",
}

// The Go names say whose values they are: "hostname" also sorts machines.
@extension(
  "x-enum-varnames",
  #["IntentReportHostname", "IntentReportHostnameDesc", "IntentReportReportedAt", "IntentReportReportedAtDesc"]
)
enum IntentReportSort {
  hostname: "hostname",
  hostnameDesc: "-hostname",
  reportedAt: "reportedAt",
  reportedAtDesc: "-reportedAt",
}

@route("/clusters/{clusterId}/intent")
@tag("Intent")
interface IntentReports {
  /**
   * List the field paths of the cluster's intent with the number of machines in each state. A
   * cluster without an intent has none. Ties of a sort are broken by position.
   */
  @operationId("listIntentPaths")
  @get
  @route("/paths")
  listPaths(
    ...ClusterPath,
    ...PageParams,
    @query sort?: IntentPathSort = IntentPathSort.position,
    @query(#{ explode: true }) document?: string[],

    /** Paths that start with this prefix. */
    @query pathPrefix?: string,

    /** Paths with at least one machine in one of these states. */
    @query(#{ explode: true }) state?: IntentPathState[],
  ): PageResponse<IntentPathSummary> | CommonErrors | ProblemResponse<404>;

  /**
   * List the machines of the cluster with how each stands against the intent: one report per
   * machine, also for a machine not compared yet (comparison none). Ties of a sort are broken by
   * machineId.
   *
   * path and state together keep a machine when one entry of its report has one of the paths in
   * one of the states, so "path=p&state=differs" lists the machines where p differs.
   */
  @operationId("listIntentReports")
  @get
  @route("/reports")
  listReports(
    ...ClusterPath,
    ...PageParams,
    @query sort?: IntentReportSort = IntentReportSort.hostname,
    @query(#{ explode: true }) machineId?: string[],
    @query(#{ explode: true }) comparison?: IntentComparison[],

    /** Machines whose report has an entry for one of these field paths (exact). */
    @query(#{ explode: true }) path?: string[],

    /** Machines whose report has an entry in one of these states. */
    @query(#{ explode: true }) state?: IntentPathState[],
  ): PageResponse<IntentReport> | CommonErrors | ProblemResponse<404>;
}

@route("/machines/{machineId}")
@tag("Intent")
interface MachineIntentReports {
  /** Read how one machine stands against its cluster's intent. */
  @operationId("getMachineIntentReport")
  @get
  @route("/intent-report")
  getReport(@path machineId: string): {
    @statusCode statusCode: 200;
    @body body: IntentReport;
  } | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Validation of a text

/** How much a problem of a validation weighs. */
// The Go names say whose values they are: "error" and "warning" are common words.
@extension("x-enum-varnames", #["IntentValidationError", "IntentValidationWarning"])
enum IntentValidationSeverity {
  /** Talos refuses it on every configuration of the line the hub tried. */
  `error`,

  /**
   * Talos takes it, or refuses it only on some machines of the line (the message says which):
   * worth a look before it is saved or applied.
   */
  warning,
}

/** What a problem of a validation is about. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "IntentProblemUnknownField",
    "IntentProblemUnknownDocument",
    "IntentProblemInvalidValue",
    "IntentProblemConflict",
    "IntentProblemDeprecated",
    "IntentProblemMoved",
    "IntentProblemNoEffect"
  ]
)
enum IntentValidationKind {
  /** A field the line's schema does not describe. */
  unknownField,

  /** A document kind the line does not know. */
  unknownDocument,

  /** A value Talos refuses. */
  invalidValue,

  /** Settings Talos refuses together, in the text or with what the line's machines carry. */
  conflict,

  /** A field Talos still takes and its line's schema no longer describes, or says is deprecated. */
  deprecated,

  /** A field Talos still takes whose place is now another one: hint says where. */
  moved,

  /**
   * An empty list or a null, in patches: Talos merges a patch into what the machine has, so it
   * removes nothing. Said of a document that gives another value besides.
   */
  noEffect,
}

/** The text to validate, and for what. */
model IntentValidationRequest {
  /**
   * The text, as the intent's text or a layer's text is written. The text is held to the rules of
   * the intent's text first: a text a save would refuse gets the same 422, and is not validated.
   */
  @minLength(1)
  @maxLength(262144)
  patches: string;

  /**
   * The form of the intent the text will be saved to (ClusterIntent.form): a text of settings is
   * held to a settings save's rules, what it removes is taken from the configurations tried before
   * its values are set, and a value it keeps from the machine is not judged. A text of the whole
   * form is not validated here (422): its save checks it. Absent: patches.
   */
  form?: IntentForm;

  /**
   * The target the text will be saved with as a layer; absent for the intent's own text. A role
   * target is validated on that role only, a machine target on that machine's role and Talos line; a
   * labels target on both roles. A machine target that names no machine of the cluster gets 422.
   */
  target?: IntentLayerTarget;

  /**
   * The Talos lines to validate for, such as "1.14", instead of the lines of the cluster's machines
   * (or of the machines the target reaches). Needed for a cluster that has no machines yet.
   */
  @minItems(1)
  @maxItems(8)
  talosLines?: TalosLine[];
}

/** A Talos line: the major and minor version, such as "1.14". */
@pattern("^[0-9]{1,3}\\.[0-9]{1,3}$")
scalar TalosLine extends string;

/** One field of a document kind, as the configuration schema Talos publishes for a line describes it. */
model TalosField {
  /**
   * The field's path in its document, its keys joined by dots, with "[]" for the items of a list:
   * "machine.certSANs", "machine.network.interfaces[].addresses".
   */
  @maxLength(512)
  path: string;

  /** The type the schema gives the field: object, array, string, integer, number or boolean. Absent when it gives none. */
  @maxLength(16)
  type?: string;

  /** The values the schema allows, when it lists them, as text. */
  @maxItems(64)
  values?: string[];

  /** The first sentence of the schema's description of the field. */
  @maxLength(300)
  description?: string;
}

/** The fields of one document kind of a Talos line. */
model TalosDocumentFields {
  /** The document kind, as the intent's paths name it: "v1alpha1" for the machine configuration, otherwise its kind. */
  @maxLength(128)
  kind: string;

  /** The apiVersion a document of this kind is written with. Absent for the machine configuration. */
  @maxLength(128)
  apiVersion?: string;

  /** Every field of the kind, a parent before its children. */
  @maxItems(5000)
  fields: TalosField[];
}

/** The fields of every document kind a Talos line's configuration schema knows. */
model TalosLineFields {
  line: TalosLine;

  /** The document kinds, by kind. */
  @maxItems(256)
  documents: TalosDocumentFields[];
}

@route("/talos-lines/{line}/fields")
@tag("Intent")
interface TalosLineFieldsRead {
  /**
   * Read the fields of a Talos line's configuration, from the schema Talos publishes for that line,
   * which the hub carries: the console offers them while a text is typed. It is the same for every
   * caller and holds nothing of any cluster. A line the hub carries no schema for gets 404.
   */
  @operationId("getTalosLineFields")
  @get
  get(@path line: TalosLine): {
    @statusCode statusCode: 200;
    @body body: TalosLineFields;
  } | CommonErrors | ProblemResponse<404>;
}

/** One problem the hub found in a text for one Talos line. */
model IntentValidationProblem {
  /**
   * The document, as the intent's paths name it: its kind, "kind/name" for a named document,
   * "v1alpha1" for the machine configuration. Absent when the problem comes from documents together.
   */
  @maxLength(256)
  document?: string;

  /** The field path in the document, as the intent's paths are written, when it is known. */
  @maxLength(1024)
  path?: string;

  /** The line of the text the problem is at, counted from 1, when it is known. */
  @minValue(1)
  line?: int32;

  severity: IntentValidationSeverity;
  kind: IntentValidationKind;

  /**
   * Talos's own message, or what the line's schema says in words. A message of Talos may quote a value
   * of the text, as the text itself does.
   */
  @maxLength(4096)
  message: string;

  /** Where a field moved to, when it did. */
  @maxLength(512)
  hint?: string;
}

/** The problems of a text for one Talos line. */
model IntentValidationLine {
  line: TalosLine;

  /**
   * False when the hub cannot validate for this line (it validates for 1.13 and 1.14); problems is
   * then empty.
   */
  validated: boolean;

  /** At most the first 100, in the order of the text; problems without a line last. */
  @maxItems(100)
  problems: IntentValidationProblem[];

  /**
   * What applying the text means on this line through the manage mode: its warnings and the paths
   * never applied. Present when validated is true.
   */
  apply?: ApplyWarningsLine;
}

/**
 * The hub's advice on a text, per Talos line. It is advice: a machine's own Talos is the last word,
 * and the agent's comparison says what each machine would make of the text. Nothing of the text or
 * of the answer is kept.
 */
model IntentValidation {
  /** The lines, in ascending order. */
  @maxItems(8)
  lines: IntentValidationLine[];
}

@route("/clusters/{clusterId}/intent/validation")
@tag("Intent")
interface IntentValidations {
  /**
   * Validate a text for the cluster's Talos lines, before it is saved or applied. Nothing is stored
   * and nothing changes, here or in the cluster; it is read like the intent. Per line, the hub
   * applies the text with Talos's patcher to configurations it generates for that line, for both
   * roles (on Talos 1.14 both for machines first configured on 1.14 and for machines upgraded from
   * 1.13), loads the result with Talos's strict decoder and validates it in a mode that needs no
   * node; and it checks each document against the line's published schema. A field or a document the
   * schema does not describe is an error when Talos refuses it too, a warning when Talos still takes
   * it. The hub is built with the Talos machinery of its newest line: an older line's configurations
   * are generated under that line's version contract and judged by that machinery.
   *
   * A save does not depend on it: what a save refuses is unchanged, and a text with problems can be
   * saved. A text a save would refuse gets 422 with the refused parts, and is not validated. A
   * cluster that has no machines, without talosLines, gets 422 without them. A validation that takes
   * longer than the hub allows gets 503.
   */
  @operationId("validateIntentText")
  @post
  validate(...ClusterPath, @bodyRoot request: IntentValidationRequest): {
    @statusCode statusCode: 200;
    @body body: IntentValidation;
  } | CommonErrors | ProblemResponse<404> | IntentRefusedResponse;
}

// ---------------------------------------------------------------------------
// The revert of an apply

/**
 * A field an intent removes: a machine is held to not having it. Never a document whole, never the
 * machine configuration (v1alpha1) itself, never a field inside a list element.
 */
model IntentRemoval {
  /** The document, as a path names it: its kind, "kind/name" for a named one, "v1alpha1" for the machine configuration. */
  @maxLength(256)
  document: string;

  /** The field path in the document, as a path of the intent names it. */
  @minLength(1)
  @maxLength(1024)
  path: string;
}

/** The owner's choice for a path whose earlier value the hub does not know. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["IntentRevertLeave", "IntentRevertRemove", "IntentRevertValue"])
enum IntentRevertChoiceAction {
  /** The new version does not name the path: the machines keep what they have there. */
  leave,

  /** The new version removes the field: the owner says no machine is to have it. */
  remove,

  /** The new version sets the value the owner writes. */
  value,
}

/** The owner's choice for one unknown path of a revert. */
model IntentRevertChoice {
  /** The layer the path is in; absent for the intent's own text. */
  @maxLength(128)
  layerId?: string;

  @maxLength(256)
  document: string;

  @minLength(1)
  @maxLength(1024)
  path: string;

  action: IntentRevertChoiceAction;

  /**
   * With value only: the value as YAML (a scalar, a list or a map), written at the path in the new
   * text. The new text is then checked as any save, and refused with its parts (422) as a save would
   * be; the hub writes the text again with its YAML encoder, comments kept.
   */
  @minLength(1)
  @maxLength(65536)
  value?: string;
}

/** What to revert. */
model IntentRevertRequest {
  /** The apply request whose version is reverted: the new version is made from the version before it. */
  @minLength(1)
  @maxLength(128)
  applyRequestId: string;

  /** Say what the revert would do, and make nothing. */
  dryRun?: boolean = false;

  /**
   * A choice for each path whose earlier value is unknown, and for no other path. Without dryRun,
   * every unknown path needs one.
   */
  @maxItems(1000)
  choices?: IntentRevertChoice[];
}

/** What a revert does at one path. */
// The Go names say whose values they are: "unknown" and "remove" are words of other resources too.
@extension("x-enum-varnames", #["IntentRevertRemoves", "IntentRevertRestores", "IntentRevertUnnamed", "IntentRevertUnknown", "IntentRevertDocumentAdded", "IntentRevertUnset"])
enum IntentRevertAction {
  /**
   * The reverted version added the field with a scalar value (a string, a number or a boolean, also
   * a map key holding one), and no machine had it before the apply under any part of the intent (by
   * the reports the hub kept when the apply was asked for, each last received from the agent within
   * the ten minutes before): the new version removes it. A map or a list is never removed: it is unknown.
   */
  remove,

  /** The earlier version names the path: its value, or its removal, comes back. */
  restore,

  /**
   * The reverted version added the path, and no machine was held to it before the apply: the new
   * version does not name it, and nothing is removed.
   */
  unnamed,

  /**
   * The hub does not know the earlier value: a machine had the field before the apply, the hub kept
   * no complete and recent reports of the machines then, the reverted version had removed the field,
   * or its value there is a map or a list. The owner chooses; the hub never guesses a value, and a
   * map or a list can only be left or written.
   */
  `unknown`,

  /**
   * The path is in a document the reverted version added. A revert removes no document and writes
   * nothing here: the document stays on the machines it reached (remove it with talosctl).
   */
  documentAdded,

  /**
   * Only for an intent of the settings form: the reverted version set the path and the earlier one
   * does not. The new version does not set it, so each machine it reaches goes back to what another
   * part sets there, or else to Talos's default.
   */
  unset,
}

/** One path of a revert. */
model IntentRevertPath {
  /** The layer the path is in; absent for the intent's own text. */
  @maxLength(128)
  layerId?: string;

  @maxLength(256)
  document: string;

  @maxLength(1024)
  path: string;

  action: IntentRevertAction;

  /** For an unknown path: the choice the request gave, absent when it gave none (a dry run). */
  chosen?: IntentRevertChoiceAction;
}

/** What a revert did, or would do. */
model IntentRevert {
  applyRequestId: string;

  /** The version the apply applied. */
  @minValue(1)
  revertedVersion: int64;

  /**
   * The version the machines held before the apply, which the new version is made from: the later
   * of the one the latest earlier apply request of another version left a machine holding (a machine
   * confirmed, or, in a request that ended done, found already meeting it) and the one last saved
   * from a config import, read from the machines with no apply since.
   */
  @minValue(1)
  earlierVersion: int64;

  /** The intent's version the revert replaced, or would replace. */
  @minValue(1)
  currentVersion: int64;

  dryRun: boolean;

  /** Every path where the new version differs from the reverted one, in the order of the parts. */
  @maxItems(2000)
  paths: IntentRevertPath[];

  /** The new version of the intent; absent on a dry run. Apply it as any version. */
  intent?: ClusterIntent;
}

/** Why a revert cannot be made. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["IntentRevertRefusedTargetChanged", "IntentRevertRefusedChoiceNotAsked", "IntentRevertRefusedChoiceMissing", "IntentRevertRefusedValueNotWritable", "IntentRevertRefusedUnreadable", "IntentRevertRefusedApplyOpen", "IntentRevertRefusedNoEarlierVersion", "IntentRevertRefusedTextRefused", "IntentRevertRefusedNotConfirmed", "IntentRevertRefusedNotLatest", "IntentRevertRefusedNotRemovable", "IntentRevertRefusedDescribedCluster", "IntentRevertRefusedOtherForm", "IntentRevertRefusedOtherContract", "IntentRevertRefusedOtherMachines"])
enum IntentRevertRefusal {
  /** The reverted version changed the target of a layer: revert it by hand. */
  targetChanged,

  /** A choice names a path that is not unknown. */
  choiceNotAsked,

  /** An unknown path has no choice. */
  choiceMissing,

  /** A value that is not one YAML node, or that cannot stand at its path in the text. */
  valueNotWritable,

  /** This hub refuses a kept text of the reverted or the earlier version. */
  unreadable,

  /** The apply request has not ended. */
  applyOpen,

  /**
   * No earlier apply request of another version left a machine holding it and no import read one, or
   * that version is not kept (beyond the newest 100, the last two applied and the last two
   * imported): the hub knows of nothing to go back to.
   */
  noEarlierVersion,

  /** The new text, with the values written, is refused as a save would be: refused lists its parts. */
  textRefused,

  /** No machine of the request ended confirmed: the request changed nothing to revert. */
  notConfirmed,

  /**
   * The intent's current version is not the one the request applied: only the latest change is
   * reverted. Revert the later ones first.
   */
  notLatest,

  /**
   * A choice of remove for a path whose value in the reverted version is a map or a list: removing
   * it would take what the machines held there besides. Leave it, or write a value.
   */
  notRemovable,

  /**
   * The cluster has a description: only the description writes its intent. Revert in the
   * description's files and push, or delete the description first.
   */
  describedCluster,

  /** The intent is of the settings form, and the version the machines held before is of another. */
  otherForm,

  /** The version the machines held before stands on another contract: another base of Talos. */
  otherContract,

  /**
   * The current version covers a machine the one before did not, or names its machines another way
   * (by a description's keys, or by an import): what a machine held before may not be known, and a
   * revert would put it back to Talos's defaults.
   */
  otherMachines,
}

/** Problem details of a refused revert. Never repeats a value. */
model IntentRevertProblem {
  ...Problem;

  revertRefusal?: IntentRevertRefusal;

  /** The layer of the path or of the target the refusal is about. */
  @maxLength(128)
  layerId?: string;

  @maxLength(256)
  document?: string;

  @maxLength(1024)
  path?: string;

  @maxItems(100)
  refused?: IntentRefusedPart[];
}

@error
model IntentRevertProblemResponse<Status extends int32> {
  @statusCode statusCode: Status;
  @header contentType: "application/problem+json";
  @body body: IntentRevertProblem;
}

@route("/clusters/{clusterId}/intent/reverts")
@tag("Intent")
interface IntentReverts {
  /**
   * Make a new version of the intent that reverts an apply: the version before the one the apply
   * applied (its text and layers), with a removal for every path the reverted version added where
   * no machine had the field before the apply, by the reports the hub kept when the apply was asked
   * for. A path whose earlier value the hub does not know is said, and the request chooses for it;
   * the hub never guesses. Only the latest change is reverted: the request must have ended with at
   * least one machine confirmed, and the intent's current version must be the one it applied. A dry
   * run makes every check the revert makes. Nothing changes in the cluster: apply the new version as any. Operator on
   * the cluster, like a save. If-Match must carry the intent's current etag, also on a dry run; a
   * stale one gets 412, whatever the revert would make. A request that has not ended gets 409, as
   * does a reverted version that changed a layer's target, and one whose earlier version is not
   * kept; a choice that is missing, not asked or not writable gets 422, as does a new text a save
   * would refuse.
   *
   * An intent of the settings form goes back whole: the earlier version's text and layers with their
   * targets, no removal and no choice (one gets 422 choiceNotAsked), since a setting no part says
   * is Talos's default. The new version keeps the current contract and covers the current machines;
   * an earlier version of another form or contract, one that did not cover each of them, and one
   * with a layer for other machines get 409. An intent of the whole form gets 409.
   */
  @operationId("revertClusterIntent")
  @post
  revert(...ClusterPath, ...IfMatchHeader, @bodyRoot request: IntentRevertRequest):
    | ETagged<200, IntentRevert>
    | CommonErrors
    | ProblemResponse<404>
    | IntentRevertProblemResponse<409>
    | ProblemResponse<412>
    | IntentRevertProblemResponse<422>;
}

// Structured edits

/** How an edited value is written in the text. */
enum IntentFieldType {
  /** true or false, as YAML's own. */
  bool,

  /** A decimal number, as YAML's own. */
  number,

  /** A quoted string. */
  string,
}

/** One field set to a value. */
model IntentFieldEdit {
  /** The document: v1alpha1 (the machine configuration) or KubeNodeConfig. */
  document: string;

  /** Field names joined by "."; a map key as {=name}, as the cluster's settings name a field. A key known only by its digest cannot be edited. */
  @minLength(1)
  @maxLength(512)
  path: string;

  @maxLength(4096)
  value: string;

  type: IntentFieldType;
}

/** Field edits made in one save. */
model IntentFieldEdits {
  @minItems(1)
  @maxItems(256)
  edits: IntentFieldEdit[];
}

@route("/clusters/{clusterId}/intent")
@tag("Intent")
interface IntentEdits {
  /**
   * Set fields of the cluster's text: each edit sets one field of the one document of its kind,
   * which is added when the text has none; the rest of the text and its comments stay. If-Match must
   * carry the intent's etag. The result is saved as a replace of the text is, with every check: a
   * text this hub refuses gets 422, and nothing is saved. A cluster without an intent gets 404:
   * declare one first.
   */
  @operationId("editClusterIntent")
  @post
  @route("/edits")
  editText(...ClusterPath, ...IfMatchHeader, @bodyRoot edits: IntentFieldEdits):
    | ETagged<200, ClusterIntent>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>
    | IntentRefusedResponse;

  /** Set fields of a layer's text, as editClusterIntent does for the cluster's text. If-Match must carry the layer's etag. */
  @operationId("editIntentLayer")
  @post
  @route("/layers/{layerId}/edits")
  editLayer(...ClusterPath, ...IntentLayerPath, ...IfMatchHeader, @bodyRoot edits: IntentFieldEdits):
    | ETagged<200, IntentLayer>
    | CommonErrors
    | ProblemResponse<404>
    | ProblemResponse<409>
    | ProblemResponse<412>
    | IntentRefusedResponse;
}

// ---------------------------------------------------------------------------
// Format and rewrite of a text

/** What a format of a text does. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["IntentFormatLayout", "IntentFormatSchemaOrder", "IntentFormatRewrite"])
enum IntentFormatAction {
  /**
   * Two-space indentation, one quoting style (plain where the value reads back the same, double
   * quotes otherwise), "---" between documents, no line folding, LF line ends. Key order and
   * comments stay as written.
   */
  layout,

  /**
   * As layout, and the fields of each document in the order Talos's types declare them; keys Talos
   * does not declare after the others in their own order, the entries of a map (labels and the like)
   * in their own order. A comment stays with its field, so it may move; none is lost.
   */
  schemaOrder,

  /**
   * Move the fields Talos 1.14 took from the machine configuration to the KubeNodeConfig document,
   * forward only: machine.nodeLabels, nodeAnnotations and nodeTaints to its labels, annotations and
   * taints, and machine.kubelet.nodeIP, registerWithFQDN and skipNodeRegistration to its fields of
   * the same names. The text's own KubeNodeConfig takes them, or a new one after the machine
   * configuration; a parent the move leaves empty goes. The rest of the text is laid out as layout
   * does.
   */
  rewrite,
}

/** The text to format, and how. */
model IntentFormatRequest {
  /**
   * The text, as the intent's text or a layer's text is written. The text is held to the rules of
   * the intent's text first: a text a save would refuse gets the same 422.
   */
  @minLength(1)
  @maxLength(262144)
  patches: string;

  action: IntentFormatAction;

  /**
   * The target the text is saved with as a layer; absent for the intent's own text. Used by rewrite
   * only: the result is validated for the machines the target reaches, as validateIntentText does.
   */
  target?: IntentLayerTarget;
}

/** What one change of a format is. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "IntentFormatChangeLayout",
    "IntentFormatChangeLineEnds",
    "IntentFormatChangeFieldOrdered",
    "IntentFormatChangeCommentMoved",
    "IntentFormatChangeFieldMoved",
    "IntentFormatChangeDocumentAdded",
    "IntentFormatChangeEmptiedRemoved",
    "IntentFormatChangeNote"
  ]
)
enum IntentFormatChangeKind {
  /** Indentation, quoting or separators change. */
  layout,

  /** Lines end with LF where the text had CRLF. */
  lineEnds,

  /** A field moves to its place in Talos's order. */
  fieldOrdered,

  /** A comment moves with its field. */
  commentMoved,

  /** A field moves to another document (rewrite). */
  fieldMoved,

  /** A document is added (rewrite). */
  documentAdded,

  /** A field or a document the rewrite left empty goes. */
  emptiedRemoved,

  /** Something worth knowing about the result, in words. */
  note,
}

/** One change of a format, in words. */
model IntentFormatChange {
  kind: IntentFormatChangeKind;

  /** The document, as the intent's paths name it, when the change is in one. */
  @maxLength(256)
  document?: string;

  /** The field path in the document, as the intent's paths are written, when the change is of a field. */
  @maxLength(1024)
  path?: string;

  /** The line of the text sent, counted from 1, when the change is at one. */
  @minValue(1)
  line?: int32;

  @maxLength(1024)
  message: string;
}

/** Why a format is refused. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "IntentFormatLostComment",
    "IntentFormatDataChanged",
    "IntentFormatNotFormattable",
    "IntentFormatChangesMeaning",
    "IntentFormatAliased",
    "IntentFormatConflictingValues",
    "IntentFormatNoMachines",
    "IntentFormatLineUnknown",
    "IntentFormatMixedLines",
    "IntentFormatLineTooOld",
    "IntentFormatInvalidResult",
    "IntentFormatUpgradedMachines",
    "IntentFormatRefusedResult",
    "IntentFormatTooLarge",
    "IntentFormatNodeRoleImplicit",
    "IntentFormatAgentNotConnected"
  ]
)
enum IntentFormatRefusalReason {
  /** The result would not hold every comment of the text (layout: in its place). */
  lostComment,

  /** The result would not hold the same data as the text. */
  dataChanged,

  /** A part of the text the hub does not format, such as a separator line with more on it. */
  notFormattable,

  /** rewrite: a field whose Talos 1.14 form is a change of meaning, not a move (cluster.allowSchedulingOnControlPlanes). */
  changesMeaning,

  /** rewrite: an anchor, an alias or a merge key over a field that would move. */
  aliased,

  /** rewrite: a field set one way in its old place and another in KubeNodeConfig. */
  conflictingValues,

  /** rewrite: the cluster has no machines, so the hub does not know its Talos line. */
  noMachines,

  /** rewrite: a machine's Talos version the hub cannot read, or a line it does not validate for. */
  lineUnknown,

  /** rewrite: the cluster's machines are on more than one Talos line. */
  mixedLines,

  /** rewrite: a machine below Talos 1.14.0, which does not know KubeNodeConfig. */
  lineTooOld,

  /** rewrite: Talos would refuse the result on the cluster's line. */
  invalidResult,

  /** rewrite: machines first configured on Talos 1.13 carry the old fields, and Talos refuses KubeNodeConfig beside them. */
  upgradedMachines,

  /** The result is a text a save would refuse. */
  refusedResult,

  /** The result is longer than a text may be. */
  tooLarge,

  /**
   * rewrite: a control plane may hold neither the old fields nor a KubeNodeConfig of its own, so that
   * Talos adds its role label and NoSchedule taint itself; a KubeNodeConfig is used as written, and
   * the rewritten text would lose them.
   */
  nodeRoleImplicit,

  /** rewrite: the cluster's agent is not connected, so its last report cannot stand for the machines now. */
  agentNotConnected,
}

/** Why a format is refused, in words. */
model IntentFormatRefusal {
  reason: IntentFormatRefusalReason;

  /** The document, as the intent's paths name it, when the refusal is about one. */
  @maxLength(256)
  document?: string;

  /** The field path in the document, when the refusal is about a field. */
  @maxLength(1024)
  path?: string;

  /** The line of the text sent, counted from 1, when known. */
  @minValue(1)
  line?: int32;

  @maxLength(4096)
  message: string;
}

/**
 * A text formatted, or why not. Nothing is kept: the text is the caller's to put in place of its
 * own, or not.
 */
model IntentFormat {
  action: IntentFormatAction;

  /** The new text; absent when the format is refused. Equal to the text sent when nothing changes. */
  @maxLength(262144)
  patches?: string;

  /** The changes in words, in the order of the text; empty when nothing changes. At most 200. */
  @maxItems(200)
  changes: IntentFormatChange[];

  /** Why the format is refused; empty when it is not. Nothing is changed by a refused one. At most 100. */
  @maxItems(100)
  refusals: IntentFormatRefusal[];

  /** rewrite: the Talos line the text is rewritten for, when the hub knows it. */
  talosLine?: TalosLine;

  /** rewrite: the hub's validation of the new text, as validateIntentText gives it, when a new text was made. */
  validation?: IntentValidation;
}

@route("/clusters/{clusterId}/intent/format")
@tag("Intent")
interface IntentFormats {
  /**
   * Format a text, or rewrite it for the Talos line of the cluster's machines. Nothing is stored and
   * nothing changes, here or in the cluster; it is read like the intent, and the answer is a text the
   * caller may put in place of its own. The text is formatted on its YAML node tree, never with
   * Talos's encoder, and the result is checked against the text before it is answered: the same data
   * (for rewrite, the same once the moved fields are back in their places) and every comment still
   * there; otherwise the format is refused and the text is left as it is.
   *
   * rewrite needs every machine of the cluster on one Talos line, 1.14.0 or later; it is refused with
   * the reason otherwise, and for cluster.allowSchedulingOnControlPlanes, for anchors or aliases over
   * a moved field and for a field set two ways. The new text is validated as validateIntentText does,
   * for the machines the target reaches; a result Talos would refuse is refused. Talos 1.14 refuses a
   * KubeNodeConfig document on a machine whose own configuration still has machine.nodeLabels (control
   * planes first configured on Talos 1.13 have it) or one of the other old fields, so the rewrite is
   * refused unless the agent's last report of the cluster's settings shows that no machine carries
   * them (as far as the report can tell: a false boolean and an empty map or struct are not in it);
   * the old fields stay valid on Talos 1.14, with a warning. A control plane that holds neither the
   * old fields nor a KubeNodeConfig gets its role label and NoSchedule taint from Talos itself, which a
   * KubeNodeConfig would not keep (Talos only warns of a lost label and does not check the taint): the
   * rewrite is refused unless the report shows, by machine, the role label in a KubeNodeConfig on every
   * control plane, read from a member list read whole. A cluster whose agent is not connected is refused. A
   * rewrite removes nothing from the machines and adds no label or taint of its own.
   *
   * A text a save would refuse gets 422 with the refused parts. A rewrite that takes longer than the
   * hub allows gets 503.
   */
  @operationId("formatIntentText")
  @post
  format(...ClusterPath, @bodyRoot request: IntentFormatRequest): {
    @statusCode statusCode: 200;
    @body body: IntentFormat;
  } | CommonErrors | ProblemResponse<404> | IntentRefusedResponse;
}

// ---------------------------------------------------------------------------
// The import of the cluster's configuration as the intent's first version

/** One part of an import proposal: the intent's text, or one targeted layer, as ready text. */
model IntentImportPart {
  /** The machines the part reaches: absent for the intent's text, which reaches every machine. */
  target?: IntentLayerTarget;

  /** The part as YAML text in the strategic-merge form of Talos; a save would keep it. */
  @minLength(1)
  @maxLength(262144)
  patches: string;

  /** The field paths the text names. */
  @minValue(1)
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

/** Why a field set on the cluster is not in the proposal. */
enum IntentImportLeftOutReason {
  /** The hub holds the value, or the name of a map key on its path, only as the agent's keyed digest, or not at all (a secret). */
  digest,

  /** An image (the kubelet's): the Kubernetes and Talos upgrades own it, and an intent that names it would differ after each. */
  image,
}

/**
 * A field set on the cluster that the proposal does not hold. Only the fields the manage mode may change
 * are reported by the agent as the cluster's settings, so only they can be listed: the rest of a
 * machine's configuration is not imported and not listed.
 */
model IntentImportLeftOut {
  /** The document: v1alpha1 for the machine configuration, or the kind of another document. */
  @minLength(1)
  @maxLength(128)
  document: string;

  /**
   * The field path, as the cluster's settings name it: field names joined by dots, a map key as
   * {=name}, or {#digest} when the hub holds it only as a digest.
   */
  @minLength(1)
  @maxLength(1024)
  path: string;

  /** Why the field is left out. */
  reason: IntentImportLeftOutReason;

  /** The machines on which the field is set and not imported. */
  @minValue(1)
  machines: int32;
}

/**
 * A kind of document the machines' configurations hold that the import does not read: none of its
 * fields is in the proposal or in leftOut. Only the kind is given, never a name or a value.
 */
model IntentImportUnreadDocument {
  /** The kind of the document, as Talos names it (RegistryMirrorConfig, for one). */
  @minLength(1)
  @maxLength(128)
  kind: string;

  /** The machines whose configuration holds a document of this kind. */
  @minValue(1)
  machines: int32;
}

/**
 * A proposal for the intent's first version, made from what the hub already holds of the cluster:
 * the agent's last report of its settings, the fields the manage mode may change, and nothing else
 * of a machine's configuration. A value the agent sent in clear and equal on every machine goes to
 * the intent's text; equal on every machine of a role but not on all, to a layer of that role; any
 * other value in clear, to a layer of its machine. A field the hub holds only as a digest and the
 * kubelet's image are listed as left out. Each part is checked as a save would check it, and one a
 * save would refuse is left out with its refused parts. Together the parts give every machine its
 * own values in clear, and no value of another machine. An intent holds at most 100 layers: the
 * layers of one machine past that bound are not proposed, and layersNotProposed counts them.
 * Nothing is stored and nothing changes: the owner saves the parts with createClusterIntent and
 * createIntentLayer.
 */
model IntentImportProposal {
  /** The cluster the proposal is for. */
  clusterId: string;

  /** When the hub received the report the proposal is made from. */
  observedAt: utcDateTime;

  /** The machines whose settings the report carried: every machine of the cluster. */
  @minValue(1)
  machines: int32;

  /** Of them, control planes. */
  @minValue(0)
  controlPlanes: int32;

  /** Of them, workers. */
  @minValue(0)
  workers: int32;

  /**
   * The parts, in the order they take effect: the intent's text first when there is one, then the
   * layers of roles (control planes, then workers), then the layers of one machine by machine id.
   * At most one text and 100 layers, the bound of an intent.
   */
  @maxItems(101)
  parts: IntentImportPart[];

  /** Parts left out, with why. */
  @maxItems(101)
  refusedParts: IntentImportRefusedPart[];

  /**
   * The layers of one machine not proposed because an intent holds at most 100 layers: those of the
   * machines last by id. Their values are not in the proposal; 0 when every layer is in it.
   */
  @minValue(0)
  layersNotProposed: int32;

  /** Fields set on the cluster and not in the proposal, by document and path. At most 4096. */
  @maxItems(4096)
  leftOut: IntentImportLeftOut[];

  /**
   * The kinds of documents the machines hold that the import does not read, with how many machines
   * hold each, by kind. Read from the agent's last report of the machines' configurations; absent
   * when the hub holds no such report (an agent or a hub older than this field).
   */
  @maxItems(256)
  unreadDocuments?: IntentImportUnreadDocument[];

  /**
   * Of the machines, those whose document kinds the report read whole: unreadDocuments counts only
   * them. Absent with unreadDocuments.
   */
  @minValue(0)
  documentsRead?: int32;
}

/**
 * Why the hub makes no import proposal (409). New values may be added; a client shows the detail for
 * a value it does not know.
 */
enum IntentImportConflict {
  /** The cluster has an intent: the import makes the first version only. */
  hasIntent,

  /** The agent has not reported the cluster's settings to this hub since it began keeping what an import needs. */
  notReported,

  /**
   * The agent's last report holds no machine's settings: each machine's Talos line has no list of
   * settings, or its configuration could not be read, or the agent is older than the hub and sends
   * none.
   */
  noMachineRead,

  /** The agent's last report did not read the settings of every machine (the detail counts them). */
  machinesNotRead,

  /** The agent's last report did not read the cluster's member list whole: a machine may be missing. */
  membersNotRead,

  /** The cluster has more settings than the hub keeps of a report. */
  tooMany,

  /** The cluster's machines are not those of the agent's last report of its settings: the next report settles it. */
  machinesChanged,

  /** The hub no longer proposes from the report: import the cluster's configuration (createConfigImport). */
  useConfigImport,
}

/** Problem details of a refused import proposal (409): conflict says why. */
model IntentImportProblem {
  ...Problem;
  conflict: IntentImportConflict;
}

/** No import proposal. */
@error
model IntentImportConflictResponse {
  @statusCode statusCode: 409;
  @header contentType: "application/problem+json";
  @body body: IntentImportProblem;
}

@route("/clusters/{clusterId}/intent/import-proposal")
@tag("Intent")
interface IntentImports {
  /**
   * No longer proposes anything: every call gets 409 with the reason useConfigImport. A config
   * import (createConfigImport) reads the machines and proposes the first intent. The operation
   * goes with the patches form.
   */
  @operationId("getIntentImportProposal")
  @get
  get(...ClusterPath): IntentImportProposal | CommonErrors | ProblemResponse<404> | IntentImportConflictResponse;
}

// ---------------------------------------------------------------------------
// The whole form rendered for one machine

/** Where a field of a rendering comes from. */
model IntentRenderedField {
  /** The document: "v1alpha1" for the machine configuration, else its kind, and "/" and its name for a named one. */
  @maxLength(512)
  document: string;

  /** The field's path in the document, as a path of the intent names it. */
  @maxLength(4096)
  path: string;

  /** The layer that set it; absent when the intent's text did. */
  @maxLength(128)
  layerId?: string;

  /** True when the value stays on the machine (written `!kept`): the machine's own fills it. */
  kept: boolean;

  /** The line of text, from 1, that holds the field's key; absent when the hub could not place it. */
  @minValue(1)
  line?: int32;

  /**
   * True when Talos's generated base gives the value and no setting does (with `kept`, a value of
   * the cluster's secrets that stays on the machine): only in the whole configuration of a
   * machine, read from a config import (`configImport`).
   */
  talosDefault?: boolean;
}

/**
 * A machine's configuration as an intent of the whole form gives it: the intent's text and the
 * layers that reach the machine, narrower over broader. Computed by the hub from the texts alone,
 * no value read from the cluster: a value the machine keeps is written `!kept`, and the images
 * upgrades own, which are never in the texts, are the machine's. For an intent of the settings
 * form it is the settings that reach the machine, merged as the agent merges them (a value tagged
 * `!replace`, `!remove` or `!kept` keeps its tag); the rest of the machine's configuration is
 * Talos's base, which the agent makes in the cluster and the hub does not hold.
 */
model IntentRendering {
  /** The machine. */
  machineId: string;

  /** The intent's version rendered. */
  version: int64;

  /** The configuration documents, YAML, `!kept` where the machine's own value stays. */
  @maxLength(4194304)
  text: string;

  /** Each field of text, in its order, with the part that set it. At most 10000. */
  @maxItems(10000)
  fields: IntentRenderedField[];

  /**
   * Layers targeted by node labels: whether one reaches the machine is decided by its Node's labels,
   * which the hub does not hold, so they are not in text. At most 100.
   */
  @maxItems(100)
  labelLayerIds: string[];
}

@route("/clusters/{clusterId}/intent/machines/{machineId}/rendering")
@tag("Intent")
interface IntentRenders {
  /**
   * Render a machine's configuration from an intent of the whole form, or the settings that reach
   * the machine from an intent of the settings form. With `configImport`, an intent of the settings
   * form gives the machine's whole configuration as the agent rendered it in that import, from
   * Talos's base and the settings, with the cluster's secrets `!kept`: each field says whether a
   * setting or Talos's base gives it. Nothing changes, here or in the cluster. It answers the intent's texts, as reading the intent does: only operators and
   * admins of the cluster read it. A cluster without an intent, or a machine that is not the
   * cluster's, gets 404. An intent of the patches form, a text or a layer this hub now refuses, layers
   * that do not merge for the machine, or a configuration of more than 10000 fields gets 409; so does,
   * with `configImport`, an import that is not ready or not of this cluster's settings intent at
   * its current version, or that did not render the machine (the reason is in the detail).
   */
  @operationId("renderClusterIntent")
  @get
  render(
    ...ClusterPath,

    /** The machine, by its id. */
    @path
    @minLength(1)
    @maxLength(128)
    machineId: string,

    /** A config import whose read rendered the machine: the whole configuration is answered. */
    @query
    @minLength(1)
    @maxLength(128)
    configImport?: string,
  ): IntentRendering | CommonErrors | ProblemResponse<404> | ProblemResponse<409>;
}
