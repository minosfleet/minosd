// The machines of a cluster (ADR 0088, reference 05): a card with the filter
// and its quick filters, the table sorted, filtered and paged by the server,
// and the rows of machines that are not ready tinted. The reference's menu
// per row is left off while this screen is at its size limit: a row opens
// its machine, where the same actions are.

import { useCallback, useMemo, useState } from "react";
import { useSearchParams } from "react-router";

import { getListClusterMachinesQueryKey, listClusterMachines } from "../api/gen/minosd";
import type { Cluster, MachineSort } from "../api/gen/minosd.schemas";
import { parseMachineFilter, type MachineFilter } from "../lib/filters";
import { useNow } from "../lib/useNow";
import { VirtualTable } from "../table/VirtualTable";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead, reported } from "../ui/head";
import { StateBadge } from "../ui/page";
import { FilterBar, NoMatch, useUrlFilter } from "../ui/filter";
import { machineChips, machineColumns, machineSorts } from "../ui/machines";
import { lastKnown, machineTone } from "../lib/tone";
import { count, plural } from "../lib/format";
import "../styles/cluster.css";

export default function ClusterMachines() {
  return <ClusterFrame>{(c) => <Machines c={c} />}</ClusterFrame>;
}

function Machines({ c }: { c: Cluster }) {
  const [search, setSearch] = useSearchParams();
  const filter = useUrlFilter();
  const now = useNow();
  const sortParam = search.get("sort") ?? "hostname";
  const sort = (machineSorts.includes(sortParam) ? sortParam : "hostname") as MachineSort;
  const parsed = parseMachineFilter(filter.q);
  const typed = parseMachineFilter(filter.text);
  const filterKey = JSON.stringify(parsed.params ?? {});
  const params = useMemo(() => ({ ...(JSON.parse(filterKey) as MachineFilter), sort }), [filterKey, sort]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listClusterMachines(c.id, { ...params, pageSize: 100, ...(cursor ? { cursor } : {}) }, { signal }),
    [c.id, params],
  );
  const [loaded, setLoaded] = useState<{ n: number; more: boolean } | null>(null);
  const onLoaded = useCallback((n: number, more: boolean) => setLoaded({ n, more }), []);
  const state = c.attachment.state;
  const columns = useMemo(() => machineColumns(now, (_m, cell) => cell(state)), [now, state]);
  // A machine that is not ready is tinted while what it says is current.
  const live = state === "connected";
  const o = c.observed?.machines;
  const down = o ? o.total - o.ready : 0;
  return (
    <section className="panel cl-ms" aria-label="Machines">
      <PageHead
        badge={o && <StateBadge tone={down ? "crit" : "ok"} word={down ? `${count(down)} not ready` : "all ready"} known={lastKnown(state, c.attachment.lastSeenAt, now)} />}
        facts={o && `${count(o.total)} · ${plural(o.controlPlane, "control plane")}, ${plural(o.worker, "worker")} · ${reported(c, now)}`}
      />
      <FilterBar label="Filter machines" placeholder="address, role:worker, ready:no, stage:upgrading" filter={filter} error={typed.error ?? parsed.error} chips={machineChips} loaded={loaded} />
      <VirtualTable
        label={`Machines of ${c.name}`}
        queryKey={getListClusterMachinesQueryKey(c.id, params)}
        fetchPage={fetchPage}
        enabled={!parsed.error}
        columns={columns}
        rowKey={(m) => m.id}
        rowHref={(m) => `/machines/${m.id}`}
        rowClass={live ? (m) => ({ crit: "bad", warn: "att" })[machineTone(m) as string] : undefined}
        sort={sort}
        onSort={(s) =>
          setSearch((cur) => {
            const n = new URLSearchParams(cur);
            if (s === "hostname") {
              n.delete("sort");
            } else {
              n.set("sort", s);
            }
            return n;
          })
        }
        height="calc(100vh - 400px)"
        empty={filter.q ? <NoMatch things="machines" filter={filter} /> : c.observed ? "The agent reported no machine." : "Nothing is observed until the agent reports."}
        onLoaded={onLoaded}
      />
    </section>
  );
}
