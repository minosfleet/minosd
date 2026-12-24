// The ends of a changes timeline, said out loud. A time with no change is
// not a gap: the agent may have watched and seen nothing. A gap is a time
// the agent did not watch, and the timeline marks each one it can know of:
//
//   - after the last report of an agent that stopped reporting, or of one
//     that has not joined yet, nothing is known;
//   - before an agent's first report, nothing is known either.
//
// A gap in the middle (an agent that was cut off and came back) is not in
// the contract yet, so the timeline cannot show one; it says so instead of
// drawing a line it cannot know.

import type { Cluster } from "../api/gen/minosd.schemas";
import { utc } from "./format";

export interface Marker {
  /** Short, for the row. */
  title: string;
  /** One plain sentence. */
  text: string;
  tone: "warn" | "off";
}

/** The marker at the newest end of one cluster's timeline, if there is a gap there. */
export function newestEnd(c: Pick<Cluster, "name" | "attachment">): Marker | undefined {
  const a = c.attachment;
  if (a.state === "pending") {
    return {
      title: "Waiting for agent",
      text: "",
      tone: "off",
    };
  }
  if (a.state === "detached") {
    return {
      title: "Detached",
      text: "Later changes are not recorded",
      tone: "off",
    };
  }
  if (a.state === "disconnected") {
    return {
      title: "No data since " + (a.lastSeenAt ? utc(a.lastSeenAt) : "the agent disconnected"),
      text: "Agent disconnected",
      tone: "warn",
    };
  }
  return undefined;
}

/** The marker at the oldest end of one cluster's timeline, once every page is read. */
export function oldestEnd(c: Pick<Cluster, "name" | "attachment">): Marker {
  const at = c.attachment.attachedAt;
  return {
    title: at ? `Attached ${utc(at)}` : "No agent data yet",
    text: "",
    tone: "off",
  };
}

/** The marker at the oldest end of the fleet's timeline, once every page is read. */
export function fleetOldestEnd(): Marker {
  return {
    title: "No earlier changes recorded",
    text: "",
    tone: "off",
  };
}

/** The marker at the newest end of the fleet's timeline: clusters whose changes are not known now. */
export function fleetNewestEnd(silent: Pick<Cluster, "name" | "attachment">[], more: boolean): Marker | undefined {
  if (!silent.length) {
    return undefined;
  }
  const names = silent.slice(0, 5).map((c) => c.name);
  const rest = silent.length - names.length;
  const list = names.join(", ") + (rest > 0 || more ? `, and ${more ? "more" : `${rest} more`}` : "");
  return {
    title: "No current data from " + (silent.length === 1 && !more ? "1 cluster" : `${silent.length}${more ? "+" : ""} clusters`),
    text: `Agent disconnected: ${list}`,
    tone: "warn",
  };
}
