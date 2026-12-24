// The words and rules of starting an apply, without a screen: whether a
// request is still open, who may make one and why one cannot be made now,
// which rule refused one (409), the machine a request stopped on, and how
// long a rollout should take. Kept apart from lib/apply.ts so that a page
// that only starts an apply does not load the words of a running one.

import { ApiError } from "../api/fetcher";
import { viewState } from "./tone";
export { canOperate } from "./roles";
import type { ApplyConflict, ApplyRequest, Cluster, MachineApplyProgress } from "../api/gen/minosd.schemas";

/**
 * The engine's try window in words: a machine is kept only if it passes its
 * checks within it. The agent's default is 150 s (longer when the
 * controller manager's grace period is), and 5 min when the change restarts
 * a control-plane pod. The contract
 * carries neither, so nothing counts it down.
 */
export const WINDOW = "2.5 min (5 min if control plane pods restart)";

/** A request that is not final yet. */
export function isOpen(r: Pick<ApplyRequest, "state">): boolean {
  return r.state === "pending" || r.state === "sent" || r.state === "running";
}

/** Which rule refused a request or a cancel (409), in one line. */
export function conflictWords(conflict: ApplyConflict | string | undefined, asked?: number, current?: number): string {
  switch (conflict) {
    case "applyOff":
      return "Applying is paused. Resume it on the Agent page.";
    case "agentObserves":
      return "Management is off. Turn on management on the Agent page.";
    case "intentNotCurrent":
      return asked !== undefined && current !== undefined && current !== asked
        ? `The configuration is now version ${current}. Review it, then apply.`
        : "The configuration has a newer version. Review it, then apply.";
    case "intentRefused":
      return "The saved configuration is invalid. Fix it here or in the configuration files, then apply again.";
    case "requestOpen":
      return "Another apply is in progress.";
    case "ended":
      return "The apply had already finished.";
    case "agentCannotChoose":
      return "The agent doesn't support applying to selected machines. Update it, or restart its pod after a minosd upgrade.";
    case "machineLayerUnresolved":
      return "A patch doesn't match its machine. Check the patch targets on the Configuration page or in the configuration files.";
    case "agentCannotLayer":
      return "The agent doesn't support these patch targets. Update it, or restart its pod after a minosd upgrade.";
    case "agentCannotBatch":
      return "The agent doesn't support updating several workers at once. Update it, or set workers at once to 1.";
    case "agentUpdateOpen":
      return "The agent is being updated. Apply when the update finishes.";
    case "upgradeOpen":
      return "An upgrade is in progress. Wait for it to finish or cancel it.";
    case "warningsNotAcknowledged":
      return "The warnings have changed. Review them below, then apply.";
    case "intentNotApplied":
      return "This version changes a field minosd can't apply. Remove it from the configuration.";
    case "agentCannotApplySettings":
      return "The agent doesn't support this configuration format. Update it, or restart its pod after a minosd upgrade.";
    case "intentNotCompared":
      return "A machine isn't compared with this version yet, or has extra fields that can't be listed and would be removed. Wait for the next comparison, or deselect the machine.";
    case "machineNotImported":
      return "A selected machine is not imported. Deselect it, or import it on the Configuration page.";
    case "oldIntent":
      return "This configuration is read-only: convert it on the Configuration page, then apply.";
    case "agentCannotRead":
      return "The agent can't read the cluster. Applying is unavailable.";
    default:
      return conflict ? `The request was rejected (${conflict}).` : "The request was rejected.";
  }
}

/** The machine a request stopped on: the first one not kept, not passed over and not merely skipped. */
export function stoppedOn(ms: readonly MachineApplyProgress[]): MachineApplyProgress | undefined {
  return ms.find((m) => m.state === "rolledBack" || m.state === "failed" || (m.state === "refused" && m.reason !== "noChange"));
}


/** What went wrong with a request to the hub, in words: no answer only when there was none. */
export function failure(e: unknown): string {
  if (e instanceof ApiError) {
    return e.status === 403 ? "your role doesn't allow this" : `unexpected error (${e.status})`;
  }
  return "can't connect to minosd";
}

/** Why the Apply button cannot be pressed now, or "" when it can. */
export function blocked(c: Cluster, operator: boolean): string {
  if (!operator) {
    return "Requires the operator role";
  }
  // A pause is resumed with the header switch on the Attachment page: ResumeLink stands beside this reason.
  if (c.attachment.mode !== "manage") {
    return "Management is off. Turn on management on the Agent page.";
  }
  if ((c.apply ?? "report") !== "onRequest") {
    return "Applying paused.";
  }
  // The hub refuses it too (agentCannotRead): the agent can neither compare nor apply.
  if (viewState(c.attachment) === "cannotRead") {
    return "The agent can't read the cluster. Applying is unavailable.";
  }
  return "";
}

/** How many workers go at once after the first: the console offers these. */
export const AT_ONCE = ["1", "5", "10%"] as const;
export type AtOnce = (typeof AT_ONCE)[number];

/** The most machines of one batch, as the agent bounds it. */
const MAX_BATCH = 50;

/** The machines of one batch for so many workers: a count, or a percentage rounded up, never 0, at most 50. */
export function batchSize(atOnce: string, workers: number): number {
  const n = Number.parseInt(atOnce, 10);
  if (!Number.isFinite(n) || n < 1) {
    return 1;
  }
  const size = atOnce.endsWith("%") ? Math.ceil((n * workers) / 100) : n;
  return Math.max(1, Math.min(size, MAX_BATCH));
}

/** Seconds a machine takes: a change of node labels and annotations only waits for its node, any other the settle. */
const META_SECONDS = 15;
const SETTLE_SECONDS = 120;

/** Places of node labels and annotations, the changes that restart no kubelet. */
const META_PLACES: [string, string][] = [
  ["v1alpha1", "machine.nodeLabels"],
  ["v1alpha1", "machine.nodeAnnotations"],
  ["KubeNodeConfig", "labels"],
  ["KubeNodeConfig", "annotations"],
];

/** Whether every path is a node label or annotation: then no machine restarts its kubelet for it. None is not. */
export function metadataOnly(paths: readonly { document: string; path: string }[]): boolean {
  return (
    paths.length > 0 &&
    paths.every((p) => META_PLACES.some(([d, at]) => p.document === d && p.path.startsWith(at) && (p.path.length === at.length || p.path[at.length] === "." || p.path[at.length] === "[")))
  );
}

/** The expected time of a rollout before it starts: control planes one at a time, the first worker alone, then batches. */
export function rolloutEstimate(cps: number, workers: number, atOnce: string, meta: boolean): string {
  const size = batchSize(atOnce, workers);
  const steps = cps + (workers > 0 ? 1 + Math.ceil((workers - 1) / size) : 0);
  const secs = steps * (meta ? META_SECONDS : SETTLE_SECONDS);
  const all = secs < 90 ? `${Math.max(1, Math.round(secs / 10) * 10)} s` : secs < 5400 ? `${Math.round(secs / 60)} min` : `${Math.round(secs / 360) / 10} h`;
  return `About ${meta ? "15 s" : "2–5 min"} per changed machine, up to ${all} or more if all change.`;
}
