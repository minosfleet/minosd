// What the caller's role lets them do, read from /me's grants as the hub's
// authorization table gives it. The console greys what the hub would refuse.

import { useState } from "react";

import type { Caller } from "../api/gen/minosd.schemas";

/** Whether the caller may attach clusters: an operator or an admin of the whole fleet, as the hub's createCluster asks. */
export function canAttach(me: Caller | undefined): boolean {
  return Boolean(me?.grants?.some((g) => (g.role === "operator" || g.role === "admin") && g.scope === "fleet"));
}

/** Why a role cannot do what an operator does, in the words the Upgrades and Apply buttons use. */
export const ROLE_WHY = {
  attach: "Your role does not attach clusters: an operator of the whole fleet attaches.",
  remove: "Your role views only: an operator of the cluster removes it.",
  declare: "Your role views only: an operator of the cluster declares patches.",
} as const;

/** Whether the caller may create and cancel apply requests of a cluster: an operator or an admin of it. */
export function canOperate(me: Caller | undefined, clusterId: string): boolean {
  return Boolean(me?.grants?.some((g) => (g.role === "operator" || g.role === "admin") && (g.scope === "fleet" || g.clusterIds.includes(clusterId))));
}

/**
 * True from the first time the value is true. A screen that holds typed text keeps its editor
 * when the caller's role is read again and is lower: the hub refuses the save and the screen
 * says so, and the text is still there to copy.
 */
export function useOnceTrue(v: boolean): boolean {
  const [seen, setSeen] = useState(v);
  if (v && !seen) {
    setSeen(true);
  }
  return seen || v;
}
