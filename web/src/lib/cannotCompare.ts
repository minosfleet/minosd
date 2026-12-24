// Why a machine cannot be compared with its cluster's configuration, in
// words, and what the owner can do: read from the machine's report. The rule
// for "waiting does not help" is the hub's own (intent.cannotCompare).

import type { IntentNotComparedReason, IntentReport } from "../api/gen/minosd.schemas";

/** How long a machine that is not read, or not compared without a reason, is waited for: longer than a reboot or one machine's upgrade. */
const PASSES_MS = 10 * 60 * 1000;

/** Whether waiting for the agent's next comparison of the machine does not help. */
export function cannotCompare(r: IntentReport | undefined, now: number): boolean {
  const n = r?.comparison === "none" ? r.notCompared : undefined;
  if (!n || n.reason === "nothingReaches") {
    return false;
  }
  return (n.reason !== "notRead" && n.reason !== "notSaid") || now - Date.parse(n.since) >= PASSES_MS;
}

export interface Why {
  /** Why, as a clause after the machines' names. */
  what: string;
  /** The next step. */
  next: string;
  /** The step is an update of the agent. */
  agent?: boolean;
}

const words: Partial<Record<IntentNotComparedReason, Why>> = {
  notRead: { what: "the machine or a control plane couldn't be read", next: "Check that the machine and the control planes are running and reachable." },
  notJudged: { what: "the agent can't build this configuration", next: "Update the agent. If it is up to date, revert the last configuration change.", agent: true },
  tooLarge: { what: "the configuration has too many fields", next: "Remove fields that no machine needs." },
  intentRefused: { what: "the agent doesn't support this version of the configuration", next: "Update the agent.", agent: true },
  reportRefused: { what: "the comparison result is invalid", next: "Update the agent. If it is up to date, revert the last configuration change.", agent: true },
  secretElsewhere: { what: "a machine secret is also stored in a field Talos doesn't redact", next: "Remove the copy, for example from machine files or environment variables." },
  notSaid: { what: "unknown reason", next: "Update the agent to see the reason.", agent: true },
};

/** The words of a reason; one this interface does not know is shown by the hub's name for it. */
export function whyNot(reason: string): Why {
  return words[reason as IntentNotComparedReason] ?? { what: `unknown reason (${reason})`, next: "Check the agent log." };
}

/** The machines that cannot be compared, by reason, those of the longest first; since is the first time one of them was. */
export function byReason(reports: readonly IntentReport[], now: number): { reason: string; why: Why; since: string; machines: IntentReport[] }[] {
  const out = new Map<string, { reason: string; why: Why; since: string; machines: IntentReport[] }>();
  for (const r of reports) {
    if (!r.notCompared || !cannotCompare(r, now)) {
      continue;
    }
    const { reason, since } = r.notCompared;
    const g = out.get(reason) ?? { reason, why: whyNot(reason), since, machines: [] };
    out.set(reason, g);
    g.machines.push(r);
    if (Date.parse(since) < Date.parse(g.since)) {
      g.since = since;
    }
  }
  return [...out.values()].sort((a, b) => Date.parse(a.since) - Date.parse(b.since) || a.reason.localeCompare(b.reason));
}
