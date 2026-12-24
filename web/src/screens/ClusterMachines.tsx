// The machines of a cluster (ADR 0088): a card with the filter
// and its quick filters, the table sorted, filtered and paged by the server,
// and the rows of machines that are not ready tinted. Each row has the
// menu (src/ui/machineMenu.tsx). With an intent, a column says how each
// machine stands against it, read for the rows loaded only (ADR 0212).

import { useQueries } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";

import { getListClusterMachinesQueryKey, getListIntentReportsQueryOptions, listClusterMachines } from "../api/gen/minosd";
import type { Cluster, IntentReport, Machine, MachineSort } from "../api/gen/minosd.schemas";
import type { Column } from "../table/VirtualTable";
import { Status } from "../ui/bits";
import { useIntent } from "../ui/intent";
import { cannotCompare, whyNot } from "../lib/cannotCompare";
import { offOf, states, worstOf } from "../lib/intent";
import { parseMachineFilter, type MachineFilter } from "../lib/filters";
import { useNow } from "../lib/useNow";
import { VirtualTable } from "../table/VirtualTable";
import { ClusterFrame } from "../ui/ClusterFrame";
import { NOT_OBSERVED } from "../ui/observed";
import { PageHead, reported } from "../ui/head";
import { StateBadge } from "../ui/page";
import { FilterBar, NoMatch, useUrlFilter } from "../ui/filter";
import { machineChips, machineColumns, machineSorts } from "../ui/machines";
import { lastKnown, machineTone, viewState } from "../lib/tone";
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
  const state = viewState(c.attachment);
  const [ids, setIds] = useState("");
  const onRows = useCallback((rows: Machine[]) => setIds(rows.map((m) => m.id).join(" ")), []);
  const { known, declared, byId } = useConfigReports(c.id, ids);
  const columns = useMemo(() => {
    const all = machineColumns(now, (_m, cell) => cell(state));
    if (!declared) {
      return all;
    }
    // After Kubelet: what runs, then what was declared.
    const at = all.findIndex((col) => col.id === "kubelet") + 1;
    return [...all.slice(0, at), configColumn, ...all.slice(at)];
  }, [now, state, declared]);
  // A machine that is not ready is tinted while what it says is current.
  const live = state === "connected";
  const o = c.observed?.machines;
  const down = o ? o.total - o.ready : 0;
  return (
    <Reports.Provider value={byId}>
    <section className="panel cl-ms" aria-label="Machines">
      <PageHead
        badge={o && <StateBadge tone={down ? "crit" : "ok"} word={down ? `${count(down)} not ready` : "All ready"} known={lastKnown(state, c.attachment.lastSeenAt, now)} />}
        facts={o && `${count(o.total)} · ${plural(o.controlPlane, "control plane")}, ${plural(o.worker, "worker")} · ${reported(c, now)}`}
      />
      <FilterBar label="Filter machines" placeholder="address, role:worker, ready:no, stage:upgrading" filter={filter} error={typed.error ?? parsed.error} chips={machineChips} loaded={loaded} />
      {/* The columns are known once the intent is: until then the table's place is kept, so that no column comes in under the rows. */}
      {!known ? (
        <div style={{ height: "calc(100vh - 400px)" }} aria-busy="true" />
      ) : (
      <VirtualTable
        label={`Machines of ${c.name}`}
        queryKey={getListClusterMachinesQueryKey(c.id, params)}
        fetchPage={fetchPage}
        enabled={!(typed.error ?? parsed.error)}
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
        empty={filter.q ? <NoMatch things="machines" filter={filter} /> : c.observed ? "The agent reported no machine." : NOT_OBSERVED}
        onLoaded={onLoaded}
        onRows={onRows}
      />
      )}
    </section>
    </Reports.Provider>
  );
}

/** A request names at most this many machines: the API pages its answer at 100. */
const CHUNK = 100;

/** The reports read for the column, by machine id. */
const Reports = createContext(new Map<string, IntentReport>());

/** The column "Configuration", shown when the cluster has an intent. */
const configColumn: Column<Machine> = { id: "config", header: "Configuration", width: "168px", cell: (m) => <ConfigCell id={m.id} /> };

/**
 * Whether the cluster has an intent and, when it has, each loaded
 * machine's report, asked by machine id a hundred at a time, so that a
 * list of a thousand machines reads only what the viewer has scrolled to.
 */
function useConfigReports(clusterId: string, ids: string): { known: boolean; declared: boolean; byId: Map<string, IntentReport> } {
  const state = useIntent(clusterId).state;
  const declared = state === "declared";
  const all = ids ? ids.split(" ") : [];
  const chunks: string[][] = [];
  for (let i = 0; declared && i < all.length; i += CHUNK) {
    chunks.push(all.slice(i, i + CHUNK));
  }
  const reports = useQueries({
    queries: chunks.map((machineId) => getListIntentReportsQueryOptions(clusterId, { machineId, pageSize: CHUNK })),
  });
  const byId = new Map<string, IntentReport>();
  for (const q of reports) {
    for (const r of q.data?.items ?? []) {
      byId.set(r.machineId, r);
    }
  }
  return { known: state !== "loading", declared, byId };
}

/** One machine against the intent: its version when every path matches, its worst state and how many paths are in it otherwise. */
function ConfigCell({ id }: { id: string }): ReactNode {
  const r = useContext(Reports).get(id);
  const now = useNow();
  if (!r) {
    return <span className="dim">…</span>;
  }
  if (cannotCompare(r, now)) {
    return (
      <span title={whyNot(r.notCompared?.reason ?? "").what}>
        <Status tone="warn" word="Unknown · needs attention" />
      </span>
    );
  }
  if (r.comparison === "none") {
    return <span className="dim">Unknown · not compared yet</span>;
  }
  if (r.comparison === "outdated") {
    return <span className="dim">Unknown · compared with version {r.intentVersion}</span>;
  }
  const w = worstOf(r);
  if (w === "notCompared") {
    return <span className="dim">{r.comparison}</span>;
  }
  if (w === "matches") {
    return <Status tone="ok" word="In sync" />;
  }
  const s = states.find((x) => x.state === w);
  if (w === "invalid") {
    return <Status tone={s?.tone ?? "warn"} word={`Invalid: ${plural(r.paths.filter((p) => p.state === w).length, "field")}`} />;
  }
  return <Status tone={s?.tone ?? "warn"} word={`Out of sync · ${plural(offOf(r).n, "field")}`} />;
}
