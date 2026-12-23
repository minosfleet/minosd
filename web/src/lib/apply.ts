// The words of applying a cluster's intent: how a machine stands in a
// rollout and why, why a request ended and what to do next, and which rule
// refused a request (409). The enums of the contract are open: a value this
// interface does not know is shown by its own word, never dropped.

import type { ApplyRequest, ApplyRequestReason, ApplyRequestState, MachineApplyProgress, MachineApplyReason, MachineApplyState, MachineApplyStep } from "../api/gen/minosd.schemas";

export { AT_ONCE, batchSize, blocked, canOperate, conflictWords, failure, isOpen, metadataOnly, rolloutEstimate, stoppedOn, WINDOW, type AtOnce } from "./applyStart";

const machineStates: Record<string, [string, string]> = {
  pending: ["off", "pending"],
  applying: ["acc", "applying"],
  confirmed: ["ok", "confirmed"],
  rolledBack: ["warn", "rolled back"],
  refused: ["warn", "refused"],
  skipped: ["off", "skipped"],
  failed: ["crit", "failed"],
  notChosen: ["off", "not chosen"],
};

/**
 * A machine's state as a tone and a word; refused with noChange is "no change": it met the intent
 * already; skipped because the rollout stopped before it is "not reached": it was not touched.
 */
export function machineWord(state: MachineApplyState | string, reason?: MachineApplyReason | string): [string, string] {
  if (state === "refused" && reason === "noChange") {
    return ["ok", "no change"];
  }
  if (state === "skipped" && reason === "halted") {
    return ["off", "not reached"];
  }
  return machineStates[state] ?? ["off", state];
}

const machineReasons: Record<string, string> = {
  lineNotManaged: "Runs a Talos line the agent does not manage (only 1.13 and 1.14).",
  configUnreadable: "The agent could not read its configuration.",
  configTooLarge: "Its configuration is larger than the agent reads.",
  redactionMarker: "Its configuration holds Talos's REDACTED text: applying would write it over keys.",
  notJudged: "The intent cannot be compared on this machine.",
  intentInvalid: "The intent is invalid on this machine.",
  noChange: "Already meets the intent: passed over.",
  fieldNotLive: "Changes a field the agent may not change on a running machine.",
  warningNotAcknowledged: "Carries a warning the request did not acknowledge.",
  taintOnWorker: "Sets or changes a taint on a worker, which Talos cannot write: nothing changed. Use kubectl, or a control-plane layer.",
  fieldDeniedByTalos: "Sets an argument Talos refuses.",
  fieldLocksOut: "Would cut you or the agent off, or change the cluster's identity.",
  secretField: "Changes a value Talos counts as a secret.",
  resultNotMatched: "The result would not meet every path of the intent.",
  documentNotShown: "Would add or remove a document the comparison did not show: nothing changed.",
  keptValueMoved: "A value the machine keeps is in a list item the text moves: nothing changed. Keep the item as the machine has it.",
  changedSinceCompared: "Changed since the comparison the request was judged on: nothing changed. Make a new request after the next comparison.",
  changedSinceShown: "Changed since the read its preview showed: nothing changed. Read the machines again, look, then apply.",
  tryPending: "An earlier try is not kept or ended yet.",
  gracePeriodTooLong: "The control planes give nodes more than 10 minutes before marking them not Ready.",
  notHealthyBefore: "Did not pass its checks before the change.",
  changedSincePatched: "Its configuration changed while the change was prepared.",
  eventNotWritten: "The agent could not record the step as an Event.",
  applyLocked: "Another apply held the machine.",
  talosRefused: "Talos refused the change; the machine kept its configuration.",
  unreachable: "The machine or its configuration could not be read.",
  unexpected: "Something the agent cannot judge.",
  gatesFailed: "Failed its checks within its try window; Talos took the change back.",
  windowExpired: "Its try window ended before it was kept; Talos took the change back.",
  confirmFailed: "Keeping the change failed; Talos took it back.",
  answerLost: "Talos's answer was lost; the machine was seen on its configuration from before.",
  rollbackNotSeen: "Not seen back on its configuration from before. Check it with talosctl.",
  overwritten: "Holds neither the new configuration nor the one from before: changed by someone else.",
  readBackFailed: "Could not be read back after it was kept.",
  halted: "Not reached: the rollout stopped before it.",
  controlPlanesUnhealthy: "Not reached: a control plane no longer passes its checks.",
  previousUnhealthy: "Not reached: the machine before it no longer passes its checks.",
  labelsUnknown: "Its node labels could not be read, so its layers are unknown.",
};

/**
 * The reasons that say how a try ended. Any other one, on a machine rolled back, is why a session that
 * took the request over did not try it again.
 */
const triedReasons = new Set(["gatesFailed", "windowExpired", "confirmFailed", "answerLost", "previousUnhealthy", "overwritten", "readBackFailed", "unexpected"]);

/**
 * Why a machine is in its state, in plain words; "" when there is nothing to say. canceled says that
 * someone canceled the request, "changed" that a save of the configuration stopped it: a run called
 * off otherwise (the agent lost the hub or its Lease, the hub stopped following it, ...) ends with the same reason. A machine called off before it was known
 * whether its try took may never have changed: only what it holds now is said. A machine an earlier
 * session of the agent left under its try was reached, whatever stopped the rollout after that.
 */
export function machineWhy(state: MachineApplyState | string, reason?: MachineApplyReason | string, canceled: boolean | "changed" = true): string {
  if (reason === "canceled" && canceled === "changed") {
    switch (state) {
      case "rolledBack":
        return "Stopped after its try was sent: the configuration was changed while it ran. The machine holds its earlier configuration.";
      case "refused":
        return "Stopped before the change was sent: the configuration was changed while it ran.";
      case "skipped":
        return "Not reached: the configuration was changed while the rollout ran.";
    }
  }
  if (reason === "canceled") {
    switch (state) {
      case "rolledBack":
        return canceled
          ? "Canceled after its try was sent; the machine holds its earlier configuration."
          : "Called off after its try was sent, without a cancel; the agent's log says why. The machine holds its earlier configuration.";
      case "refused":
        return canceled ? "Canceled before the change was sent." : "Called off before the change was sent, without a cancel; the agent's log says why.";
      case "skipped":
        return canceled ? "Not reached: canceled." : "Not reached: called off without a cancel; the agent's log says why.";
      case "failed":
        return "The agent stopped while sending. Check it with talosctl.";
    }
  }
  if (state === "applying") {
    return "Under Talos's try: kept if it passes its checks.";
  }
  if (!reason) {
    return "";
  }
  if (reason === "labelsUnknown") {
    const more = state === "failed" ? "Its try was sent before that: it may hold the change. Check it with talosctl." : "Nothing changed.";
    return `${machineReasons[reason]} ${more}`;
  }
  if (reason === "controlPlanesUnhealthy" && state === "rolledBack") {
    return "A control plane does not pass its checks, so the change was not kept; the machine holds its earlier configuration.";
  }
  if (state === "rolledBack" && !triedReasons.has(reason)) {
    return `Talos took its try back while the agent changed sessions. It was not tried again: ${machineReasons[reason] ?? `reason ${reason}.`}`;
  }
  return machineReasons[reason] ?? `Reason: ${reason}.`;
}

/** When the window of a machine's last try ends, as an ISO time; undefined when no try was sent. */
export function windowEnds(m: { steps?: readonly MachineApplyStep[] }): string | undefined {
  const sent = [...(m.steps ?? [])].reverse().find((s) => s.step === "sentTry" && s.outcome === "done");
  const from = sent ? Date.parse(sent.at) : NaN;
  if (!sent?.seconds || Number.isNaN(from)) {
    return undefined;
  }
  return new Date(from + sent.seconds * 1000).toISOString();
}

/** How the machines of a request add up: "1 confirmed, 1 rolled back, 3 skipped". */
export function tally(ms: readonly MachineApplyProgress[]): string {
  const n = new Map<string, number>();
  for (const m of ms) {
    const w = machineWord(m.state, m.reason)[1];
    n.set(w, (n.get(w) ?? 0) + 1);
  }
  const order = ["confirmed", "no change", "applying", "rolled back", "refused", "failed", "pending", "skipped", "not reached", "not chosen"];
  const words = [...order.filter((w) => n.has(w)), ...[...n.keys()].filter((w) => !order.includes(w))];
  return words.map((w) => `${n.get(w)} ${w}`).join(", ");
}

const requestStates: Record<string, [string, string]> = {
  pending: ["off", "pending"],
  sent: ["acc", "sent"],
  running: ["acc", "running"],
  done: ["ok", "done"],
  failed: ["crit", "failed"],
  canceled: ["off", "canceled"],
};

/** A request's state as a tone and a word. */
export function requestWord(state: ApplyRequestState | string): [string, string] {
  return requestStates[state] ?? ["off", state];
}

const requestReasons: Record<string, [string, string]> = {
  machineNotConfirmed: ["A machine was not kept.", "See the machine below."],
  unreachable: ["The agent could not reach the Talos API.", "Check the agent's Talos access on the Attachment tab."],
  membersUnknown: ["The agent could not list the machines whole, or a layer's keys no longer name their machine.", "See the cluster's conditions; check that each layer by keys matches one machine, then apply again."],
  tooManyMachines: ["More machines than one rollout takes (256).", "Not possible in this release."],
  busy: ["Another rollout runs in the agent.", "Wait for it, then apply again."],
  unexpected: ["The agent stopped for a reason it cannot judge.", "Read the agent's Events, then apply again."],
  intentChanged: ["The intent changed after the request.", "Apply the new version."],
  intentRefused: ["This hub refuses the stored intent.", "Correct it, or the description's files, then apply."],
  intentUnreadable: ["The agent could not read the intent.", "Save the intent again, then apply."],
  agentObserves: ["The agent switched to observe.", "Switch it to manage in the cluster."],
  notTaken: ["The agent did not take it within 10 min. Nothing changed.", "Check that the agent runs and is connected."],
  agentLost: ["No word from the agent for 10 min.", "Check the agent and the machines."],
  canceled: ["Canceled.", ""],
  chosenMachineGone: ["A chosen machine left the cluster. Nothing changed.", "Choose the machines again."],
  agentCannotChoose: ["The agent has not said it takes chosen machines.", "Update the agent, or restart its pod after a hub upgrade."],
  agentCannotLayer: ["The agent has not said it takes these layers.", "Update the agent, or restart its pod after a hub upgrade."],
  machineLayerUnresolved: [
    "A layer reaches no machine now: its machine left, its keys match none or several, its machine is of another role than the layer gives, or the agent must be updated. Nothing changed.",
    "The layer's line on Configuration says which. On a cluster with a description, correct the description file and push it.",
  ],
  agentCannotRemove: ["The agent has not said it takes removals.", "Update the agent, or restart its pod after a hub upgrade."],
  agentCannotBatch: ["The agent has not said it takes workers in batches. Nothing changed.", "Update the agent, or apply one at a time."],
  agentCannotCheckReads: ["The agent has not said it checks machines against the read you were shown. Nothing changed.", "Update the agent, or restart its pod after a hub upgrade."],
};

/** Why a request ended, and what to do next. */
export function requestWhy(reason: ApplyRequestReason | string | undefined): [string, string] {
  if (!reason) {
    return ["", ""];
  }
  return requestReasons[reason] ?? [`Ended: ${reason}.`, ""];
}

/** What called a request's run off, for machineWhy. */
export function calledOffBy(r: Pick<ApplyRequest, "cancelRequested" | "reason">): boolean | "changed" {
  return r.cancelRequested || (r.reason === "intentChanged" ? "changed" : false);
}

/** The machine under its try now, if any. */
export function underTry(ms: readonly MachineApplyProgress[]): MachineApplyProgress | undefined {
  return ms.find((m) => m.state === "applying");
}

/** Seconds a machine has been under its try, from when its step began, by the agent's clock. */
export function underFor(startedAt: string | undefined, now: number): number {
  const t = startedAt ? Date.parse(startedAt) : NaN;
  return Number.isNaN(t) ? 0 : Math.max(0, Math.floor((now - t) / 1000));
}

/** Seconds as "1:42". */
export function clock(s: number): string {
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/**
 * Machines in the order they ran: those the agent began, by when it began them; then the rest in the order of its report. The agent's report
 * keeps its own list's order, which is not always the order it took them in (a machine put off to the end, a run of chosen machines).
 */
export function ranOrder<T>(ms: readonly T[], startedAt: (m: T) => string | undefined): T[] {
  const at = (m: T) => Date.parse(startedAt(m) ?? "");
  const began = ms.filter((m) => !Number.isNaN(at(m)));
  const rest = ms.filter((m) => Number.isNaN(at(m)));
  return [...began.sort((a, b) => at(a) - at(b)), ...rest];
}

/** How long a request took, as "3 min 35 s" or "8 s"; "" without both ends. */
export function took(from: string | undefined, to: string | undefined): string {
  if (!from || !to) {
    return "";
  }
  const s = Math.max(0, Math.round((Date.parse(to) - Date.parse(from)) / 1000));
  return s < 60 ? `${s} s` : `${Math.floor(s / 60)} min ${s % 60} s`;
}

/** An instant as its time of day, "09:31:04", in UTC. */
export function hms(iso: string | undefined): string {
  const t = iso ? Date.parse(iso) : NaN;
  return Number.isNaN(t) ? "–" : new Date(t).toISOString().slice(11, 19);
}

/** A word for a shell, quoted when it holds anything but the characters of a plain context name. */
export function shellWord(w: string): string {
  return /^[A-Za-z0-9@%+=:,./_-]+$/.test(w) ? w : `'${w.replace(/'/g, "'\\''")}'`;
}

/**
 * The agent's Events in the cluster, newest last. The agent writes them about its Deployment with
 * the reasons Apply<State> (ApplyRefused, ApplySkipped, ...) and a message that begins
 * "minosd-agent apply:" (internal/agent/apply/events.go, which scripts/events-command.test.ts
 * reads). A field selector compares whole reasons, so the command filters by name instead.
 */
export function eventsCommand(context: string): string {
  return `kubectl --context ${shellWord(context)} -n minosd-system get events --sort-by=.lastTimestamp | grep minosd-agent`;
}

/**
 * A step of a machine's log as a tone and the icon of its mark: a tick done, a cross failed, an
 * arrow back for a rollback seen, a dash for anything else. The marks are drawn, not typed: a text
 * glyph sits where the system font puts it, off the middle of its circle.
 */
export function stepMark(s: Pick<MachineApplyStep, "step" | "outcome">): [string, "tick" | "x" | "rotate-ccw" | "minus"] {
  if (s.step === "rolledBack" && s.outcome === "done") {
    return ["warn", "rotate-ccw"];
  }
  switch (s.outcome) {
    case "done":
      return ["ok", "tick"];
    case "failed":
      return ["crit", "x"];
  }
  return ["off", "minus"];
}

/** A health gate that did not pass, in words: with the machine it read, when it names one. */
export function gateText(gate: string, machine: string | undefined, host: (addr: string) => string): string {
  const g = gateWords[gate] ?? gate;
  return machine ? `${host(machine)} ${g}` : g;
}

const gateWords: Record<string, string> = {
  machineUnreachable: "did not answer",
  machineNotRunning: "not in its running stage",
  machineNotReady: "not ready",
  kubeletNotReady: "kubelet NotReady",
  kubeletUnhealthy: "kubelet not healthy",
  etcdUnhealthy: "etcd not healthy",
  etcdMembersWrong: "etcd members not one per control plane",
  etcdMemberUnhealthy: "etcd member not healthy",
  apiServerNotReady: "API server not Ready",
  staticPodNotRestarted: "a restarted pod not Ready again",
  kubernetesApiRefused: "the Kubernetes API did not answer the agent",
  nodeNotShown: "its node did not show the change",
  newConnectionRefused: "a new connection to Talos or the kubelet refused",
  machinesNotListed: "the agent no longer listed every machine",
};

/** Each step's words when done, and otherwise. */
const stepWords: Record<string, [string, string]> = {
  planned: ["Judged before any machine changed", "Judged before any machine changed"],
  checksBefore: ["Checks before: healthy", "Checks before"],
  readConfig: ["Read the machine's configuration", "Reading its configuration"],
  built: ["Built the change", "Building the change"],
  readAgain: ["Read it again: unchanged", "Reading it again"],
  sentTry: ["Sent in try mode", "Try"],
  settled: ["Waited for the machine to settle", "Waiting to settle"],
  nodeShows: ["Its node shows the change", "Waiting for its node to show the change"],
  checksAfter: ["Checks after: healthy", "Checks after"],
  kept: ["Kept, and read back equal", "Keeping it"],
  rolledBack: ["The machine runs its earlier configuration", "Not seen back on its earlier configuration"],
};

/**
 * A step of a machine's log in words: the step, the gate that failed and the machine it read, the
 * try's window or the wait, the reason. Only the agent's own words: no value, no text of Talos. A
 * step or gate this interface does not know is shown by its own word. canceled says that someone
 * canceled the request; a step that failed as canceled without it was called off.
 */
export function stepText(s: MachineApplyStep, host: (addr: string) => string, canceled = true): string {
  if (s.step === "planned" && s.reason === "noChange") {
    return "Already meets the intent: passed over";
  }
  const [done, other] = stepWords[s.step] ?? [s.step, s.step];
  let t = s.outcome === "done" ? done : other;
  if (s.step === "sentTry" && s.seconds) {
    t += ` (Talos takes it back after ${s.seconds} s)`;
  }
  if ((s.step === "settled" || s.step === "nodeShows") && s.seconds) {
    t += ` ${s.seconds} s`;
  }
  if (s.step === "built") {
    const ps = (s.paths ?? []).map((p) => (p.document === "v1alpha1" ? p.path : `${p.document} ${p.path}`));
    const more = s.pathsLeftOut ?? 0;
    const n = ps.length + more;
    if (n > 0) {
      t += `: ${n} path${n === 1 ? "" : "s"}${ps.length ? ` (${ps.join(", ")}${more ? ", …" : ""})` : ""}`;
    }
  }
  if (s.gate) {
    t += `: ${gateText(s.gate, s.gateMachine, host)}`;
  }
  if (s.outcome === "failed" && s.reason === "canceled" && !s.gate && s.step !== "rolledBack") {
    t += canceled ? ": canceled" : ": called off without a cancel";
  } else if (s.outcome === "failed" && s.reason && !s.gate && s.step !== "rolledBack") {
    t += `: ${machineReasons[s.reason] ?? s.reason}`;
  } else if (s.outcome === "skipped") {
    t += ": not done";
  }
  return t;
}

/**
 * The command for the agent's log lines of one request, from every pod of the agent: the lines that
 * say why a run was called off name the request, not a machine.
 */
export function runLogCommand(context: string, request: string): string {
  return `kubectl --context ${shellWord(context)} -n minosd-system logs -l app.kubernetes.io/name=minosd-agent --prefix --tail=-1 | grep -F '"request":"${request}"'`;
}

/** The command for the agent's log in the cluster, for one machine. */
export function agentLogCommand(context: string, machine: string): string {
  return `kubectl --context ${shellWord(context)} -n minosd-system logs deploy/minosd-agent | grep -F '"machine":"${machine}"'`;
}

