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
  notRead: { what: "the agent cannot read the machine", next: "Check that the machine answers; its page says when it was last seen." },
  notJudged: { what: "this agent cannot build this configuration for the machine", next: "Update the agent. If it is current, undo the last change of the configuration.", agent: true },
  tooLarge: { what: "the configuration has more fields than a report holds", next: "Take fields out that no machine needs." },
  intentRefused: { what: "the agent refuses this version of the configuration", next: "Update the agent: it may be older than the hub.", agent: true },
  reportRefused: { what: "the hub refused what the agent reported", next: "Update the agent. If it is current, undo the last change of the configuration.", agent: true },
  secretElsewhere: { what: "a secret of the machine is also written where Talos does not hide it", next: "Remove the copy from the machine, for example from its files or its environment." },
  notSaid: { what: "the agent does not say why", next: "Update the agent: a newer one says it.", agent: true },
};

/** The words of a reason; one this interface does not know is shown by the hub's name for it. */
export function whyNot(reason: string): Why {
  return words[reason as IntentNotComparedReason] ?? { what: `the agent gave a reason this console does not know (${reason})`, next: "Look at the agent's log." };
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
