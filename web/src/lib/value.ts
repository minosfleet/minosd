// A value of the configuration as the console may show it. A value is shown
// only when the agent sent it in clear; a keyed digest only says that values
// differ, and is never shown as a value.

import type { ObservedValue } from "../api/gen/minosd.schemas";

/**
 * Whether two values of one path can be told equal or not. Values of one
 * cluster come under that cluster's key, so they compare; this is what the
 * contract says, and the screen shows nothing it cannot tell.
 */
export type Shown = { kind: "clear"; text: string } | { kind: "digest" } | { kind: "unset" };

export function shownValue(v: ObservedValue | undefined): Shown {
  if (!v) {
    return { kind: "unset" };
  }
  if (v.kind === "clear" && "text" in v && typeof v.text === "string") {
    return { kind: "clear", text: v.text };
  }
  // Anything else is a digest, or a kind this interface does not know: in
  // both cases its content is not shown.
  return { kind: "digest" };
}
