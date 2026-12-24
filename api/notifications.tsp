// Notifications: the bell of the console. A short feed of a closed list of
// events about the clusters the caller may read, kept by the hub, and one
// read mark per caller. A notification carries no text from a cluster: it
// names its cluster by id, its kind, and for an apply request its outcome.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

/** What a notification is about. A later version may add a kind. */
// The Go names say whose values they are.
@extension(
  "x-enum-varnames",
  #[
    "NotificationApplyEnded",
    "NotificationDisconnected",
    "NotificationReconnected",
    "NotificationGoodbye",
    "NotificationUpgradeHeld",
    "NotificationControlPlaneJoined",
    "NotificationControlPlaneLeft",
    "NotificationJoinedOnOlderTalos",
    "NotificationWentBack",
    "NotificationUpgradeWaits",
    "NotificationOutOfSync",
    "NotificationVersionWaits"
  ]
)
enum NotificationKind {
  /** An apply request of the cluster ended; outcome says how, applyRequestId which one. */
  applyEnded,

  /** The cluster's agent stopped reporting: the cluster is shown disconnected. */
  disconnected,

  /** The cluster's agent reports again after the cluster was shown disconnected. */
  reconnected,

  /** The cluster's agent said goodbye: its Deployment was deleted in the cluster. */
  goodbye,

  /**
   * An upgrade request of the cluster paused before a machine whose drain disruption budgets hold
   * (pausedFor drainHeld): it waits for a caller; upgradeRequestId says which. Once per pause.
   */
  upgradeHeld,

  /** A control-plane machine joined the cluster: etcd's members may have changed. Once per machine and report. */
  controlPlaneJoined,

  /** A control-plane machine left the cluster: etcd's members may have changed. Once per machine and report. */
  controlPlaneLeft,

  /** A machine joined the cluster on a Talos older than that of every other machine. Once per machine and report. */
  joinedOnOlderTalos,

  /**
   * The cluster runs older than the hub's last finished upgrade of a kind left it (the cluster's
   * observed behind): upgradeRequestId names that upgrade. Once per kind and report in which it
   * first appears.
   */
  wentBack,

  /**
   * A description saved for the cluster names a Talos or Kubernetes version newer than a machine of
   * the cluster runs: an upgrade waits for a person, since a description starts none. Once per
   * description version and kind; upgradeKind, fromVersion and toVersion say which.
   */
  upgradeWaits,

  /**
   * Machines began to differ from the cluster's configuration by a change made outside minosd.
   * Once when it begins, never while an apply runs, and at most once an hour for a cluster.
   */
  outOfSync,

  /**
   * A version of the configuration that an external writer sent (the cluster's lead) would change
   * machines, and waits for its apply; intentVersion says which. Once per version.
   */
  versionWaits,
}

/** How an apply request ended, in one word. */
// The Go names say whose values they are: failed and canceled are also states of requests.
@extension(
  "x-enum-varnames",
  #[
    "NotificationSucceeded",
    "NotificationFailed",
    "NotificationRefused",
    "NotificationStopped",
    "NotificationCanceled"
  ]
)
enum NotificationOutcome {
  /** Every machine was confirmed or already met the intent: the request is done. */
  succeeded,

  /**
   * A machine was not confirmed, the run ended unexpectedly, or the agent refused the request
   * after it took it (also before any machine): see the request.
   */
  failed,

  /** Nothing was changed: the request ended before the agent took it. */
  refused,

  /** The hub stopped following the run: it lost the agent. */
  stopped,

  /** A caller canceled the request. */
  canceled,
}

/**
 * One notification of the bell. Kept by the hub, the newest 100 of each cluster and the newest
 * 1,000 of the fleet; gone with its cluster. It is shown to whoever may read its cluster, decided at each read.
 */
model Notification {
  /** The notification's sequence number, in decimal. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  /** The hub's sequence number: a later notification has a larger one, and none is given twice. */
  @minValue(1)
  sequence: int64;

  /** When the hub recorded it. */
  at: utcDateTime;

  /** The cluster it is about. Its name is read from the cluster. */
  @minLength(1)
  clusterId: string;

  kind: NotificationKind;

  /** For applyEnded only. */
  outcome?: NotificationOutcome;

  /** For applyEnded only: the request, which may no longer be kept. */
  @minLength(1)
  applyRequestId?: string;

  /** For upgradeHeld and wentBack only: the request, which may no longer be kept. */
  @minLength(1)
  upgradeRequestId?: string;

  /** For upgradeWaits only, absent in one that an older hub recorded: what would be upgraded. */
  upgradeKind?: UpgradeKind;

  /** With upgradeKind: the oldest version the cluster ran then. */
  @minLength(1)
  fromVersion?: string;

  /** With upgradeKind: the version asked for. */
  @minLength(1)
  toVersion?: string;

  /** For versionWaits only: the version of the cluster's configuration. */
  @minValue(1)
  intentVersion?: int64;
}

// The Go names say whose values they are.
@extension("x-enum-varnames", #["NotificationAscending", "NotificationDescending"])
enum NotificationSort {
  sequence: "sequence",
  sequenceDesc: "-sequence",
}

/** The caller's read mark: every notification the caller may read, up to readThrough, is read. */
model NotificationReadMark {
  /**
   * The newest notification that is read, of those the caller may read now: its sequence number,
   * 0 when there is none. It can become smaller when that notification is no longer kept or the
   * caller no longer may read its cluster; nothing read becomes unread by that.
   */
  @minValue(0)
  readThrough: int64;

  /** How many notifications the caller may read now are not read. */
  @minValue(0)
  unread: int32;

  /**
   * The version of readThrough. To set the mark, send it back in If-Match in double quotes, exactly
   * as the ETag header carries it, or "*".
   */
  @visibility(Lifecycle.Read)
  @minLength(1)
  etag: string;
}

/** What a client sends to set its read mark. */
model NotificationReadMarkReplace {
  /** The sequence number read through. */
  @minValue(0)
  readThrough: int64;
}

@route("/notifications")
@tag("Notifications")
interface Notifications {
  /**
   * List the notifications of the clusters the caller may read, newest first by default: the
   * same rule as the list of clusters, decided at each read.
   */
  @operationId("listNotifications")
  @get
  list(
    ...PageParams,
    @query sort?: NotificationSort = NotificationSort.sequenceDesc,
  ): PageResponse<Notification> | CommonErrors;

  /**
   * Read the caller's read mark and how many notifications the caller may read are newer. One
   * mark per person (a browser session and the token of their `minosctl login` share it) and per
   * token of the kind api; it goes with its person or token.
   */
  @operationId("getNotificationReadMark")
  @get
  @route("/read-mark")
  getReadMark(): ETagged<200, NotificationReadMark> | CommonErrors;

  /**
   * Set the caller's read mark. A client sends the sequence number of the newest notification it
   * showed. The mark only moves forward: to the newest notification the caller may read whose
   * number is not above the one sent, and not at all when it is there or beyond, so the same
   * request sent twice changes nothing and is answered the same. If-Match carries the etag of the
   * last read, or "*"; a stale tag gets 412 unless the mark already is where the request would
   * move it, or beyond.
   */
  @operationId("replaceNotificationReadMark")
  @put
  @route("/read-mark")
  replaceReadMark(...IfMatchHeader, @bodyRoot mark: NotificationReadMarkReplace):
    | ETagged<200, NotificationReadMark>
    | CommonErrors
    | ProblemResponse<412>;
}
