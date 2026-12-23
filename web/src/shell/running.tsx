// The applies that run anywhere in the fleet, in the top bar: one names its
// version and cluster and opens it; several open a list. Read from the
// fleet's list of apply requests (only the clusters the reader may see) and
// read again on the stream's applyRequest events, never polled.

import { useQuery } from "@tanstack/react-query";
import { useRef } from "react";
import { Link } from "react-router";

import { getGetClusterQueryOptions, getListFleetApplyRequestsQueryOptions } from "../api/gen/minosd";
import type { ApplyRequest, ListFleetApplyRequestsParams } from "../api/gen/minosd.schemas";
import { Icon } from "./icons";

/** What the top bar reads: requests the agent took (a pending one runs nothing yet), newest first. */
export const RUNNING: ListFleetApplyRequestsParams = { state: ["sent", "running"], pageSize: 20 };

const path = (r: ApplyRequest) => `/clusters/${r.clusterId}/intent/requests/${r.id}`;

/** "v8 on prod-us-gw", once the cluster's name is read; nothing before, so that nothing grows. */
function useOn(r: ApplyRequest | undefined): string | undefined {
  const c = useQuery({ ...getGetClusterQueryOptions(r?.clusterId ?? ""), enabled: Boolean(r) });
  return r && c.data ? `v${r.intentVersion} on ${c.data.name}` : undefined;
}

function Row({ r, onPick }: { r: ApplyRequest; onPick(): void }) {
  const on = useOn(r);
  return (
    <Link to={path(r)} onClick={onPick}>
      <span>{on ?? `v${r.intentVersion}`}</span>
      <span className="dim">{r.state === "sent" ? "taken" : r.state}</span>
    </Link>
  );
}

export function Running() {
  const list = useQuery({ ...getListFleetApplyRequestsQueryOptions(RUNNING), retry: false });
  const pop = useRef<HTMLDivElement>(null);
  const items = list.data?.items ?? [];
  const first = items.length === 1 ? items[0] : undefined;
  const on = useOn(first);
  if (first) {
    // Drawn once the name is read: the button appears whole and does not grow.
    return on ? (
      <Link className="tbtn ops" to={path(first)} title={`The apply that runs: ${on}`}>
        <Icon name="activity" />
        {"1 running "}
        <span className="sep">·</span> <span className="on">{on}</span>
      </Link>
    ) : null;
  }
  if (items.length === 0) {
    return null;
  }
  const n = list.data?.nextCursor ? `${items.length}+` : String(items.length);
  return (
    <>
      <button type="button" className="tbtn ops" popoverTarget="ops-menu" title="The applies that run">
        <Icon name="activity" />
        {n} running
      </button>
      <div id="ops-menu" className="menu ops-menu" popover="auto" ref={pop}>
        {items.map((r) => (
          <Row key={r.id} r={r} onPick={() => pop.current?.hidePopover?.()} />
        ))}
      </div>
    </>
  );
}
