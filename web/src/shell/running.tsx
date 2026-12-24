// What runs anywhere in the fleet, in the top bar: applies of a configuration
// and upgrades, an upgrade that waits on a pause too (it goes on only when a
// person says so). One names itself and its cluster and opens; several open a
// list. Read from the fleet's two lists of requests (only the clusters the
// reader may see) and read again on the stream's events, never polled.

import { useQuery } from "@tanstack/react-query";
import { useRef } from "react";
import { Link } from "react-router";

import { getGetClusterQueryOptions, getListFleetApplyRequestsQueryOptions, getListFleetUpgradeRequestsQueryOptions } from "../api/gen/minosd";
import type { ListFleetApplyRequestsParams, ListFleetUpgradeRequestsParams } from "../api/gen/minosd.schemas";
import { Icon } from "./icons";

/** What the top bar reads: requests the agent took (a pending one runs nothing yet), newest first. */
export const RUNNING: ListFleetApplyRequestsParams = { state: ["sent", "running"], pageSize: 20 };
/** The same of upgrades, with those paused. */
export const UPGRADING: ListFleetUpgradeRequestsParams = { state: ["sent", "running", "paused"], pageSize: 20 };

/** One request, whatever it is of. */
interface Op {
  id: string;
  clusterId: string;
  to: string;
  /** In the button, which has little room, and in the list. */
  short: string;
  what: string;
  state: string;
  at: string;
}

/** " on prod-us-gw", once the cluster's name is read; nothing before, so that nothing grows. */
function useOn(o: Op | undefined): string | undefined {
  const c = useQuery({ ...getGetClusterQueryOptions(o?.clusterId ?? ""), enabled: Boolean(o) });
  return o && c.data ? ` on ${c.data.name}` : undefined;
}

/** The states of an operation that is not over. */
const stateWord: Record<string, string> = { pending: "Starting", sent: "Starting", running: "In progress", paused: "Paused" };

function Row({ o, onPick }: { o: Op; onPick(): void }) {
  const on = useOn(o);
  return (
    <Link to={o.to} onClick={onPick}>
      <span>
        {o.what}
        {on}
      </span>
      <span className="dim">{stateWord[o.state] ?? o.state}</span>
    </Link>
  );
}

export function Running() {
  const applies = useQuery({ ...getListFleetApplyRequestsQueryOptions(RUNNING), retry: false });
  const upgrades = useQuery({ ...getListFleetUpgradeRequestsQueryOptions(UPGRADING), retry: false });
  const pop = useRef<HTMLDivElement>(null);
  const items: Op[] = [
    ...(applies.data?.items ?? []).map((r) => ({ id: r.id, clusterId: r.clusterId, to: `/clusters/${r.clusterId}/intent/requests/${r.id}`, short: `Applying version ${r.intentVersion}`, what: `Applying version ${r.intentVersion}`, state: r.state, at: r.createdAt })),
    ...(upgrades.data?.items ?? []).map((r) => {
      const what = `Upgrading ${r.kind === "kubernetes" ? "Kubernetes" : "Talos"} to ${r.toVersion}`;
      return { id: r.id, clusterId: r.clusterId, to: `/clusters/${r.clusterId}/upgrades/${r.id}`, short: what, what, state: r.state, at: r.createdAt };
    }),
  ].sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
  const first = items.length === 1 ? items[0] : undefined;
  const on = useOn(first);
  if (items.length === 0) {
    return null;
  }
  const more = applies.data?.nextCursor || upgrades.data?.nextCursor ? "+" : "";
  const paused = items.filter((o) => o.state === "paused").length;
  const runs = items.length - paused;
  const words = [runs ? `${runs}${more} running` : "", paused ? `${paused}${runs ? "" : more} paused` : ""].filter(Boolean).join(", ");
  if (first) {
    // Drawn once the name is read: the button appears whole and does not grow.
    return on ? (
      <Link className="tbtn ops" to={first.to} title={`${first.what}${on} · ${stateWord[first.state] ?? first.state}`}>
        <Icon name="activity" />
        {words} <span className="sep">·</span>{" "}
        <span className="on">
          {first.short}
          {on}
        </span>
      </Link>
    ) : null;
  }
  return (
    <>
      <button type="button" className="tbtn ops" popoverTarget="ops-menu" title="Current operations">
        <Icon name="activity" />
        {words}
      </button>
      <div id="ops-menu" className="menu ops-menu" popover="auto" ref={pop}>
        {items.map((o) => (
          <Row key={o.id} o={o} onPick={() => pop.current?.hidePopover?.()} />
        ))}
      </div>
    </>
  );
}
