// The targeted layers of a cluster's intent, without a screen: the order they
// take effect in, what their targets say in words, which reach a machine,
// and the hub's validation of a text counted and put at its lines. The
// contract's unions and enums are open: a target or a severity this
// interface does not know is shown plainly, never dropped.

import type { ApplyWarningPath, IntentLayer, IntentLayerMatch, IntentLayerMatched, IntentLayerTarget, IntentPathSummary, IntentReport, IntentValidation, IntentValidationProblem, Machine, MachineRole } from "../api/gen/minosd.schemas";

/** The rank of a target: the cluster's text is 0, then roles, labels and one machine; narrower wins on the same field. */
export function rankOf(t: IntentLayerTarget | { kind: string }): number {
  switch (t.kind) {
    case "role":
      return 1;
    case "labels":
      return 2;
    case "machine":
    case "match":
      return 3;
    default:
      return 4;
  }
}

/** The layers in the order they take effect: by rank, then by position, then by id, as the hub orders them. */
export function inOrder<T extends Pick<IntentLayer, "id" | "target" | "position">>(layers: readonly T[]): T[] {
  return [...layers].sort((a, b) => rankOf(a.target) - rankOf(b.target) || a.position - b.position || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

/** A role in words. */
export const roleWords = (r: MachineRole | string, many = false) => (r === "controlplane" ? (many ? "Control planes" : "control plane") : r === "worker" ? (many ? "Workers" : "worker") : r);

/** Labels as the owner writes them: k=v, joined by commas, in key order. */
export function labelsText(labels: Record<string, string>): string {
  return Object.keys(labels)
    .sort()
    .map((k) => `${k}=${labels[k]}`)
    .join(", ");
}

/** "k=v, k2=v2" back to labels; null when a part has no key or no "=". */
export function parseLabels(text: string): Record<string, string> | null {
  const out: Record<string, string> = {};
  const parts = text
    .split(",")
    .map((p) => p.trim())
    .filter(Boolean);
  if (!parts.length) {
    return null;
  }
  for (const p of parts) {
    const at = p.indexOf("=");
    if (at <= 0) {
      return null;
    }
    // A key written twice has no one value: not a target.
    if (Object.hasOwn(out, p.slice(0, at).trim())) {
      return null;
    }
    out[p.slice(0, at).trim()] = p.slice(at + 1).trim();
  }
  return out;
}

/** A machine's keys as the owner writes them: key=value, joined by commas, in a fixed order. */
export function keysText(k: IntentLayerMatch): string {
  return (["hostname", "address", "mac", "serial"] as const)
    .filter((n) => k[n])
    .map((n) => `${n}=${k[n]}`)
    .join(", ");
}

/** A role as a noun with its article: "a control plane", "a worker". */
function aRole(role: string): string {
  return role === "controlplane" ? "a control plane" : "a worker";
}

/**
 * What the agent last said of a layer's keys, in words: the machine they
 * match, or why the layer reaches none. role is the role the target gives
 * its machine, if any. A state this interface does not know reads as not
 * said. Several machines by a host name get the way out: the key matches a
 * host name or a full name.
 */
export function matchedWords(
  m: IntentLayerMatched | undefined,
  nameOf: (id: string) => string = (id) => id,
  role?: string,
  keys?: IntentLayerMatch,
): string {
  switch (m?.state) {
    case "otherRole": {
      const who = m.machineIds[0] !== undefined ? nameOf(m.machineIds[0]) : "the machine with these keys";
      return role
        ? `${who} is described as ${aRole(role)} and is ${aRole(role === "controlplane" ? "worker" : "controlplane")}: the layer reaches no machine`
        : `${who} is not of the role the layer gives: the layer reaches no machine`;
    }
    case "matched": {
      const [one, ...more] = m.machineIds;
      return one !== undefined && !more.length ? `matches ${nameOf(one)}` : "matches no one machine";
    }
    case "none":
      return "no machine has these keys";
    case "several":
      return (
        `${m.machineIds.length} machines have these keys: ${m.machineIds.map(nameOf).join(", ")}` +
        (keys?.hostname ? "; a host name matches the short or the full name: give the full one, or another key" : "")
      );
    case "unread":
      return "a machine's keys could not be read";
    case "agentOutdated":
      return "the agent is older than the hub and cannot hold this layer to its role: the layer reaches no machine until the agent is updated";
    default:
      return "not matched by the agent yet";
  }
}

/** A target in one line of plain words for a kept version's text: its kind, then what it names. */
export function targetLine(t: IntentLayerTarget | { kind: string }): string {
  switch (t.kind) {
    case "role":
      return `role ${(t as { role: string }).role}`;
    case "machine":
      return `machine ${(t as { machineId: string }).machineId}`;
    case "labels":
      return `labels ${Object.entries((t as { labels: Record<string, string> }).labels)
        .map(([k, v]) => `${k}=${v}`)
        .join(",")}`;
    case "match":
      return `machine by ${keysText((t as { match: IntentLayerMatch }).match).replaceAll(", ", ",")}`;
    default:
      return t.kind;
  }
}

/** Which machines a target reaches, in words; a machine by the name given for its id. */
export function targetWords(t: IntentLayerTarget | { kind: string }, nameOf: (id: string) => string = (id) => id): string {
  switch (t.kind) {
    case "role":
      return roleWords((t as { role: string }).role, true);
    case "labels":
      return `Machines with ${labelsText((t as { labels: Record<string, string> }).labels)}`;
    case "machine":
      return `Machine ${nameOf((t as { machineId: string }).machineId)}`;
    case "match": {
      const role = (t as { role?: string }).role;
      return `Machine by ${keysText((t as { match: IntentLayerMatch }).match)}${role ? `, ${aRole(role)}` : ""}`;
    }
    default:
      return `Target ${t.kind}`;
  }
}

/**
 * Whether a target reaches a machine: yes, no, or "labels" when it depends on
 * the labels of the machine's node, which the contract does not give (the
 * agent matches them in the cluster). A target by keys reaches the one
 * machine the agent last matched them to (matched), and none while it has
 * not matched one.
 */
export function reaches(t: IntentLayerTarget | { kind: string }, m: { id: string; role: string }, matched?: IntentLayerMatched): "yes" | "no" | "labels" {
  switch (t.kind) {
    case "match":
      return matched?.state === "matched" && matched.machineIds.length === 1 && matched.machineIds[0] === m.id ? "yes" : "no";
    case "role":
      return (t as { role: string }).role === m.role ? "yes" : "no";
    case "machine":
      return (t as { machineId: string }).machineId === m.id ? "yes" : "no";
    case "labels":
      return "labels";
    default:
      return "no";
  }
}

/** The layer of one machine: the first that targets it alone, in the order they take effect. */
export function machineLayer<T extends Pick<IntentLayer, "id" | "target" | "position">>(layers: readonly T[], machineId: string): T | undefined {
  return inOrder(layers).find((l) => l.target.kind === "machine" && (l.target as { machineId: string }).machineId === machineId);
}

/** One problem with the Talos line it was found for. */
export interface LineProblem extends IntentValidationProblem {
  talos: string;
}

/** What a validation came to: its problems with their lines, the counts, and the lines the hub could not validate. */
export interface Checked {
  problems: LineProblem[];
  errors: number;
  warnings: number;
  validated: string[];
  notValidated: string[];
  /** The warnings an apply of the text would carry, on every line the hub knows, each once. */
  applyWarnings: string[];
  /** The paths of the text the manage mode never changes, on some line. */
  neverApplied: number;
  /** The first of those paths, with the rule that refuses it, for the line that names it. */
  firstNeverApplied?: ApplyWarningPath;
}

/** The problems of every Talos line, by their place in the text (problems with no line last), each said once per line of Talos. */
export function checked(v: IntentValidation): Checked {
  const problems = v.lines.flatMap((l) => l.problems.map((p) => ({ ...p, talos: l.line })));
  problems.sort((a, b) => (a.line ?? Infinity) - (b.line ?? Infinity));
  return {
    problems,
    errors: problems.filter((p) => p.severity === "error").length,
    warnings: problems.filter((p) => p.severity !== "error").length,
    validated: v.lines.filter((l) => l.validated).map((l) => l.line),
    notValidated: v.lines.filter((l) => !l.validated).map((l) => l.line),
    applyWarnings: [...new Set(v.lines.flatMap((l) => l.apply?.warnings ?? []))],
    neverApplied: new Set(v.lines.flatMap((l) => (l.apply?.paths ?? []).filter((x) => x.notApplied).map((x) => `${x.document} ${x.path ?? ""}`))).size,
    firstNeverApplied: v.lines.flatMap((l) => l.apply?.paths ?? []).find((x) => x.notApplied),
  };
}

/** The worst severity at each line of the text: "error" over anything else. */
export function marksByLine(problems: readonly LineProblem[]): Map<number, string> {
  const out = new Map<number, string>();
  for (const p of problems) {
    if (p.line && out.get(p.line) !== "error") {
      out.set(p.line, p.severity);
    }
  }
  return out;
}

/** The key of a part of the intent: its layer's id, or "" for the cluster's own text. */
export const partKey = (p: { layerId?: string }) => p.layerId ?? "";

/** A path of a part that does not match everywhere: where it is, and the worst state it is in. */
export interface PartPath {
  document: string;
  path: string;
  state: string;
}

/** How one part of the intent stands on the cluster's machines. */
export interface PartState {
  /** Machines with a current report naming a path of the part, by the worst of those paths. */
  nodes: Record<string, number>;
  /** Machines without a report against the current version that the part reaches, as the hub counts them. */
  notCompared: number;
  /** The first of the part's paths, in the intent's order, that some machine does not match. */
  first?: PartPath;
}

const order = ["invalid", "differs", "absent", "matches"];
/** The worse of two path states, worst first; a state this interface does not know is the worst. */
export const worse = (a: string, b: string) => {
  const i = order.indexOf(a);
  const j = order.indexOf(b);
  return (i < 0 ? -1 : i) <= (j < 0 ? -1 : j) ? a : b;
};

/**
 * The state of each part of the intent (keyed by partKey). A machine counts once per part, by the
 * worst of the part's paths its current report names; a report names a path under the layer whose
 * value holds there, so a machine a part does not reach, or reaches only with paths a later part
 * overrides, is not counted for it. The not compared are the most any path of the part counts.
 *
 * A report of the whole and of the settings form names only the paths that do not match: with
 * covers, a part it names nothing of matches on the machine when the part reaches it.
 */
export function partStates(paths: readonly IntentPathSummary[], reports: readonly IntentReport[], covers?: (key: string, machineId: string) => boolean): Map<string, PartState> {
  const out = new Map<string, PartState>();
  const keys = new Set(paths.map(partKey));
  const of = (k: string) => out.get(k) ?? (out.set(k, { nodes: {}, notCompared: 0 }).get(k) as PartState);
  for (const r of reports) {
    if (r.comparison === "current") {
      const worst: Record<string, string> = {};
      for (const p of r.paths) {
        const k = partKey(p);
        worst[k] = worse(worst[k] ?? "matches", p.state);
      }
      if (covers) {
        for (const k of keys) {
          if (!worst[k] && covers(k, r.machineId)) {
            worst[k] = "matches";
          }
        }
      }
      for (const [k, w] of Object.entries(worst)) {
        const n = of(k).nodes;
        n[w] = (n[w] ?? 0) + 1;
      }
    }
  }
  for (const p of [...paths].sort((a, b) => a.position - b.position)) {
    const s = of(partKey(p));
    s.notCompared = Math.max(s.notCompared, p.notCompared);
    const state = p.refused ? "" : p.invalid ? "invalid" : p.differs ? "differs" : p.absent ? "absent" : "";
    if (state && !s.first) {
      s.first = { document: p.document, path: p.path, state };
    }
  }
  return out;
}

/** A part of the version: the cluster's text (key "") or a layer. */
export interface Part {
  key: string;
  layer?: IntentLayer;
  name: string;
  rank: number;
}

/**
 * The parts of the intent known to reach a machine, in the order they apply, and how many paths they
 * name on it, from the intent itself: the base when it has a path, a role or machine layer by its
 * target, and a labels layer only when the machine's report names it (its node's labels decide, in
 * the cluster). Nothing declared: no part reaches it, nor may a labels layer.
 */
export function declaredFor(parts: readonly Part[], items: readonly IntentPathSummary[], m: Machine, r: IntentReport | undefined): { on: Part[]; paths: number; nothing: boolean } {
  const named = new Set((r?.comparison === "current" ? r.paths : []).map((x) => partKey(x)));
  const on = parts.filter((p) => (p.layer ? reaches(p.layer.target, m, p.layer.matched) === "yes" || named.has(p.key) : items.some((x) => partKey(x) === "")));
  const keys = new Set(on.map((p) => p.key));
  const paths = new Set(items.filter((x) => keys.has(partKey(x))).map((x) => `${x.document} ${x.path}`)).size;
  const maybe = parts.some((p) => p.layer && reaches(p.layer.target, m, p.layer.matched) === "labels");
  return { on, paths, nothing: on.length === 0 && !maybe };
}
