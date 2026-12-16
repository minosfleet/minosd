// The result on one machine of an intent of the whole form: the hub renders
// the machine's configuration from the saved text and the layers that reach
// it, shown as YAML with, at the end of each field's line, the part that set
// it. A value the machine keeps is a badge, never shown (the hub has none).
// Layers by node labels are named, not rendered: the hub does not hold the
// labels.

import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";

import { ApiError } from "../api/fetcher";
import { getListMachinesQueryOptions, getRenderClusterIntentQueryOptions } from "../api/gen/minosd";
import type { ClusterIntent, IntentLayer, IntentRenderedField } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { targetWords } from "../lib/layers";
import { CodeLines } from "./code";

/** Whether an intent is of the whole form. */
export function isWhole(i: ClusterIntent | undefined): boolean {
  return i?.form === "whole";
}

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
      return "Common";
    }
    const l = byId.get(f.layerId);
    return l ? targetWords(l.target, nameOf) : "A part";
  };
  // The field whose key is on each line.
  const byLine = useMemo(() => new Map((r.data?.fields ?? []).flatMap((f) => (f.line ? [[f.line, f] as const] : []))), [r.data]);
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
          {!r.data ? (
            <p className="body dim">Loading…</p>
          ) : r.data.text.trim() === "" ? (
            <p className="body dim">Nothing reaches this machine.</p>
          ) : (
            <CodeLines
              text={r.data.text}
              label={`Result on ${nameOf(machineId)}`}
              kept
              className="rd"
              note={(n) => {
                const f = byLine.get(n);
                return f ? (f.kept ? "kept" : from(f)) : null;
              }}
            />
          )}
          <p className="body dim">
            Each field&apos;s line says which part set it; &quot;kept&quot; is the machine&apos;s own. The saved version; a draft is rendered once saved.
            {r.data && r.data.labelLayerIds.length > 0 && ` ${plural(r.data.labelLayerIds.length, "layer")} by node labels not shown: the cluster decides where they reach.`}
          </p>
        </>
      )}
    </section>
  );
}
