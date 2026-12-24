// How one part of a cluster's intent (its text, or a layer) stands on one
// machine, from the machine's report: only the machine's Patches tab needs
// it, so it stays out of what the Intent tab loads.

import type { IntentReport } from "../api/gen/minosd.schemas";
import { partKey, type PartPath, worse } from "./layers";

/** How one part of the intent stands on one machine, from its report: the worst of its paths there, how many do not match, and the first of those. */
export interface MachinePartState {
  state: string;
  bad: number;
  first?: PartPath;
}

/**
 * The part's state on a machine: "notCompared" without a current report. A report names only the
 * paths that do not match, so a part it does not name matches.
 */
export function machinePartState(r: IntentReport | undefined, key: string): MachinePartState {
  if (!r || r.comparison !== "current") {
    return { state: "notCompared", bad: 0 };
  }
  const mine = r.paths.filter((p) => partKey(p) === key);
  if (!mine.length) {
    return { state: "matches", bad: 0 };
  }
  const notMatching = mine.filter((p) => p.state !== "matches");
  const state = mine.reduce((w, p) => worse(w, p.state), "matches");
  const f = notMatching.find((p) => p.state === state) ?? notMatching[0];
  return { state, bad: notMatching.length, ...(f ? { first: { document: f.document, path: f.path, state: f.state } } : {}) };
}
