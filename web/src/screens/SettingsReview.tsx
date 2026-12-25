// The review of the settings page's draft (ADR 0084): the changes in groups
// by where their values come from, each group with the part of the
// configuration it goes to. A part that reaches more machines than have the
// value names them before the save. Each part is one save, the widest first;
// what was saved leaves the draft, so a save that fails is tried again with
// the rest alone.

import { useQueryClient } from "@tanstack/react-query";
import { useId, useRef, useState } from "react";
import { Link } from "react-router";

import { ApiError, describedClusterText, intentTooLargeText, isDescribedCluster, isIntentTooLarge } from "../api/fetcher";
import { createIntentLayer, editClusterIntent, editIntentLayer, getGetClusterIntentQueryOptions } from "../api/gen/minosd";
import type { Cluster, IntentLayer, IntentLayerTarget, IntentPathSummary, Machine, Setting } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { rankOf, targetWords } from "../lib/layers";
import { draftEdits, draftPatch, type Draft } from "../lib/settings";
import { keptBy, layerFor, newlyGiven, partWords, placeKey, placeNow, placeOf, placeStated, placeWords, type Place } from "../lib/settingsPlace";
import type { ClusterMachines } from "../ui/clusterMachines";
import { useIntentLayers, useIntentPaths } from "../ui/intent";
import { Alert } from "../ui/parts";
import { SaveStopsApply } from "../ui/saveStops";
import { Choice, type Option } from "../ui/Choice";

/** The changes whose values come from the same place. */
interface Group {
  key: string;
  now: Place | null;
  settings: Setting[];
  draft: Draft;
}

/** The draft in groups; a setting the hub no longer reports has no place of its own. */
function groupsOf(draft: Draft, settings: ReadonlyMap<string, Setting>, read: number, layers: readonly IntentLayer[], paths: readonly IntentPathSummary[], machines: readonly Machine[]): Group[] {
  const out = new Map<string, Group>();
  for (const [k, e] of draft) {
    const st = settings.get(k);
    const now = st ? (placeStated(st, read, layers, paths, machines) ?? placeNow(st, read)) : null;
    const key = now ? placeKey(now) : st ? `some ${(st.variants[0]?.machineIds ?? []).join(" ")} ${st.variants[0]?.machines}` : "none";
    const g: Group = out.get(key) ?? { key, now, settings: [], draft: new Map() };
    out.set(key, g);
    if (st) {
      g.settings.push(st);
    }
    g.draft.set(k, e);
  }
  return [...out.values()];
}

export function SettingsReview({ c, draft, settings, read, notRead, fleet, onSaved, onBack }: { c: Cluster; draft: Draft; settings: ReadonlyMap<string, Setting>; read: number; notRead: readonly string[]; fleet: ClusterMachines; onSaved(keys: string[]): void; onBack(): void }) {
  const client = useQueryClient();
  const layersQ = useIntentLayers(c.id);
  const pathsQ = useIntentPaths(c.id);
  const paths = pathsQ.data?.items ?? [];
  const layers = layersQ.data?.items ?? [];
  const [chosen, setChosen] = useState<ReadonlyMap<string, string>>(new Map());
  const [busy, setBusy] = useState(false);
  const [said, setSaid] = useState<string | null>(null);
  const keys = useRef(new Map<string, string>());
  const ids = useId();
  const { machines } = fleet;
  const nameOf = (id: string) => fleet.hostnames.get(id) ?? id;
  const words = (p: Place) => placeWords(p, machines, layers, nameOf, fleet.partial);
  const groups = groupsOf(draft, settings, read, layers, paths, machines);
  const placeFor = (g: Group) => placeOf(chosen.get(g.key) ?? "") ?? g.now;

  const saveTo = async (p: Place, edits: Draft) => {
    const body = { edits: draftEdits(edits) };
    if (p.kind === "all") {
      const base = await client.fetchQuery({ ...getGetClusterIntentQueryOptions(c.id), staleTime: 0 });
      if (base.refused) {
        throw new Error("refused");
      }
      await editClusterIntent(c.id, body, { headers: { "If-Match": `"${base.etag}"` } });
      return;
    }
    const fresh = await layersQ.refetch();
    if (!fresh.data || fresh.error) {
      throw fresh.error ?? new Error("can't connect to minosd");
    }
    const l = layerFor(p, fresh.data.items);
    if (l?.refused) {
      throw new Error("refused");
    }
    if (l?.patches) {
      await editIntentLayer(c.id, l.id, body, { headers: { "If-Match": `"${l.etag}"` } });
      return;
    }
    if (p.kind === "layer") {
      throw new Error("gone");
    }
    // The last in its rank: a layer of the same target that holds only removals stays before it.
    const target: IntentLayerTarget = p.kind === "role" ? { kind: "role", role: p.role } : { kind: "machine", machineId: p.machineId };
    const position = Math.max(-1, ...fresh.data.items.filter((x) => rankOf(x.target) === rankOf(target)).map((x) => x.position)) + 1;
    const layer = { target, patches: draftPatch(edits), position };
    const said = JSON.stringify(layer);
    const key = keys.current.get(said) ?? crypto.randomUUID();
    keys.current.set(said, key);
    await createIntentLayer(c.id, layer, { headers: { "Idempotency-Key": key } });
  };

  const save = async () => {
    setBusy(true);
    setSaid(null);
    const byPlace = new Map<string, { place: Place; draft: Draft }>();
    for (const g of groups) {
      const place = placeFor(g);
      if (place) {
        const at = byPlace.get(placeKey(place)) ?? { place, draft: new Map() };
        byPlace.set(placeKey(place), at);
        g.draft.forEach((e, k) => at.draft.set(k, e));
      }
    }
    const width = { all: 0, role: 1, layer: 2, machine: 3 };
    const saves = [...byPlace.values()].sort((a, b) => width[a.place.kind] - width[b.place.kind]);
    const done: string[] = [];
    try {
      for (const s of saves) {
        try {
          await saveTo(s.place, s.draft);
        } catch (e) {
          const before = done.length ? `Saved for ${done.join(", ")}. ` : "";
          const where = saves.length > 1 ? ` for ${words(s.place)}` : "";
          setSaid(before + whyNot(e, where));
          return;
        }
        done.push(words(s.place));
        onSaved([...s.draft.keys()]);
      }
      onBack();
    } finally {
      await client.invalidateQueries({ predicate: (x) => String(x.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });
      setBusy(false);
    }
  };

  if (!fleet.loaded || !layersQ.data || !pathsQ.data) {
    return fleet.error || layersQ.error || pathsQ.error ? <Alert tone="err" title="Couldn't load machines and patches" /> : <p className="note dim">Reading…</p>;
  }
  const roles = (["controlplane", "worker"] as const).filter((role) => machines.some((m) => m.role === role) && machines.some((m) => m.role !== role));
  const byLabels = layers.filter((l) => l.patches && l.target.kind === "labels");
  return (
    <section className="panel st-rv" aria-label="Review">
      <div className="ph">
        <h2>Review {draft.size === 1 ? "1 change" : `${draft.size} changes`}</h2>
      </div>
      {groups.map((g, i) => {
        const p = placeFor(g);
        const gets = p ? newlyGiven(g.settings, read, p, machines, nameOf, { ids: notRead, partial: fleet.partial }) : "";
        const kept = p ? keptBy(g.settings, p, layers, paths, machines) : [];
        const now = g.now ? placeKey(g.now) : "";
        const option = (o: Place, group?: string): Option => ({ value: placeKey(o), label: `${words(o)}${placeKey(o) === now ? " (current)" : ""}`, ...(group && { group }) });
        // In a cluster of one role its part is no choice of its own, but it is said where the edit goes to it.
        const own = g.now?.kind === "role" && !roles.includes(g.now.role) ? [option(g.now)] : [];
        const places = [
          option({ kind: "all" }),
          ...own,
          ...roles.map((role) => option({ kind: "role", role })),
          ...byLabels.map((l) => option({ kind: "layer", layerId: l.id })),
          ...machines.map((m) => option({ kind: "machine", machineId: m.id }, "One machine")),
        ];
        return (
          <div className="part" key={g.key}>
            <div className="to">
              <label htmlFor={`${ids}-${i}`}>Applies to</label>
              <Choice id={`${ids}-${i}`} value={p ? placeKey(p) : ""} placeholder="Select machines" disabled={busy} options={places} onChange={(v) => setChosen(new Map(chosen).set(g.key, v))} />
              <span className="dim small">{p ? partWords(p, layerFor(p, layers)) : ""}</span>
            </div>
            {gets && <p>{gets}</p>}
            {kept.length > 0 && <p>{`Overridden by patches: ${kept.map((l) => targetWords(l.target, nameOf)).join(", ")}`}</p>}
            <pre className="code">{draftPatch(g.draft)}</pre>
          </div>
        );
      })}
      <SaveStopsApply clusterId={c.id} />
      <div className="acts-in">
        <button type="button" className="btn primary" disabled={busy || groups.some((g) => !placeFor(g))} onClick={() => void save()}>
          Save
        </button>
        <button type="button" className="btn" disabled={busy} onClick={onBack}>
          Back
        </button>
        {said ? (
          <p role="alert">{said}</p>
        ) : (
          <p className="dim small">
            After saving, apply from <Link to={`/clusters/${c.id}/intent`}>Configuration</Link>.
          </p>
        )}
      </div>
    </section>
  );
}

/** Why a save was not made, in words. */
function whyNot(e: unknown, where: string): string {
  if (isDescribedCluster(e)) {
    return `Couldn't save${where}: ${describedClusterText}.`;
  }
  if (e instanceof ApiError && e.status === 422) {
    return `Couldn't save${where}: a value is invalid. Check your changes.`;
  }
  if (e instanceof ApiError && e.status === 404) {
    return `Couldn't save${where}: the configuration was deleted. Import it first.`;
  }
  if (e instanceof ApiError && e.status === 412) {
    return `Couldn't save${where}: the configuration changed. Review your changes again.`;
  }
  if (e instanceof Error && e.message === "refused") {
    return `Couldn't save${where}: the existing patch is invalid. Fix it in Configuration first.`;
  }
  if (e instanceof Error && e.message === "gone") {
    return `Couldn't save${where}: the selected patch was deleted. Select another one.`;
  }
  return `Couldn't save${where}: ${isIntentTooLarge(e) ? intentTooLargeText : failure(e)}.`;
}
