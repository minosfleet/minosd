// Where an edit of the settings page goes: the part of the configuration
// that reaches the machines that hold the value now, the other parts a
// person may choose, the machines a choice would newly give the value to,
// and the narrower layers that keep their own value there.

import type { IntentLayer, IntentPathSummary, Machine, MachineRole, Setting } from "../api/gen/minosd.schemas";
import { plural } from "./format";
import { inOrder, rankOf, reaches, targetWords } from "./layers";
import { steps } from "./settings";

/** A part of the configuration an edit can go to. */
export type Place = { kind: "all" } | { kind: "role"; role: MachineRole } | { kind: "machine"; machineId: string } | { kind: "layer"; layerId: string };

/** A place as the value of a choice, and back. */
export const placeKey = (p: Place) => (p.kind === "all" ? "all" : p.kind === "role" ? `role ${p.role}` : p.kind === "machine" ? `machine ${p.machineId}` : `layer ${p.layerId}`);

export function placeOf(key: string): Place | null {
  const [kind, id = ""] = key.split(" ", 2);
  return kind === "all" ? { kind } : kind === "role" ? { kind, role: id as MachineRole } : kind === "machine" ? { kind, machineId: id } : kind === "layer" ? { kind, layerId: id } : null;
}

/** The machines that have the value shown (the first variant's); null when the hub does not name them all. */
export function holders(st: Setting, read: number): "all" | Set<string> | null {
  const v = st.variants[0];
  if (!v || v.machines >= read) {
    return "all";
  }
  return v.machineIds.length === v.machines ? new Set(v.machineIds) : null;
}

/** The place that reaches exactly the machines that have the value shown; null when no one part does. */
export function placeNow(st: Setting, read: number): Place | null {
  const v = st.variants[0];
  if (!v || v.machines >= read) {
    return { kind: "all" };
  }
  if (v.role) {
    return { kind: "role", role: v.role };
  }
  const [one] = v.machineIds;
  return v.machines === 1 && one !== undefined ? { kind: "machine", machineId: one } : null;
}

const NAMED = 8;

/** Names in a line, at most NAMED of them. */
export function names(ids: readonly string[], nameOf: (id: string) => string): string {
  const all = ids.map(nameOf).sort();
  return all.length <= NAMED ? all.join(", ") : `${all.slice(0, NAMED).join(", ")} and ${all.length - NAMED} more`;
}

/** The machines a place reaches; null for a layer by labels: the agent matches it in the cluster. */
export function reached(p: Place, machines: readonly Machine[]): Machine[] | null {
  switch (p.kind) {
    case "all":
      return [...machines];
    case "role":
      return machines.filter((m) => m.role === p.role);
    case "machine":
      return machines.filter((m) => m.id === p.machineId);
    default:
      return null;
  }
}

/**
 * Who gets the value for the first time when it goes to a place, in words;
 * "" when nobody does. A machine whose settings were not read is said apart:
 * whether it has the value is not known.
 */
export function newlyGiven(st: readonly Setting[], read: number, p: Place, machines: readonly Machine[], nameOf: (id: string) => string, unknown: { ids: readonly string[]; partial: boolean }): string {
  const on = reached(p, machines);
  const gets = new Set<string>();
  for (const s of st) {
    const now = placeNow(s, read);
    if (now && placeKey(now) === placeKey(p)) {
      continue;
    }
    const h = holders(s, read);
    if (h === "all") {
      continue;
    }
    if (!on || !h || unknown.partial) {
      return "The machines there that do not have this value now will get it";
    }
    on.filter((m) => !h.has(m.id) && !unknown.ids.includes(m.id)).forEach((m) => gets.add(m.id));
  }
  const dark = (on ?? []).filter((m) => unknown.ids.includes(m.id)).map((m) => m.id);
  return [gets.size ? `${plural(gets.size, "more machine")} will get it: ${names([...gets], nameOf)}` : "", dark.length ? `not read, may get it: ${names(dark, nameOf)}` : ""].filter(Boolean).join(" · ");
}

/** A setting's path as the configuration's paths are written: a key with a dot, a quote, a bracket or a space in quotes. */
export function intentPath(path: string): string {
  return (steps(path) ?? [])
    .map((s) => ("field" in s ? s.field : "key" in s ? s.key : s.digest))
    .map((n) => (/[."[\] \t]/.test(n) ? `"${n.replaceAll('"', '\\"')}"` : n))
    .join(".");
}

/** The layer an edit for a place is saved into: the last of its target, whose value wins there; none when it is to be made. */
export function layerFor(p: Place, layers: readonly IntentLayer[]): IntentLayer | undefined {
  return inOrder(layers)
    .filter((l) => {
      const t = l.target as { kind: string; role?: string; machineId?: string };
      return p.kind === "layer" ? l.id === p.layerId : (p.kind === "role" && t.kind === "role" && t.role === p.role) || (p.kind === "machine" && t.kind === "machine" && t.machineId === p.machineId);
    })
    .pop();
}

/** The layers that state one of the settings for a machine of the place and take effect after it: their value stays there. */
export function keptBy(st: readonly Setting[], p: Place, layers: readonly IntentLayer[], paths: readonly IntentPathSummary[], machines: readonly Machine[]): IntentLayer[] {
  const wanted = new Set(st.map((s) => `${s.document} ${intentPath(s.path)}`));
  const stated = new Set(paths.filter((x) => x.layerId && wanted.has(`${x.document} ${x.path}`)).map((x) => x.layerId));
  const own = layerFor(p, layers);
  const order = inOrder(layers);
  const rank = p.kind === "all" ? 0 : p.kind === "role" ? 1 : p.kind === "machine" ? 3 : own ? rankOf(own.target) : 0;
  const on = reached(p, machines);
  return order.filter((l, i) => {
    if (!stated.has(l.id) || l.id === own?.id) {
      return false;
    }
    // One of the same rank wins only after the place's own layer; a layer that is to be made goes last in its rank.
    const later = rankOf(l.target) > rank || (own !== undefined && rankOf(l.target) === rank && i > order.indexOf(own));
    return later && (on === null || on.some((m) => reaches(l.target, m, l.matched) !== "no"));
  });
}

/** A place in words: "the 3 control planes", "every machine (5)", "w-1". */
export function placeWords(p: Place, machines: readonly Machine[], layers: readonly IntentLayer[], nameOf: (id: string) => string, partial = false): string {
  switch (p.kind) {
    case "all":
      return partial ? "every machine" : `every machine (${machines.length})`;
    case "role": {
      const n = machines.filter((m) => m.role === p.role).length;
      const one = p.role === "controlplane" ? "control plane" : "worker";
      return partial ? `the ${one}s` : n === 1 ? `the ${one}` : `the ${n} ${one}s`;
    }
    case "machine":
      return nameOf(p.machineId);
    default: {
      const l = layers.find((x) => x.id === p.layerId);
      return l ? targetWords(l.target, nameOf).replace(/^M/, "m") : "a layer that is gone";
    }
  }
}

/** The part a place is saved into, in words, with whether the save makes it. */
export function partWords(p: Place, layer: IntentLayer | undefined): string {
  const has = Boolean(layer?.patches);
  switch (p.kind) {
    case "all":
      return "the cluster's text";
    case "role": {
      const whose = p.role === "controlplane" ? "the control planes' layer" : "the workers' layer";
      return has ? whose : `makes ${whose}: there is none yet`;
    }
    case "machine":
      return has ? "its own layer" : "makes its own layer: there is none yet";
    default:
      return "the layer for these labels";
  }
}
