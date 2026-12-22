// How a state the agent reported is shown: its tone, and whether it is
// current or last known. Small on purpose: the frame draws a cluster's
// state, so this is part of the shell (attention.ts re-exports it).

import { streamLostAt } from "./stream";
import { ago } from "./format";

export type Tone = "crit" | "warn" | "acc" | "off";

/** How a health status is shown: its tone and its word. */
export function healthTone(health: string | undefined): Tone | "ok" {
  switch (health) {
    case "healthy":
      return "ok";
    case "degraded":
      return "warn";
    case "unhealthy":
      return "crit";
    default:
      return "off";
  }
}

/** How an agent's state is shown. */
export function agentTone(state: string): Tone | "ok" {
  switch (state) {
    case "connected":
      // Grey while the console's own stream is lost: connected is then last known.
      return streamLostAt() === undefined ? "ok" : "off";
    case "stale":
      return "warn";
    case "disconnected":
      return "crit";
    default:
      return "off";
  }
}

/**
 * Whether what the agent reported is current: only while its cluster is
 * connected. In any other state health, readiness, stages and versions are
 * what the agent last reported, and are shown grey as last known.
 */
export function isLive(state: string): boolean {
  return state === "connected";
}

/**
 * The state what the agent reported is judged by: "cannotRead" for an agent
 * that talks to the hub and said it cannot read its cluster (its last view
 * is then last known, not current), the attachment's state otherwise.
 */
export function viewState(a: { state: string; readFailure?: unknown }): string {
  return a.readFailure && (a.state === "connected" || a.state === "stale") ? "cannotRead" : a.state;
}

/**
 * "last known, 4m ago" for something the agent reported at `at`, when its
 * cluster is not connected; undefined while it is, and the value is current.
 */
export function lastKnown(state: string, at: string | undefined, now: number): string | undefined {
  // A live agent is shown live only while the console's own stream is open.
  if (isLive(state) && streamLostAt() === undefined) {
    return undefined;
  }
  return at ? `last known, ${ago(at, now)} ago` : "last known";
}

/** How a machine's readiness and stage are shown. */
export function machineTone(m: { ready: boolean; stage: string }): Tone | "ok" {
  if (m.ready) {
    return "ok";
  }
  return m.stage === "running" ? "crit" : "warn";
}

/** The agent's mode in a word; one this interface does not know as the hub gives it. */
export function modeWord(mode: string): string {
  return mode === "manage" ? "Manage" : mode === "observe" ? "Observe" : mode;
}
