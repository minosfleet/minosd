// How a state the agent reported is shown: its tone, and whether it is
// current or last known. Small on purpose: the frame draws a cluster's
// state, so this is part of the shell (attention.ts re-exports it).

import type { Machine } from "../api/gen/minosd.schemas";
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

/** A health status in words. */
export function healthWord(health: string | undefined): string {
  switch (health) {
    case "healthy":
      return "Healthy";
    case "degraded":
      return "Degraded";
    case "unhealthy":
      return "Unhealthy";
    default:
      return "Unknown";
  }
}

/** A machine's readiness and stage in a word: the stage says more than "Not ready" while it is not running. */
export function readyWord(m: Pick<Machine, "ready" | "stage">): string {
  return m.ready ? "Ready" : m.stage === "running" ? "Not ready" : stageWord(m.stage);
}

/** A machine's stage as it stands alone; one a later hub adds is shown as it is. */
export function stageWord(stage: string): string {
  return stage === "shuttingDown" ? "Shutting down" : stage.replace(/^./, (x) => x.toUpperCase());
}

/** An agent's state beside the word "Agent"; a state a later hub adds is shown as it is. */
export function agentState(state: string): string {
  return agentWord(state).replace(/^Agent (.)/, (_, first: string) => first.toUpperCase());
}

/** An agent's state in words that stand alone; a state a later hub adds is shown as it is. */
export function agentWord(state: string): string {
  switch (state) {
    case "pending":
      return "Waiting for agent";
    case "connected":
      return "Agent connected";
    case "stale":
      return "Agent not responding";
    case "disconnected":
      return "Agent disconnected";
    case "detached":
      return "Detached";
    default:
      return state;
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
 * "last updated 4m ago" for something the agent reported at `at`, when its
 * cluster is not connected; undefined while it is, and the value is current.
 */
export function lastKnown(state: string, at: string | undefined, now: number): string | undefined {
  // A live agent is shown live only while the console's own stream is open.
  if (isLive(state) && streamLostAt() === undefined) {
    return undefined;
  }
  return at ? `last updated ${ago(at, now)} ago` : "out of date";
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
  return mode === "manage" ? "On" : mode === "observe" ? "Off" : mode;
}
