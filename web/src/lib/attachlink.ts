// The add wizard's states, from what the API gives: the attach link as it
// was created, and the link, the cluster and its join tokens as they are
// read since. Nothing here makes a request.

import type { AttachLink, Cluster, JoinToken } from "../api/gen/minosd.schemas";

/** The expiries the add wizard offers, in seconds; 1 h is the default. */
export const EXPIRIES: [number, string][] = [
  [900, "15 min"],
  [3600, "1 h"],
  [86400, "24 h"],
];
export const DEFAULT_EXPIRY = 3600;

/** How long after the link was fetched the wizard stops waiting quietly. */
export const NO_AGENT_AFTER_MS = 2 * 60_000;

// The address the hub gave: https, no character a shell would read.
const SAFE_URL = /^https:\/\/[A-Za-z0-9._~:/[\]@%+=-]+$/;

/** Whether the link's address can go into a command as it is. */
export function safeUrl(url: string): boolean {
  return SAFE_URL.test(url) && url.length <= 2048;
}

// ---------------------------------------------------------------- add: what the wizard shows

/**
 * Where an add stands:
 *   - unused:    the link waits for its fetch;
 *   - expired:   it expired before anything fetched it;
 *   - waiting:   it was fetched, the agent has not joined yet;
 *   - noAgent:   fetched more than two minutes ago and still no agent;
 *   - refused:   the join token the fetch issued expired unused, so the hub refuses the agent;
 *   - connected: the agent joined and reports.
 */
export type AddState = "unused" | "expired" | "waiting" | "noAgent" | "refused" | "connected";

export function addState(p: { cluster: Pick<Cluster, "attachment"> | undefined; link: Pick<AttachLink, "state" | "expiresAt" | "usedAt"> | undefined; tokens?: Pick<JoinToken, "state" | "createdAt">[]; now: number }): AddState {
  const st = p.cluster?.attachment.state;
  if (st === "connected" || st === "stale") {
    return "connected";
  }
  const l = p.link;
  if (!l) {
    return "unused";
  }
  // A claimed link is not fetched yet: a run of the attach line holds it.
  if (l.state === "active" || l.state === "claimed") {
    return p.now < Date.parse(l.expiresAt) ? "unused" : "expired";
  }
  if (l.state === "expired") {
    return "expired";
  }
  const used = l.usedAt ? Date.parse(l.usedAt) : p.now;
  // The fetch issued a join token at that moment; when it expired unused, the agent is refused.
  const issued = (p.tokens ?? []).filter((t) => Date.parse(t.createdAt) >= used - 1000);
  if (issued.length && issued.every((t) => t.state === "expired")) {
    return "refused";
  }
  return p.now - used >= NO_AGENT_AFTER_MS ? "noAgent" : "waiting";
}

/** What a create of a link answered, as the wizard says it. */
export function linkRefusal(status: number): string {
  switch (status) {
    case 409:
      return "Its agent is bound to the hub: detach it first. Detached already? The hub missed the goodbye: use minosctl attach with a join token.";
    case 422:
      return "This hub serves no attach links: use minosctl attach.";
    case 404:
      return "The hub no longer has this cluster.";
    default:
      return "";
  }
}

/** Seconds left as "00:59:47". */
export function countdown(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(Math.floor(s / 3600))}:${pad(Math.floor((s % 3600) / 60))}:${pad(s % 60)}`;
}

/**
 * Whether the agent this link let in has reported Talos versions, which it
 * reads only through Talos API access. A cluster attached to its record
 * again still has the view its last agent left: a report from before the
 * link was fetched says nothing of this agent (both times are the hub's).
 */
export function talosRead(cluster: Pick<Cluster, "attachment" | "observed"> | undefined, link: Pick<AttachLink, "usedAt"> | undefined): boolean {
  const st = cluster?.attachment.state;
  const o = cluster?.observed;
  if ((st !== "connected" && st !== "stale") || !o?.talosVersions.length) {
    return false;
  }
  return !link?.usedAt || Date.parse(o.observedAt) >= Date.parse(link.usedAt);
}

/**
 * The steps the hub can see, from what it says of the cluster, the link and
 * the join token the fetch issued. Each is true only on the hub's word:
 *   - ran:    the link was fetched (minosctl fetches it after the owner's yes);
 *   - talos:  the agent's first report carries Talos versions (talosRead);
 *   - agent:  the agent joined with the fetch's join token;
 *   - joined: the agent reports.
 */
export function stepsSeen(p: { cluster: Pick<Cluster, "attachment" | "observed"> | undefined; link: Pick<AttachLink, "state" | "usedAt"> | undefined; tokens?: Pick<JoinToken, "state" | "createdAt">[] }) {
  const st = p.cluster?.attachment.state;
  const joined = st === "connected" || st === "stale";
  const used = p.link?.state === "used";
  const since = used && p.link?.usedAt ? Date.parse(p.link.usedAt) - 1000 : Infinity;
  const enrolled = (p.tokens ?? []).some((t) => t.state === "used" && Date.parse(t.createdAt) >= since);
  return {
    ran: used || joined,
    talos: talosRead(p.cluster, p.link),
    agent: enrolled || joined,
    joined,
  };
}
