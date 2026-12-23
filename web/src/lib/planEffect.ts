// The plan of an apply grouped by what it does to each machine (3A): from
// the agent's comparison of the version on each machine (which paths the
// machine does not have as the intent sets them) and the hub's warnings of
// each path on the machine's Talos line. A machine goes to the heaviest
// group one of its changed paths puts it in; the warnings that do not
// decide a group are said beside it. minosd never reboots a machine, so
// what needs a reboot waits for the next one.

import type { ApplyWarning, ApplyWarningsLine, IntentReport } from "../api/gen/minosd.schemas";

import { lineOf } from "./applyWarnings";
import { plural } from "./format";

export type Effect = "invalid" | "restarts" | "later" | "inPlace" | "none" | "notCompared";

/** The groups, heaviest first. */
export const EFFECTS: readonly Effect[] = ["invalid", "restarts", "later", "inPlace", "none", "notCompared"];

export const EFFECT_WORDS: Record<Effect, string> = {
  invalid: "Cannot take this version",
  restarts: "Restarts a service",
  later: "Takes effect later",
  inPlace: "Changes in place",
  none: "No change",
  notCompared: "Not compared yet",
};

const RESTARTS: readonly ApplyWarning[] = ["restartsControlPlanePods", "restartsKubelet", "restartsContainerd"];
const LATER: readonly ApplyWarning[] = ["nextBoot", "nextEtcdStart", "nextUpgrade"];

export interface MachinePlan {
  machineId: string;
  hostname: string;
  effect: Effect;
  /** The paths that change, as "document · path", in the intent's order. */
  changes: string[];
  /** Every warning of the changed paths, in the hub's order of each path. */
  warnings: ApplyWarning[];
  /** Fields only the machine holds, which its agent counted and did not name. */
  unnamed?: number;
}

function key(document: string, path: string | undefined): string {
  return path ? `${document} · ${path}` : document;
}

/** Each machine's plan of version, in the reports' order. */
export function planByEffect(reports: readonly IntentReport[], lines: readonly ApplyWarningsLine[] | undefined, version: number): MachinePlan[] {
  const warned = new Map<string, Map<string, ApplyWarning[]>>();
  for (const l of lines ?? []) {
    const m = new Map<string, ApplyWarning[]>();
    for (const p of l.paths) {
      const k = key(p.document, p.path);
      m.set(k, [...new Set([...(m.get(k) ?? []), ...p.warnings])]);
    }
    warned.set(l.line, m);
  }
  return reports.map((r) => {
    const base = { machineId: r.machineId, hostname: r.hostname, changes: [] as string[], warnings: [] as ApplyWarning[] };
    if (r.comparison !== "current" || r.intentVersion !== version) {
      return { ...base, effect: "notCompared" };
    }
    if (r.paths.some((p) => p.state === "invalid")) {
      return { ...base, effect: "invalid", changes: r.paths.filter((p) => p.state === "invalid").map((p) => key(p.document, p.path)) };
    }
    const changed = r.paths.filter((p) => p.state === "differs" || p.state === "absent" || p.state === "extra");
    if (!changed.length && !r.unnamedExtra) {
      return { ...base, effect: "none" };
    }
    const onLine = warned.get(lineOf(r.talosVersion));
    const words = new Set<ApplyWarning>();
    const changes = changed.map((p) => {
      const k = key(p.document, p.path);
      // The line's warnings are of all its machines; whose value was changed by hand its own report says.
      onLine?.get(k)?.forEach((w) => (w !== "overwritesChange" || p.changedOnMachine) && words.add(w));
      return k;
    });
    const warnings = [...words];
    // The hub refuses an apply to such a machine: what it would do to the unnamed fields cannot be told.
    if (r.unnamedExtra) {
      return { ...base, effect: "notCompared", changes, warnings, unnamed: r.unnamedExtra };
    }
    const effect: Effect = warnings.some((w) => RESTARTS.includes(w)) ? "restarts" : warnings.some((w) => LATER.includes(w)) ? "later" : "inPlace";
    return { ...base, effect, changes, warnings };
  });
}

/** The services a machine's change restarts, or when it takes effect, in words. */
export function effectDetail(p: MachinePlan): string {
  if (p.effect === "restarts") {
    return RESTARTS.filter((w) => p.warnings.includes(w))
      .map((w) => ({ restartsControlPlanePods: "the control plane's pods", restartsKubelet: "the kubelet", restartsContainerd: "containerd" })[w as "restartsKubelet"])
      .join(", ");
  }
  if (p.effect === "later") {
    return LATER.filter((w) => p.warnings.includes(w))
      .map((w) => ({ nextBoot: "at the next reboot", nextEtcdStart: "when etcd starts again", nextUpgrade: "at the next Talos upgrade" })[w as "nextBoot"])
      .join(", ");
  }
  return p.unnamed ? `${plural(p.unnamed, "field")} only on the machine, not named` : "";
}
