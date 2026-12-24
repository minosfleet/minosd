// The words of applying a cluster's intent: how a machine stands in a
// rollout and why, why a request ended and what to do next, and which rule
// refused a request (409). The enums of the contract are open: a value this
// interface does not know is shown by its own word, never dropped.

import type { ApplyRequest, ApplyRequestReason, ApplyRequestState, MachineApplyProgress, MachineApplyReason, MachineApplyState, MachineApplyStep } from "../api/gen/minosd.schemas";

export { AT_ONCE, batchSize, blocked, canOperate, conflictWords, failure, isOpen, metadataOnly, rolloutEstimate, stoppedOn, WINDOW, type AtOnce } from "./applyStart";

const machineStates: Record<string, [string, string]> = {
  pending: ["off", "Pending"],
  applying: ["acc", "Applying"],
  confirmed: ["ok", "Applied"],
  rolledBack: ["warn", "Rolled back"],
  refused: ["warn", "Not applied"],
  skipped: ["off", "Not started"],
  failed: ["crit", "Failed"],
  notChosen: ["off", "Not selected"],
};

/**
 * A machine's state as a tone and a word; refused with noChange is "No changes": it met the intent
 * already.
 */
export function machineWord(state: MachineApplyState | string, reason?: MachineApplyReason | string): [string, string] {
  if (state === "refused" && reason === "noChange") {
    return ["ok", "No changes"];
  }
  return machineStates[state] ?? ["off", state];
}

const machineReasons: Record<string, string> = {
  lineNotManaged: "Talos version not supported (only 1.13 and 1.14).",
  configUnreadable: "Couldn't read the machine configuration.",
  configTooLarge: "The machine configuration is too large.",
  redactionMarker: "The machine configuration contains REDACTED placeholders; applying would overwrite keys with them.",
  notJudged: "Couldn't compare the configuration on this machine.",
  intentInvalid: "The configuration is invalid for this machine.",
  noChange: "",
  fieldNotLive: "Changes a field minosd can't change on a running machine.",
  warningNotAcknowledged: "The change has a warning that was not acknowledged.",
  taintOnWorker: "Talos can't change taints on workers. Use kubectl, or target control planes only.",
  fieldDeniedByTalos: "Sets an argument Talos doesn't allow.",
  fieldLocksOut: "Would cut you or the agent off, or change the cluster's identity.",
  secretField: "Changes a field Talos treats as a secret.",
  resultNotMatched: "The result would not match the configuration.",
  documentNotShown: "Would add or remove a document that was not in the comparison.",
  keptValueMoved: "The configuration moves a list item that holds a value kept on the machine. Leave that item in place.",
  changedSinceCompared: "The machine changed after the last comparison. Apply again after the next one.",
  changedSinceShown: "The machine changed after the preview. Apply again.",
  tryPending: "An earlier change on this machine is not confirmed or rolled back yet.",
  gracePeriodTooLong: "The controller manager's node monitor period or grace period is longer than 10 min.",
  notHealthyBefore: "Health checks failed before the change.",
  changedSincePatched: "The machine configuration changed during the apply. Apply again.",
  eventNotWritten: "The agent couldn't create a Kubernetes event.",
  applyLocked: "Another apply was running on the machine.",
  talosRefused: "Talos rejected the change.",
  unreachable: "Couldn't read the machine or its configuration.",
  unexpected: "Unexpected error. Check the agent log.",
  gatesFailed: "Health checks failed.",
  windowExpired: "The change was not confirmed in time.",
  confirmFailed: "Couldn't confirm the change.",
  answerLost: "No response from Talos. The machine runs its previous configuration.",
  rollbackNotSeen: "Rollback not verified. Check the machine with talosctl.",
  overwritten: "Changed outside minosd during the apply.",
  readBackFailed: "The change was confirmed, but the configuration couldn't be read back.",
  halted: "The apply stopped before this machine.",
  controlPlanesUnhealthy: "A control plane is failing health checks.",
  previousUnhealthy: "The previous machine is failing health checks.",
  labelsUnknown: "Couldn't read node labels, so the patches for this machine are unknown.",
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
        return "The configuration in minosd changed during the apply.";
      case "refused":
        return "The configuration in minosd changed during the apply.";
      case "skipped":
        return "The configuration in minosd changed during the apply.";
    }
  }
  if (reason === "canceled") {
    switch (state) {
      case "rolledBack":
        return canceled
          ? "Canceled during the change."
          : "The agent stopped the apply. Check the agent log.";
      case "refused":
        return canceled ? "Canceled before the change." : "The agent stopped the apply. Check the agent log.";
      case "skipped":
        return canceled ? "Canceled." : "The agent stopped the apply. Check the agent log.";
      case "failed":
        return "The agent stopped while sending the change. Check the machine with talosctl.";
    }
  }
  if (state === "applying") {
    return "Rolls back automatically if health checks fail.";
  }
  if (!reason) {
    return "";
  }
  if (reason === "labelsUnknown") {
    return state === "failed" ? `${machineReasons[reason]} The change may already be in effect. Check the machine with talosctl.` : (machineReasons[reason] ?? "");
  }
  if (reason === "controlPlanesUnhealthy" && state === "rolledBack") {
    return "A control plane is failing health checks.";
  }
  if (state === "rolledBack" && !triedReasons.has(reason)) {
    return `Rolled back while the agent reconnected, and not retried. ${machineReasons[reason] ?? `Unknown reason: ${reason}.`}`;
  }
  return machineReasons[reason] ?? `Unknown reason: ${reason}.`;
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

const lower = (w: string) => w.charAt(0).toLowerCase() + w.slice(1);

/** How the machines of a request add up: "1 applied, 1 rolled back, 3 not started". */
export function tally(ms: readonly MachineApplyProgress[]): string {
  const n = new Map<string, number>();
  for (const m of ms) {
    const w = m.state === "refused" && m.reason === "noChange" ? "unchanged" : lower(machineWord(m.state, m.reason)[1]);
    n.set(w, (n.get(w) ?? 0) + 1);
  }
  const order = ["applied", "unchanged", "applying", "rolled back", "not applied", "failed", "pending", "not started", "not selected"];
  const words = [...order.filter((w) => n.has(w)), ...[...n.keys()].filter((w) => !order.includes(w))];
  return words.map((w) => `${n.get(w)} ${w}`).join(", ");
}

const requestStates: Record<string, [string, string]> = {
  pending: ["off", "Pending"],
  sent: ["acc", "Starting"],
  running: ["acc", "In progress"],
  done: ["ok", "Completed"],
  failed: ["crit", "Failed"],
  canceled: ["off", "Canceled"],
};

/** A request's state as a tone and a word. */
export function requestWord(state: ApplyRequestState | string): [string, string] {
  return requestStates[state] ?? ["off", state];
}

const requestReasons: Record<string, [string, string]> = {
  machineNotConfirmed: ["Stopped because a machine was not updated.", ""],
  unreachable: ["The agent couldn't reach the Talos API.", "Check Talos access on the Agent page."],
  membersUnknown: ["Couldn't list all machines, or a patch no longer matches its machine.", "Check the cluster conditions and the patch targets, then apply again."],
  tooManyMachines: ["The cluster has more machines than an apply supports (256).", "Not supported in this release."],
  busy: ["Another operation is running in the cluster.", "Wait for it to finish, then apply again."],
  unexpected: ["The agent stopped on an unexpected error.", "Check the agent events, then apply again."],
  intentChanged: ["The configuration changed after the apply started.", "Apply the new version."],
  intentRefused: ["The saved configuration is invalid.", "Fix it on the Configuration page or in Git, then apply again."],
  intentUnreadable: ["The agent couldn't read the configuration.", "Save the configuration again, then apply."],
  agentObserves: ["Management was turned off.", "Turn on management on the Agent page."],
  notTaken: ["The agent didn't respond within 10 min. Nothing changed.", "Check that the agent is connected."],
  agentLost: ["No response from the agent for 10 min.", "Check the agent and the machines."],
  canceled: ["Canceled.", ""],
  chosenMachineGone: ["A selected machine is no longer in the cluster. Nothing changed.", "Select the machines again."],
  agentCannotChoose: ["The agent doesn't support applying to selected machines.", "Update the agent, or restart its pod after a minosd upgrade."],
  agentCannotLayer: ["The agent doesn't support these patch targets.", "Update the agent, or restart its pod after a minosd upgrade."],
  machineLayerUnresolved: [
    "A patch doesn't match its machine. Nothing changed.",
    "Check the patch targets on the Configuration page, or in the configuration files if the cluster is managed by files.",
  ],
  agentCannotRemove: ["The agent doesn't support removing fields.", "Update the agent, or restart its pod after a minosd upgrade."],
  agentCannotBatch: ["The agent doesn't support updating several workers at once. Nothing changed.", "Update the agent, or set workers at once to 1."],
  agentCannotCheckReads: ["The agent can't verify machines against the preview. Nothing changed.", "Update the agent, or restart its pod after a minosd upgrade."],
};

/** Why a request ended, and what to do next. */
export function requestWhy(reason: ApplyRequestReason | string | undefined): [string, string] {
  if (!reason) {
    return ["", ""];
  }
  return requestReasons[reason] ?? [`Unknown reason: ${reason}.`, ""];
}

/** What called a request's run off, for machineWhy. */
export function calledOffBy(r: Pick<ApplyRequest, "cancelRequested" | "reason">): boolean | "changed" {
  return r.cancelRequested || (r.reason === "intentChanged" ? "changed" : false);
}

/** The machine under its try now, if any. */
export function underTry(ms: readonly MachineApplyProgress[]): MachineApplyProgress | undefined {
  return ms.find((m) => m.state === "applying");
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
  machineUnreachable: "unreachable",
  machineNotRunning: "not in the running stage",
  machineNotReady: "not ready",
  kubeletNotReady: "Kubernetes node not ready",
  kubeletUnhealthy: "kubelet not healthy",
  etcdUnhealthy: "etcd not healthy",
  etcdMembersWrong: "etcd members don't match control planes",
  etcdMemberUnhealthy: "etcd member not healthy",
  apiServerNotReady: "API server not ready",
  staticPodNotRestarted: "static pod not ready after restart",
  kubernetesApiRefused: "Kubernetes API not responding",
  nodeNotShown: "node not updated",
  newConnectionRefused: "can't open new connections to Talos or the kubelet",
  machinesNotListed: "some machines are missing from the member list",
};

/** Each step's words when done, and otherwise. */
const stepWords: Record<string, [string, string]> = {
  planned: ["Pre-check", "Pre-check"],
  checksBefore: ["Health checks before the change: passed", "Health checks before the change"],
  readConfig: ["Configuration read", "Reading configuration"],
  built: ["Change prepared", "Preparing the change"],
  readAgain: ["Configuration unchanged since read", "Checking for new changes"],
  sentTry: ["Change sent with automatic rollback", "Sending the change"],
  settled: ["Stabilization wait", "Waiting for the machine to stabilize"],
  nodeShows: ["Node updated", "Waiting for the node to update"],
  checksAfter: ["Health checks after the change: passed", "Health checks after the change"],
  kept: ["Change confirmed and verified", "Confirming the change"],
  rolledBack: ["Rolled back to the previous configuration", "Rollback not verified"],
};

/**
 * A step of a machine's log in words: the step, the gate that failed and the machine it read, the
 * try's window or the wait, the reason. Only the agent's own words: no value, no text of Talos. A
 * step or gate this interface does not know is shown by its own word. canceled says that someone
 * canceled the request; a step that failed as canceled without it was called off.
 */
export function stepText(s: MachineApplyStep, host: (addr: string) => string, canceled = true): string {
  if (s.step === "planned" && s.reason === "noChange") {
    return "No changes";
  }
  const [done, other] = stepWords[s.step] ?? [s.step, s.step];
  let t = s.outcome === "done" ? done : other;
  if (s.step === "sentTry" && s.seconds) {
    t += ` (rolls back after ${s.seconds} s unless confirmed)`;
  }
  if ((s.step === "settled" || s.step === "nodeShows") && s.seconds) {
    t += ` (${s.seconds} s)`;
  }
  if (s.step === "built") {
    const ps = (s.paths ?? []).map((p) => (p.document === "v1alpha1" ? p.path : `${p.document} ${p.path}`));
    const more = s.pathsLeftOut ?? 0;
    const n = ps.length + more;
    if (n > 0) {
      t += `: ${n} field${n === 1 ? "" : "s"}${ps.length ? ` (${ps.join(", ")}${more ? ", …" : ""})` : ""}`;
    }
  }
  if (s.gate) {
    t += `: ${gateText(s.gate, s.gateMachine, host)}`;
  }
  if (s.outcome === "failed" && s.reason === "canceled" && !s.gate && s.step !== "rolledBack") {
    t += canceled ? ": canceled" : ": stopped by the agent";
  } else if (s.outcome === "failed" && s.reason && !s.gate && s.step !== "rolledBack") {
    t += `: ${machineReasons[s.reason] ?? s.reason}`;
  } else if (s.outcome === "skipped") {
    t += ": skipped";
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

