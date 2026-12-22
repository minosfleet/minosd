import type { ClusterIntent } from "../api/gen/minosd.schemas";

/** Whether an intent is of the whole form. */
export function isWhole(i: ClusterIntent | undefined): boolean {
  return i?.form === "whole";
}

/** Whether the hub renders a machine of the intent: the whole and the settings form. */
export function isRendered(i: ClusterIntent | undefined): boolean {
  return i?.form === "whole" || i?.form === "settings";
}
