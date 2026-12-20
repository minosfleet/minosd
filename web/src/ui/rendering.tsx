// The result on one machine of an intent of the whole or the settings form:
// the hub renders the machine's configuration from the saved text and the
// layers that reach it, shown as YAML with, at the end of each field's line,
// the part that set it. A value the machine keeps is a badge, never shown
// (the hub has none). Layers by node labels are named, not rendered: the hub
// does not hold the labels.
//
// For the settings form there are two views: only what the settings set,
// merged (the hub alone), and everything the machine gets, Talos's defaults
// included, which only the cluster can make: the agent renders it in a
// config import, and the hub answers it from the newest ready one.

import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Link } from "react-router";

import { ApiError } from "../api/fetcher";
import { getListConfigImportsQueryOptions, getListMachinesQueryOptions, getRenderClusterIntentQueryOptions } from "../api/gen/minosd";
import type { ClusterIntent, IntentLayer, IntentRenderedField } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { targetWords } from "../lib/layers";
import { CodeLines } from "./code";

/** Whether an intent is of the whole form. */
export function isWhole(i: ClusterIntent | undefined): boolean {
  return i?.form === "whole";
}

/** Whether the hub renders a machine of the intent: the whole and the settings form. */
export function isRendered(i: ClusterIntent | undefined): boolean {
  return i?.form === "whole" || i?.form === "settings";
}

export function Rendering({ clusterId, intent, layers }: { clusterId: string; intent: ClusterIntent; layers: IntentLayer[] }) {
  const machines = useQuery(getListMachinesQueryOptions({ clusterId: [clusterId], pageSize: 200 }));
  const list = useMemo(() => [...(machines.data?.items ?? [])].sort((a, b) => a.hostname.localeCompare(b.hostname)), [machines.data]);
  const [picked, setPicked] = useState("");
  const machineId = picked || list[0]?.id || "";
  const settings = intent.form === "settings";
  const [everything, setEverything] = useState(false);
  const all = settings && everything;
  // The newest import: its read rendered each machine, if the cluster could.
  const imports = useQuery({ ...getListConfigImportsQueryOptions(clusterId, { sort: "-createdAt" }), enabled: all });
  const newest = imports.data?.items[0];
  const ready = newest?.state === "ready" ? newest.id : "";
  const r = useQuery({
    ...getRenderClusterIntentQueryOptions(clusterId, machineId, all ? { configImport: ready } : undefined),
    enabled: machineId !== "" && (!all || ready !== ""),
  });
  const byId = useMemo(() => new Map(layers.map((l) => [l.id, l])), [layers]);
  const host = useMemo(() => new Map(list.map((m) => [m.id, m.hostname])), [list]);
  const nameOf = (id: string) => host.get(id) || id;
  const from = (f: IntentRenderedField) => {
    if (f.talosDefault) {
      return "Talos default";
    }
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
        {settings && (
          <span role="group" aria-label="What to show">
            <button type="button" className="chip" aria-pressed={!everything} onClick={() => setEverything(false)}>
              Only what you set
            </button>
            <button type="button" className="chip" aria-pressed={everything} onClick={() => setEverything(true)}>
              Everything
            </button>
          </span>
        )}
      </div>
      {all && !imports.isPending && ready === "" ? (
        <p className="body">
          {imports.isError
            ? "The hub did not answer."
            : newest && newest.state !== "failed" && newest.state !== "expired"
              ? "The cluster is reading its machines. "
              : "Everything a machine gets, Talos's defaults included, is made in the cluster: import its configuration to see it. "}
          <Link to={`/clusters/${clusterId}/intent/config-import`}>Import from the cluster…</Link>
        </p>
      ) : machineId === "" ? (
        <p className="body dim">{machines.isPending ? "Loading…" : "The cluster has no machine."}</p>
      ) : failed ? (
        <p className="body">
          {failed.status !== 409
            ? `The hub answered ${failed.status}.`
            : settings
              ? `${said(failed.problem?.detail)} `
              : "A layer that reaches this machine puts a value over one the machine keeps: change that layer."}
          {settings && failed.status === 409 && all && <Link to={`/clusters/${clusterId}/intent/config-import`}>Import from the cluster…</Link>}
        </p>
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
            {all
              ? "Each field's line says which part set it, or that it is Talos's default; \"kept\" is the machine's own. Read from the cluster by the newest import; secrets stay there."
              : "Each field's line says which part set it; \"kept\" is the machine's own."}{" "}
            The saved version; a draft is rendered once saved.
            {r.data && r.data.labelLayerIds.length > 0 && ` ${plural(r.data.labelLayerIds.length, "layer")} by node labels not shown: the cluster decides where they reach.`}
          </p>
        </>
      )}
    </section>
  );
}

/** The hub's detail as a sentence: capitalised and ended. */
function said(detail: string | undefined): string {
  const d = (detail ?? "").trim();
  if (d === "") {
    return "The hub cannot render this machine.";
  }
  return d.charAt(0).toUpperCase() + d.slice(1) + (/[.!?]$/.test(d) ? "" : ".");
}
