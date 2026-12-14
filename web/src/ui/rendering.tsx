// The result on one machine of an intent of the whole form: the hub renders
// the machine's configuration from the saved text and the layers that reach
// it, and each field says which part set it. A value the machine keeps is
// marked, never shown (the hub has none). Layers by node labels are named,
// not rendered: the hub does not hold the labels.

import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";

import { ApiError } from "../api/fetcher";
import { getListMachinesQueryOptions, getRenderClusterIntentQueryOptions } from "../api/gen/minosd";
import type { ClusterIntent, IntentLayer, IntentRenderedField } from "../api/gen/minosd.schemas";
import type { FetchPage } from "../api/paged";
import { plural } from "../lib/format";
import { targetWords } from "../lib/layers";
import { VirtualTable, type Column } from "../table/VirtualTable";

/** Fields the table takes at a time; the rendering is read whole. */
const PAGE = 200;

/** Whether an intent is of the whole form. */
export function isWhole(i: ClusterIntent | undefined): boolean {
  return i?.form === "whole";
}

/** The lines of a text (counted from 1) that hold a value the machine keeps. */
export function keptLines(text: string): Set<number> {
  const out = new Set<number>();
  text.split("\n").forEach((l, i) => {
    if (/(^|[\s:-])!kept\s*$/.test(l)) {
      out.add(i + 1);
    }
  });
  return out;
}

type Row = IntentRenderedField & { n: number };

export function Rendering({ clusterId, intent, layers }: { clusterId: string; intent: ClusterIntent; layers: IntentLayer[] }) {
  const machines = useQuery(getListMachinesQueryOptions({ clusterId: [clusterId], pageSize: 200 }));
  const list = useMemo(() => [...(machines.data?.items ?? [])].sort((a, b) => a.hostname.localeCompare(b.hostname)), [machines.data]);
  const [picked, setPicked] = useState("");
  const machineId = picked || list[0]?.id || "";
  const r = useQuery({ ...getRenderClusterIntentQueryOptions(clusterId, machineId), enabled: machineId !== "" });
  const byId = useMemo(() => new Map(layers.map((l) => [l.id, l])), [layers]);
  const host = useMemo(() => new Map(list.map((m) => [m.id, m.hostname])), [list]);
  const nameOf = (id: string) => host.get(id) || id;
  const from = (f: IntentRenderedField) => {
    if (!f.layerId) {
      return "Base";
    }
    const l = byId.get(f.layerId);
    return l ? targetWords(l.target, nameOf) : "A layer";
  };
  const rows: Row[] = useMemo(() => (r.data?.fields ?? []).map((f, n) => ({ ...f, n })), [r.data]);
  const fetchPage: FetchPage<Row> = async (cursor) => {
    const at = cursor ? Number(cursor) : 0;
    const next = at + PAGE;
    return { items: rows.slice(at, next), ...(next < rows.length ? { nextCursor: String(next) } : {}) };
  };
  const columns: Column<Row>[] = [
    { id: "path", header: "Field", min: "180px", className: "mono", cell: (f) => (f.document === "v1alpha1" ? f.path : `${f.document} · ${f.path}`) },
    { id: "from", header: "Set by", width: "34%", cell: (f) => (f.kept ? <span className="tag">kept on the machine</span> : from(f)) },
  ];
  const failed = r.error instanceof ApiError ? r.error : null;
  return (
    <section className="panel" aria-labelledby="rd-h">
      <div className="ph">
        <h2 id="rd-h">Result on</h2>
        <select aria-label="Machine" value={machineId} onChange={(e) => setPicked(e.target.value)} disabled={list.length === 0}>
          {list.map((m) => (
            <option key={m.id} value={m.id}>
              {m.hostname || m.id}
            </option>
          ))}
        </select>
        <span className="dim">version {intent.version}</span>
      </div>
      {machineId === "" ? (
        <p className="body dim">{machines.isPending ? "Loading…" : "The cluster has no machine."}</p>
      ) : failed ? (
        <p className="body">{failed.status === 409 ? "A layer that reaches this machine puts a value over one the machine keeps: change that layer." : `The hub answered ${failed.status}.`}</p>
      ) : r.isError ? (
        <p className="body">The hub did not answer.</p>
      ) : (
        <>
          <VirtualTable<Row>
            label={`Fields on ${nameOf(machineId)}`}
            queryKey={["rendering", clusterId, machineId, intent.version, rows.length]}
            fetchPage={fetchPage}
            enabled={r.isSuccess}
            disabledText="Loading…"
            columns={columns}
            rowKey={(f) => String(f.n)}
            sort="order"
            onSort={() => undefined}
            height="min(60vh, 520px)"
            empty="Nothing reaches this machine."
            widthsKey="intent.rendering"
          />
          <p className="body dim">
            The saved version; a draft is rendered once saved.
            {r.data && r.data.labelLayerIds.length > 0 && ` ${plural(r.data.labelLayerIds.length, "layer")} by node labels not shown: the cluster decides where they reach.`}
          </p>
        </>
      )}
    </section>
  );
}
