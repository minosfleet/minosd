// The history of a cluster: one feed, newest first, of what the hub already
// keeps about it: the saved versions of its intent, its apply and upgrade
// requests, and the changes its agent observed. It is a read of those records and nothing
// more: the feed itself is not stored.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** What an entry of a cluster's history is. */
// The Go names say whose values they are: "version", "apply" and "change" alone name other things.
@extension("x-enum-varnames", #["HistoryKindVersion", "HistoryKindApply", "HistoryKindChange", "HistoryKindUpgrade"])
enum HistoryKind {
  /** A version of the cluster's intent was saved. */
  version,

  /** An apply request of the cluster. */
  apply,

  /** The agent observed a change of a machine's configuration. */
  change,

  /** An upgrade request of the cluster, with the observed changes it explains. */
  upgrade,
}

/** How a path changed. */
// The Go names say whose values they are: added and removed are also kinds of changes.
@extension("x-enum-varnames", #["HistoryPathAdded", "HistoryPathRemoved", "HistoryPathChanged"])
enum HistoryPathChange {
  added,
  removed,
  changed,
}

/** One field path in an entry of the history. */
model HistoryPath {
  /**
   * The configuration document, as a path of the intent names it: "v1alpha1" for the machine
   * configuration, the kind, or "kind/name" for a named document. Absent for an observed change,
   * whose path is in the machine configuration as the agent read it.
   */
  @minLength(1)
  document?: string;

  /** The field path, named as the intent's paths and the changes name them. */
  @minLength(1)
  path: string;

  /**
   * The field's name in words: the first sentence of its description in the configuration schema of
   * the cluster's Talos line. Absent when the schema has none for this path.
   */
  @minLength(1)
  @maxLength(160)
  name?: string;

  change: HistoryPathChange;

  /** The targeted layer of the intent the path is in; absent for the intent's own text. */
  @minLength(1)
  layerId?: string;

  /**
   * The value the saved version sets at the path, as JSON, when the path was added or changed and
   * the value is at most 200 bytes of JSON. Only in an entry of a saved version, and only for an
   * operator or an admin of the cluster: the hub has that value in the intent's text, which only
   * they read; absent for a viewer. No value from before, and no value of an observed change, is
   * ever given.
   */
  @maxLength(200)
  value?: string;
}

/** Why a saved version's entry lists no paths. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["HistoryPathsRefused", "HistoryPathsPreviousNotKept", "HistoryPathsPreviousRefused"])
enum HistoryPathsNotShown {
  /** This hub refuses the version's text. */
  refused,

  /** The version before it is no longer kept, so nothing can be compared. */
  previousNotKept,

  /** This hub refuses the text of the version before it, so nothing can be compared: this version's own text is taken. */
  previousRefused,
}

/** A saved version of the cluster's intent, with the paths that changed against the kept version before it. */
model HistoryVersionEntry {
  @extension("x-enum-varnames", #["HistoryEntryVersion"])
  kind: "version";

  /** The entry's id, unique in the cluster's history. */
  @minLength(1)
  id: string;

  /** When the version was saved. */
  at: utcDateTime;

  /** The version's number, as its kept version reads. */
  @minValue(1)
  version: int64;

  /** Who saved it. */
  savedBy: Actor;

  /** The version the paths are compared with; absent for the first version the cluster had. */
  @minValue(1)
  comparedWith?: int64;

  /** Present when the entry lists no paths, with why. */
  pathsNotShown?: HistoryPathsNotShown;

  /** The paths added, removed or changed against comparedWith, in the order of the texts; at most 100. */
  @maxItems(100)
  paths: HistoryPath[];

  /** How many more paths changed than are listed. */
  @minValue(0)
  pathsLeftOut: int32;
}

/** An apply request of the cluster, as its own read gives it. */
model HistoryApplyEntry {
  @extension("x-enum-varnames", #["HistoryEntryApply"])
  kind: "apply";

  /** The entry's id, unique in the cluster's history: the request's id. */
  @minLength(1)
  id: string;

  /** When the request was made. */
  at: utcDateTime;

  request: ApplyRequest;
}

/** One observed change that an upgrade request explains, without its values. */
model HistoryUpgradeChange {
  /** The machine. */
  @minLength(1)
  machineId: string;

  /** When the change was observed. */
  at: utcDateTime;

  /** The field path, as the changes name it. */
  @minLength(1)
  path: string;

  /** The field's name in words, as a path of the history gives it; absent when the schema has none. */
  @minLength(1)
  @maxLength(160)
  name?: string;
}

/**
 * An upgrade request of the cluster, as its own read gives it, with the observed changes it explains.
 * A change is the request's own when all of these hold: it is of a machine the request reported; it
 * was observed from one minute before that machine's step began to five minutes after it ended (or
 * now, while it runs); it is a modification of a field the request moves (for kind kubernetes the
 * images of the API server, the controller manager, the scheduler, kube-proxy and the kubelet; for
 * kind talos the installer image); and the new value is an image whose tag is toVersion, or begins
 * with it and a hyphen. Of kind kubernetes, on a machine whose step failed, a modification of such a
 * field in that time from an image of toVersion to any other value is its own too: its try taken
 * back. Any other change, in that time or not, is an entry of its own.
 */
model HistoryUpgradeEntry {
  @extension("x-enum-varnames", #["HistoryEntryUpgrade"])
  kind: "upgrade";

  /** The entry's id, unique in the cluster's history: the request's id. */
  @minLength(1)
  id: string;

  /** When the request was made. */
  at: utcDateTime;

  request: UpgradeRequest;

  /** The changes that are the request's own, in the order observed; at most 100. */
  @maxItems(100)
  changes: HistoryUpgradeChange[];

  /** How many more of its own changes there are than are listed. */
  @minValue(0)
  changesLeftOut: int32;

  /**
   * How many entries of observed changes on the request's machines, in the time of their steps, are
   * not the request's own: each is an entry of its own in the history, its throughMinosd as an apply
   * request decides it.
   */
  @minValue(0)
  notItsOwn: int32;
}

/** The changes the agent observed on one machine at one time, as the changes of the fleet list them, without their values. */
model HistoryChangeEntry {
  @extension("x-enum-varnames", #["HistoryEntryChange"])
  kind: "change";

  /** The entry's id, unique in the cluster's history: the id of its first change. */
  @minLength(1)
  id: string;

  /** When the changes were observed. */
  at: utcDateTime;

  /** The machine; absent for a change of the cluster as a whole. */
  machineId?: string;

  /** The paths that changed, at most 100; no value, before or after, is given. */
  @maxItems(100)
  paths: HistoryPath[];

  /** How many more paths changed than are listed. */
  @minValue(0)
  pathsLeftOut: int32;

  /**
   * False when no request of the cluster explains the change. An apply request explains it when it
   * sent the machine a configuration within the time the change was observed in (from one minute
   * before the machine's step began to five minutes after it ended); an upgrade request explains the
   * changes HistoryUpgradeEntry calls its own. A change made with talosctl, or by any other way past
   * the hub, is false. True does not prove that the request made the change, only that it could
   * have.
   */
  throughMinosd: boolean;

  /**
   * Present when the entry is a machine joining the cluster or leaving it: paths is then empty and
   * throughMinosd false.
   */
  membership?: MachineMembership;

  /** The apply request that explains the change, when throughMinosd is true because of one. */
  @minLength(1)
  applyRequestId?: string;

  /**
   * The upgrade request whose own the changes are, when throughMinosd is true because of one. Such
   * an entry is listed only when the kinds asked include change and not upgrade; otherwise its
   * changes are in the upgrade's entry.
   */
  @minLength(1)
  upgradeRequestId?: string;
}

/** One entry of a cluster's history. */
@discriminated(#{ envelope: "none", discriminatorPropertyName: "kind" })
union HistoryEntry {
  version: HistoryVersionEntry,
  apply: HistoryApplyEntry,
  change: HistoryChangeEntry,
  upgrade: HistoryUpgradeEntry,
}

// The Go names say whose values they are: "at" alone would name nothing.
@extension("x-enum-varnames", #["HistoryAscending", "HistoryDescending"])
enum HistorySort {
  at: "at",
  atDesc: "-at",
}

@route("/clusters/{clusterId}/history")
@tag("History")
interface ClusterHistory {
  /**
   * List the cluster's history, newest first by default: its kept intent versions, its apply and upgrade
   * requests and the changes its agent observed, in one feed. A change an upgrade request explains
   * is listed inside that request's entry, not as an entry of its own, unless the kinds asked
   * include change and not upgrade. Old values are not given, and no value of an observed change.
   * The same readers as the cluster.
   */
  @operationId("listClusterHistory")
  @get
  list(
    ...ClusterPath,
    ...PageParams,
    @query sort?: HistorySort = HistorySort.atDesc,

    /** Only entries of these kinds. */
    @query(#{ explode: true }) kind?: HistoryKind[],
  ): PageResponse<HistoryEntry> | CommonErrors | ProblemResponse<404>;
}
