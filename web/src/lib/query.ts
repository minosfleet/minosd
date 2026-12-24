// The filter of the clusters list: what the viewer types, turned into the
// query parameters of the API. The server filters; the page never does.
//
//   stand13 eu              a search: each word found, ignoring case, in what the row shows
//   name:prod-eu-core       a cluster name (exact; several mean any of them)
//   health:degraded         health (several mean any of them)
//   agent:disconnected      the agent's link: connected, stale, disconnected, pending, detached
//   mode:manage             the agent's mode: observe, manage
//   talos:v1.14.5           clusters where a machine runs this Talos version
//   env=prod  label:team    a label selector; all of them must hold
//
// The search words travel together as q, at most 200 characters.

import { AgentMode, AttachmentState, HealthStatus, type ListClustersParams } from "../api/gen/minosd.schemas";

export type ClusterFilter = Omit<ListClustersParams, "pageSize" | "cursor" | "sort">;

export type Parsed = { params: ClusterFilter; error?: undefined } | { params?: undefined; error: string };

const healths: readonly string[] = Object.values(HealthStatus);
const agents: readonly string[] = Object.values(AttachmentState);
const modes: readonly string[] = Object.values(AgentMode);
const namePattern = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const labelPattern = /^[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?(=[A-Za-z0-9._-]{0,63})?$/;

/** The most characters of q the API takes. */
export const SEARCH_MAX = 200;

/** Puts the search words into q, or says they are too long for it. */
export function withSearch<P extends { q?: string }>(params: P, words: string[]): { params: P; error?: undefined } | { params?: undefined; error: string } {
  if (!words.length) {
    return { params };
  }
  const q = words.join(" ");
  if (q.length > SEARCH_MAX) {
    return { error: `Search is limited to ${SEARCH_MAX} characters` };
  }
  return { params: { ...params, q } };
}

/** Parses the text of the filter field. */
export function parseClusterFilter(text: string): Parsed {
  const params: ClusterFilter = {};
  const labels: string[] = [];
  const words: string[] = [];
  for (const word of text.trim().split(/\s+/).filter(Boolean)) {
    const colon = word.indexOf(":");
    const key = colon > 0 ? word.slice(0, colon) : "";
    const value = colon > 0 ? word.slice(colon + 1) : word;
    switch (key) {
      case "health":
        if (!healths.includes(value)) {
          return { error: `Invalid health. Use ${healths.join(", ")}` };
        }
        (params.health ??= []).push(value as HealthStatus);
        break;
      case "agent":
        if (!agents.includes(value)) {
          return { error: `Invalid agent. Use ${agents.join(", ")}` };
        }
        (params.attachmentState ??= []).push(value as AttachmentState);
        break;
      case "mode":
        if (!modes.includes(value)) {
          return { error: `Invalid mode. Use ${modes.join(", ")}` };
        }
        (params.mode ??= []).push(value as AgentMode);
        break;
      case "talos":
        if (!value) {
          return { error: "Enter a version after \"talos:\", for example talos:v1.14.5" };
        }
        (params.talosVersion ??= []).push(value);
        break;
      case "label":
        if (!labelPattern.test(value)) {
          return { error: `Invalid label "${value}". Use key or key=value` };
        }
        labels.push(value);
        break;
      case "name":
        if (!namePattern.test(value)) {
          return { error: `Invalid cluster name "${value}". Use lowercase letters, digits and dashes` };
        }
        (params.name ??= []).push(value);
        break;
      case "":
        if (value.includes("=") && labelPattern.test(value)) {
          labels.push(value);
        } else {
          words.push(value);
        }
        break;
      default:
        return { error: `Unknown filter "${key}:". Use health:, agent:, mode:, talos:, label:, name: or plain text` };
    }
  }
  if (labels.length) {
    params.label = labels.join(",");
  }
  return withSearch(params, words);
}
