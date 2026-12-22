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
export const WINDOW = "2.5 min, or 5 when a control-plane pod restarts";

/** A request that is not final yet. */
export function isOpen(r: Pick<ApplyRequest, "state">): boolean {
  return r.state === "pending" || r.state === "sent" || r.state === "running";
}

/** Which rule refused a request or a cancel (409), in one line. */
export function conflictWords(conflict: ApplyConflict | string | undefined, asked?: number, current?: number): string {
  switch (conflict) {
    case "applyOff":
      return "Apply requests are off for this cluster: switch them to On request.";
    case "agentObserves":
      return "The agent observes now: switch it to manage in the cluster.";
    case "intentNotCurrent":
      return asked !== undefined && current !== undefined && current !== asked
        ? `Version ${asked} is no longer current: the intent is version ${current} now. Review it, then apply.`
        : "That version is no longer current. Review the intent, then apply.";
    case "intentRefused":
      return "This hub refuses the stored intent: correct it, or the description's files, then apply.";
    case "requestOpen":
      return "Another apply of this cluster is not finished.";
    case "ended":
      return "It ended before the cancel arrived: nothing to cancel.";
    case "agentCannotChoose":
      return "The agent has not said it takes chosen machines: update it, or restart its pod after a hub upgrade.";
    case "machineLayerUnresolved":
      return "A layer reaches no machine now: its machine left, its keys match none or several, its machine is of another role than the layer gives, or the agent must be updated. The layer's line on Configuration says which; on a cluster with a description, correct the description file and push it.";
    case "agentCannotLayer":
      return "The agent has not said it takes these layers: update it, or restart its pod after a hub upgrade.";
    case "agentCannotRemove":
      return "The agent has not said it takes removals: update it, or restart its pod after a hub upgrade.";
    case "agentCannotBatch":
      return "The agent has not said it takes workers in batches: update it, or apply one at a time.";
    case "agentUpdateOpen":
      return "An update of the agent is not finished: apply after it ends.";
    case "upgradeOpen":
      return "An upgrade of this cluster is not finished: cancel it, then apply.";
    case "warningsNotAcknowledged":
      return "The version's warnings changed: read them below, then apply.";
    case "intentNotApplied":
      return "The version changes a path the manage mode never changes: take it out of the configuration.";
    case "agentCannotApplyWhole":
      return "The agent has not said it applies a whole configuration: update it, or restart its pod after a hub upgrade.";
    case "agentCannotApplySettings":
      return "The agent has not said it builds settings over Talos's base: update it, or restart its pod after a hub upgrade.";
    case "intentNotCompared":
      return "What the apply would change on a machine cannot be told. Not compared with this version yet: wait for the next comparison. Holding extra fields the agent does not name: describe or remove them. Or leave the machine out.";
    case "importNotUsable":
      return "The read shown cannot bind this apply: read the machines again, or choose the machines it read.";
    case "machineNotImported":
      return "A machine is not in the configuration: leave it out, or add it on the configuration's page.";
    case "previewChanged":
      return "A machine changed since its preview was shown: look at the previews again below, then apply.";
    case "agentCannotCheckReads":
      return "The agent has not said it checks a machine against its read: update it, or restart its pod after a hub upgrade.";
    case "agentCannotRead":
      return "The agent cannot read the cluster: nothing can be applied until it reads again.";
    default:
      return conflict ? `The hub refused it (${conflict}).` : "The hub refused it.";
  }
}

/** The machine a request stopped on: the first one not kept, not passed over and not merely skipped. */
export function stoppedOn(ms: readonly MachineApplyProgress[]): MachineApplyProgress | undefined {
  return ms.find((m) => m.state === "rolledBack" || m.state === "failed" || (m.state === "refused" && m.reason !== "noChange"));
}


/** What went wrong with a request to the hub, in words: no answer only when there was none. */
export function failure(e: unknown): string {
  if (e instanceof ApiError) {
    return e.status === 403 ? "your role does not allow it" : `the hub answered ${e.status}`;
  }
  return "the hub did not answer";
}

/** Why the Apply button cannot be pressed now, or "" when it can. */
export function blocked(c: Cluster, operator: boolean): string {
  if (!operator) {
    return "Your role views only: an operator of the cluster applies.";
  }
  // A pause is resumed with the header switch on the Attachment page: ResumeLink stands beside this reason.
  if (c.attachment.mode !== "manage") {
    return "Applying needs Management on: switch it on the Attachment page.";
  }
  if ((c.apply ?? "report") !== "onRequest") {
    return "Applying is paused (Management: on · applying paused).";
  }
  // The hub refuses it too (agentCannotRead): the agent can neither compare nor apply.
  if (viewState(c.attachment) === "cannotRead") {
    return "The agent cannot read the cluster: nothing can be applied until it reads again.";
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
  const per = meta ? "Node labels and annotations only: no kubelet restart, about 15 s per machine." : "About 2 to 5 min per machine.";
  return `${per} ${all} in all.`;
}
