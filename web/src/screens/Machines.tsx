// Every machine of every attached cluster, sorted, filtered and paged by the
// server. A fleet of a thousand machines keeps at most 60 rows in the page.

import { useCallback, useMemo, useState } from "react";
import { useSearchParams } from "react-router";

import { getListMachinesQueryKey, listMachines } from "../api/gen/minosd";
import { MachineSort } from "../api/gen/minosd.schemas";
import { count } from "../lib/format";
import { parseMachineFilter, type MachineFilter } from "../lib/filters";
import { useNow } from "../lib/useNow";
import { VirtualTable } from "../table/VirtualTable";
import { FilterBar, NoMatch, useUrlFilter } from "../ui/filter";
import { machineChips, machineColumns, machineSorts as sorts } from "../ui/machines";
import { ClusterLink, ClusterState, useClusterNames, useClusterStates } from "../ui/names";
import { sentence, useFleetEmpty } from "../ui/observed";
import { PageHeader } from "../ui/page";

const PAGE = 100;

export default function Machines() {
  const [search, setSearch] = useSearchParams();
  const filter = useUrlFilter();
  const sortParam = search.get("sort") ?? "hostname";
  const sort = (sorts.includes(sortParam) ? sortParam : "hostname") as MachineSort;
  const now = useNow();
  const names = useClusterNames();
  const states = useClusterStates();

  const parsed = parseMachineFilter(filter.q);
  const typed = parseMachineFilter(filter.text);
  // What is typed counts at once: rows of the last valid filter are not shown under one that is not.
  const bad = typed.error ?? parsed.error;
  const filterKey = JSON.stringify(parsed.params ?? {});
  const params = useMemo(() => ({ ...(JSON.parse(filterKey) as MachineFilter), sort }), [filterKey, sort]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listMachines({ ...params, pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal }),
    [params],
  );
  const [loaded, setLoaded] = useState<{ n: number; more: boolean } | null>(null);
  const onLoaded = useCallback((n: number, more: boolean) => setLoaded({ n, more }), []);
  const setSort = (s: string) =>
    setSearch((cur) => {
      const n = new URLSearchParams(cur);
      if (s === "hostname") {
        n.delete("sort");
      } else {
        n.set("sort", s);
      }
      return n;
    });
  const columns = useMemo(
    () =>
      machineColumns(
        now,
        (m, cell) => <ClusterState id={m.clusterId} states={states}>{cell}</ClusterState>,
        (m) => <ClusterLink id={m.clusterId} names={names} />,
      ),
    [now, names, states],
  );
  const empty = useFleetEmpty(!filter.q && loaded?.n === 0, "No machines yet");

  return (
    <>
      <PageHeader
        title="Machines"
        facts={bad || !loaded ? "" : `${count(loaded.n)}${loaded.more ? "+" : ""} ${loaded.n === 1 && !loaded.more ? "machine" : "machines"}`}
      />
      <FilterBar
        label="Filter machines"
        placeholder="address, role:worker, ready:no, stage:upgrading, talos:v1.14.5"
        filter={filter}
        error={bad}
        chips={machineChips}
        loaded={loaded}
      />
      <VirtualTable
        label="Machines"
        queryKey={getListMachinesQueryKey(params)}
        fetchPage={fetchPage}
        enabled={!bad}
        columns={columns}
        rowKey={(m) => m.id}
        rowHref={(m) => `/machines/${m.id}`}
        sort={sort}
        onSort={setSort}
        height="calc(100vh - 236px)"
        empty={filter.q ? <NoMatch things="machines" filter={filter} /> : sentence(empty)}
        onLoaded={onLoaded}
      />
    </>
  );
}
