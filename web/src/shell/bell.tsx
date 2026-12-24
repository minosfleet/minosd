// The list of the bell in the top bar: the newest notifications of the
// clusters the caller may read, each on two lines, what happened and where,
// linking to its cluster or its apply
// request, and "Mark all as read", which moves the caller's read mark to the
// newest one shown. A notification names its cluster by id; the name is
// read from the list of clusters. Loaded when the bell first opens.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router";

import {
  getGetNotificationReadMarkQueryKey,
  getGetNotificationReadMarkQueryOptions,
  getListClustersQueryOptions,
  getListNotificationsQueryOptions,
  replaceNotificationReadMark,
} from "../api/gen/minosd";
import type { Cluster, Notification } from "../api/gen/minosd.schemas";
import { ago } from "../lib/format";
import { fromWhere, upgradeName } from "../lib/sync";
import { useNow } from "../lib/useNow";

const SHOWN = 20;

const outcomes: Record<string, string> = {
  succeeded: "Apply completed",
  failed: "Apply failed",
  refused: "Apply not started",
  stopped: "Apply status unknown",
  canceled: "Apply canceled",
};

/** What happened, in a few words; a kind or an outcome a later hub adds is shown as it is. */
export function noteWords(n: Notification): string {
  switch (n.kind) {
    case "applyEnded":
      return outcomes[n.outcome ?? ""] ?? `Apply ${n.outcome ?? "finished"}`;
    case "disconnected":
      return "Agent disconnected";
    case "reconnected":
      return "Agent reconnected";
    case "goodbye":
      return "Detached";
    case "upgradeHeld":
      return "Upgrade paused";
    case "controlPlaneJoined":
      return "Control plane machine joined";
    case "controlPlaneLeft":
      return "Control plane machine left";
    case "joinedOnOlderTalos":
      return "Machine joined with older Talos";
    case "wentBack":
      return "Version downgraded outside minosd";
    case "upgradeWaits":
      return n.upgradeKind ? `${upgradeName(n.upgradeKind)} upgrade requested` : "Upgrade requested";
    case "outOfSync":
      return "Out of sync";
    case "versionWaits":
      return "New version from Git";
  }
  return n.kind;
}

/** What the second line says after the cluster's name; "" for nothing more. */
export function noteDetail(n: Notification, c: Pick<Cluster, "leadBy"> | undefined): string {
  switch (n.kind) {
    case "upgradeHeld":
      return "pod disruption budget";
    case "upgradeWaits":
      return n.fromVersion && n.toVersion ? `${n.fromVersion} → ${n.toVersion}${fromWhere(c)}` : "";
    case "outOfSync":
      return "changed outside minosd";
    case "versionWaits":
      return n.intentVersion ? `version ${n.intentVersion} is ready to apply` : "ready to apply";
  }
  return "";
}

/** Where a notification leads: its apply or upgrade request, or its cluster. */
export function noteHref(n: Notification): string {
  const base = `/clusters/${encodeURIComponent(n.clusterId)}`;
  if (n.kind === "applyEnded" && n.applyRequestId) {
    return `${base}/intent/requests/${encodeURIComponent(n.applyRequestId)}`;
  }
  if (n.kind === "wentBack") {
    return base;
  }
  if (n.kind === "upgradeWaits") {
    return `${base}/upgrades`;
  }
  if (n.kind === "outOfSync" || n.kind === "versionWaits") {
    return `${base}/intent`;
  }
  if (n.kind === "upgradeHeld" && n.upgradeRequestId) {
    return `${base}/upgrades/${encodeURIComponent(n.upgradeRequestId)}`;
  }
  if (n.kind === "controlPlaneJoined" || n.kind === "controlPlaneLeft" || n.kind === "joinedOnOlderTalos") {
    return `${base}/history`;
  }
  return n.kind === "disconnected" || n.kind === "reconnected" || n.kind === "goodbye" ? `${base}/attachment` : base;
}

export function BellItems({
  items,
  clusters,
  readThrough,
  now,
  failed,
  busy,
  onMarkAll,
  onPick,
}: {
  items?: Notification[];
  clusters: Map<string, Pick<Cluster, "name" | "leadBy">>;
  readThrough?: number;
  now: number;
  failed: boolean;
  busy: boolean;
  onMarkAll(): void;
  onPick(): void;
}) {
  const unread = items && readThrough !== undefined ? items.some((n) => n.sequence > readThrough) : false;
  return (
    <>
      <div className="bell-head">
        <b>Notifications</b>
        <button type="button" className="lnk" onClick={onMarkAll} disabled={!unread || busy}>
          Mark all as read
        </button>
      </div>
      {items?.map((n) => {
        const detail = noteDetail(n, clusters.get(n.clusterId));
        const fresh = readThrough !== undefined && n.sequence > readThrough;
        return (
          <Link key={n.id} to={noteHref(n)} onClick={onPick} className={fresh ? "note unread" : "note"} data-row>
            <span className="dot" aria-hidden="true" />
            <span className="what">
              {noteWords(n)}
              {fresh && <span className="vh">, unread</span>}
              <small>
                <b>{clusters.get(n.clusterId)?.name ?? n.clusterId}</b>
                {detail && ` · ${detail}`}
              </small>
            </span>
            <small>{ago(n.at, now)}</small>
          </Link>
        );
      })}
      {items && items.length === 0 && <p className="dim">No notifications</p>}
      {failed && <p className="dim">Couldn't load notifications</p>}
    </>
  );
}

export default function BellList({ onPick }: { onPick(): void }) {
  const qc = useQueryClient();
  const now = useNow(30_000);
  const list = useQuery(getListNotificationsQueryOptions({ pageSize: SHOWN }));
  const mark = useQuery(getGetNotificationReadMarkQueryOptions());
  const clusters = useQuery({ ...getListClustersQueryOptions({ pageSize: 200, sort: "name" }), staleTime: 30_000 });
  const byId = new Map((clusters.data?.items ?? []).map((c) => [c.id, c]));
  const newest = list.data?.items[0]?.sequence;
  const markAll = useMutation({
    // The mark only moves forward on the hub, so "*" cannot take it back.
    mutationFn: (through: number) => replaceNotificationReadMark({ readThrough: through }, { headers: { "If-Match": "*" } }),
    onSuccess: (m) => qc.setQueryData(getGetNotificationReadMarkQueryKey(), m),
  });
  return (
    <BellItems
      items={list.data?.items}
      clusters={byId}
      readThrough={mark.data?.readThrough}
      now={now}
      failed={list.isError || markAll.isError}
      busy={markAll.isPending}
      onMarkAll={() => newest !== undefined && markAll.mutate(newest)}
      onPick={onPick}
    />
  );
}
