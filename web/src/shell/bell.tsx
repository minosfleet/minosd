// The list of the bell in the top bar: the newest notifications of the
// clusters the caller may read, each linking to its cluster or its apply
// request, and "Mark all read", which moves the caller's read mark to the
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
import type { Notification } from "../api/gen/minosd.schemas";
import { ago } from "../lib/format";
import { useNow } from "../lib/useNow";

const SHOWN = 20;

const outcomes: Record<string, string> = {
  succeeded: "Apply succeeded",
  failed: "Apply failed",
  refused: "Apply refused",
  stopped: "Apply stopped",
  canceled: "Apply canceled",
};

/** What happened, in a few words; a kind or an outcome a later hub adds is shown as it is. */
export function noteWords(n: Notification): string {
  switch (n.kind) {
    case "applyEnded":
      return outcomes[n.outcome ?? ""] ?? `Apply ${n.outcome ?? "ended"}`;
    case "disconnected":
      return "Disconnected";
    case "reconnected":
      return "Reporting again";
    case "goodbye":
      return "Agent said goodbye";
    case "upgradeHeld":
      return "Upgrade paused: a disruption budget holds pods";
    case "controlPlaneJoined":
      return "Control plane joined";
    case "controlPlaneLeft":
      return "Control plane left";
    case "joinedOnOlderTalos":
      return "Machine joined on an older Talos";
    case "wentBack":
      return "Went back from the last upgrade";
    case "upgradeWaits":
      return "Description asks for an upgrade; it waits for you";
  }
  return n.kind;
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
  names,
  readThrough,
  now,
  failed,
  busy,
  onMarkAll,
  onPick,
}: {
  items?: Notification[];
  names: Map<string, string>;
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
          Mark all read
        </button>
      </div>
      {items?.map((n) => {
        const fresh = readThrough !== undefined && n.sequence > readThrough;
        return (
          <Link key={n.id} to={noteHref(n)} onClick={onPick} className={fresh ? "note unread" : "note"} data-row>
            <span className="dot" aria-hidden="true" />
            <span className="what">
              <b>{names.get(n.clusterId) ?? n.clusterId}</b> {noteWords(n)}
              {fresh && <span className="vh">, unread</span>}
            </span>
            <small>{ago(n.at, now)}</small>
          </Link>
        );
      })}
      {items && items.length === 0 && <p className="dim">Nothing yet.</p>}
      {failed && <p className="dim">The hub did not answer.</p>}
    </>
  );
}

export default function BellList({ onPick }: { onPick(): void }) {
  const qc = useQueryClient();
  const now = useNow(30_000);
  const list = useQuery(getListNotificationsQueryOptions({ pageSize: SHOWN }));
  const mark = useQuery(getGetNotificationReadMarkQueryOptions());
  const clusters = useQuery({ ...getListClustersQueryOptions({ pageSize: 200, sort: "name" }), staleTime: 30_000 });
  const names = new Map((clusters.data?.items ?? []).map((c) => [c.id, c.name]));
  const newest = list.data?.items[0]?.sequence;
  const markAll = useMutation({
    // The mark only moves forward on the hub, so "*" cannot take it back.
    mutationFn: (through: number) => replaceNotificationReadMark({ readThrough: through }, { headers: { "If-Match": "*" } }),
    onSuccess: (m) => qc.setQueryData(getGetNotificationReadMarkQueryKey(), m),
  });
  return (
    <BellItems
      items={list.data?.items}
      names={names}
      readThrough={mark.data?.readThrough}
      now={now}
      failed={list.isError || markAll.isError}
      busy={markAll.isPending}
      onMarkAll={() => newest !== undefined && markAll.mutate(newest)}
      onPick={onPick}
    />
  );
}
