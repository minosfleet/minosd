// The first line of a cluster's Configuration page: whether the cluster
// runs what is written, and what the next step is. One line, in one of a
// few states, so that the page has one place that says it.

import type { ApplyRequest } from "../api/gen/minosd.schemas";
import { count, plural } from "./format";
import { isOpen } from "./applyStart";

export interface LineInput {
  version: number;
  manage: boolean;
  /** The comparison is current: the agent reports and this tab has the hub. */
  live: boolean;
  /** The hub now refuses part of the text. */
  refused: boolean;
  /** The newest apply request of the cluster, in the manage mode. */
  last?: Pick<ApplyRequest, "state" | "intentVersion" | "machines">;
  /** The comparisons were not read: the counts below are not known. */
  unread?: boolean;
  /** Machines the version reaches. */
  total: number;
  /** Of those, machines compared against the version. */
  compared: number;
  matches: number;
  /** Machines that differ: a value differs, is absent, or is not in the configuration. */
  differ: number;
  invalid: number;
  /** Names of the machines that differ, in the order they are shown. */
  names: readonly string[];
}

export type LineKind = "refused" | "applying" | "failed" | "notRead" | "notCompared" | "nothing" | "invalid" | "notApplied" | "differ" | "inStep";

export interface Line {
  kind: LineKind;
  tone: "ok" | "warn" | "err" | "info";
  title: string;
  facts: string;
}

const ended = new Set(["confirmed", "skipped", "rolledBack", "refused", "failed"]);

/** "a, b, c and 2 more" */
export function namesText(names: readonly string[], all: number, shown = 3): string {
  const head = names.slice(0, shown);
  const rest = all - head.length;
  if (rest > 0) {
    return `${head.join(", ")} and ${count(rest)} more`;
  }
  return head.length > 1 ? `${head.slice(0, -1).join(", ")} and ${head[head.length - 1]}` : (head[0] ?? "");
}

export function configLine(p: LineInput): Line {
  const v = `version ${p.version}`;
  const then = p.live ? "" : " at last comparison";
  if (p.refused) {
    return { kind: "refused", tone: "err", title: `Version ${p.version} is invalid. Fix it before applying.`, facts: "" };
  }
  if (p.manage && p.last && isOpen(p.last)) {
    const chosen = p.last.machines.filter((m) => m.state !== "notChosen");
    const done = chosen.filter((m) => ended.has(m.state)).length;
    return { kind: "applying", tone: "info", title: `Applying version ${p.last.intentVersion}`, facts: chosen.length ? `${count(done)} of ${plural(chosen.length, "machine")} finished` : "" };
  }
  if (p.manage && p.last?.state === "failed" && p.last.intentVersion === p.version) {
    return { kind: "failed", tone: "err", title: `Failed to apply ${v}`, facts: "" };
  }
  if (p.unread) {
    return { kind: "notRead", tone: "warn", title: "Couldn't load sync status", facts: "" };
  }
  if (!p.compared) {
    return p.total
      ? { kind: "notCompared", tone: "info", title: "Sync status unknown", facts: `${plural(p.total, "machine")} not compared yet` }
      : { kind: "nothing", tone: "info", title: "This configuration applies to no machines", facts: "" };
  }
  if (p.invalid) {
    return { kind: "invalid", tone: p.live ? "err" : "info", title: `Version ${p.version} invalid on ${count(p.invalid)} of ${plural(p.total, "machine")}${then}`, facts: "" };
  }
  if (p.differ) {
    const names = namesText(p.names, p.differ);
    if (p.manage && p.live && (!p.last || p.last.intentVersion < p.version)) {
      return { kind: "notApplied", tone: "warn", title: `Version ${p.version} not applied`, facts: `${plural(p.differ, "machine")} would change: ${names}` };
    }
    return { kind: "differ", tone: p.live ? "warn" : "info", title: `${plural(p.differ, "machine")} out of sync with ${v}${then}`, facts: names };
  }
  // Machines not compared yet may run anything: only of the ones compared is it said, and not in green.
  const all = p.compared >= p.total;
  return {
    kind: "inStep",
    tone: p.live && all ? "ok" : "info",
    title: `${all ? "In sync" : "Compared machines in sync"} with ${v}${then}`,
    facts: `${count(p.matches)} of ${plural(p.total, "machine")}`,
  };
}
