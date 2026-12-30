// The words and rules of an upgrade of Talos or of Kubernetes, without a
// screen: what each check of an upgrade target says, the marks of a
// version, the plan of a rollout in the order the agent takes machines, the
// states of a request and of its machines, where a request in steps pauses
// and what Continue runs, the rule of a refusal (409 and 422), and the
// commands that finish what a stopped upgrade leaves on a machine.
// Everything comes from closed lists of the contract; nothing of Talos's own
// text is shown.

import type {
  Cluster,
  Machine,
  MachineUpgradeProgress,
  UpgradeCheck,
  UpgradeConflict,
  UpgradeCreateRule,
  UpgradeKind,
  UpgradeNotChecked,
  UpgradeRequest,
  UpgradeRequestReason,
  UpgradeStep,
  UpgradeTarget,
} from "../api/gen/minosd.schemas";
import { gateText } from "./apply";
import { batchSize } from "./applyStart";
import { isHostName, isIPv4, isIPv6 } from "./commands";
import { count, plural } from "./format";

// ---------------------------------------------------------------- checks

/** The checks the hub makes, by their names in the contract. */
export type CheckName = "path" | "kubernetes" | "etcd" | "agent" | "open";

/** The checks in the order the Checks step shows them. */
export const CHECKS: CheckName[] = ["path", "kubernetes", "etcd", "agent", "open"];

/** What a check is about, as the first words of its row. */
export const CHECK_NAME: Record<CheckName, string> = {
  path: "Upgrade path",
  kubernetes: "Kubernetes compatibility",
  etcd: "etcd",
  agent: "Agent",
  open: "Other operations",
};

/** A check's name for a kind: for Kubernetes, the check named kubernetes holds the version to each machine's Talos. */
export function checkName(k: CheckName, kind: UpgradeKind = "talos"): string {
  return kind === "kubernetes" && k === "kubernetes" ? "Talos compatibility" : CHECK_NAME[k];
}

/** The name of what a kind upgrades. */
export function kindName(kind: UpgradeKind | string): string {
  return kind === "kubernetes" ? "Kubernetes" : "Talos";
}

/**
 * One check's reason in plain words for a kind. For Kubernetes, path holds
 * the step from the lowest Kubernetes running and kubernetes holds the
 * version to each machine's Talos; the other checks read as for Talos.
 */
export function checkSays(k: CheckName, c: UpgradeCheck, to: string, kind: UpgradeKind, kube?: string): string {
  if (kind !== "kubernetes") {
    return checkWords(c, to, k === "kubernetes" ? (kube ?? "") : undefined);
  }
  const n = c.machines ?? 0;
  if (k === "path") {
    switch (c.reason) {
      case "wouldDowngrade":
        return `${plural(n, "machine")} already on a newer Kubernetes version. Downgrades aren't supported.`;
    }
  }
  if (k === "kubernetes") {
    switch (c.reason) {
      case "notSupported":
        return `Talos on ${plural(n, "machine")} doesn't support Kubernetes ${to}. Upgrade Talos first.`;
      case "targetUnknown":
        return `Talos on ${plural(n, "machine")} is newer than this minosd supports. Update minosd first.`;
    }
  }
  if (k === "etcd" && c.reason === "oneControlPlane") {
    return "Single control plane: the Kubernetes API will be down while the API server restarts.";
  }
  return checkWords(c, to);
}

/**
 * A check's words where the attachment is known: a view that is not current
 * has one cause at a time. reports: the agent reports now, so what is old is
 * what it read before the last Talos upgrade ended.
 */
export function orOldView(c: UpgradeCheck, reports: boolean, words: string): string {
  if (c.reason !== "viewNotCurrent") {
    return words;
  }
  return reports
    ? "Versions are being refreshed after the last upgrade. Rerun the checks in 1-2 minutes."
    : "Agent not connected. Cluster state is unknown.";
}

/** What the hub does not check itself: its name, its mark and its words. */
export function notCheckedRow(k: UpgradeNotChecked | string, patch = false): { mark: "Pending" | "Not checked"; name: string; says: string } {
  const atStart = "Checked when the upgrade starts";
  const minorOnly = "Checked only for minor upgrades, when the upgrade starts";
  switch (k) {
    case "installer":
      return { mark: "Pending", name: "Installer and signature", says: atStart };
    case "disruptionBudgets":
      return { mark: "Pending", name: "Pod disruption budgets", says: "Checked during the upgrade. A PDB can block a drain." };
    case "removedApis":
      return { mark: patch ? "Not checked" : "Pending", name: "Removed APIs", says: patch ? minorOnly : atStart };
    case "removedFlags":
      return { mark: patch ? "Not checked" : "Pending", name: "Removed flags", says: patch ? minorOnly : atStart };
    case "imageSignatures":
      return { mark: "Pending", name: "Image signatures", says: atStart };
    default:
      return { mark: "Not checked", name: String(k), says: "" };
  }
}

/** A version as a command may name it: v and three numbers, with an optional pre-release; anything else is not put in a command. */
const COMMAND_VERSION = /^v?[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}(-[0-9A-Za-z.]{1,40})?$/;

/** Whether a version may stand in a command. */
export function commandVersion(v: string): boolean {
  return COMMAND_VERSION.test(v);
}

/**
 * What a Kubernetes request leaves to its owner of the bootstrap manifests,
 * and the command that syncs them: when the request is final, every
 * machine of it runs the version (done, already at it, or not chosen), and
 * the sync is not done. That is a request done by an agent that did not
 * sync (an agent older than the sync step reports no manifests step), a
 * failed or skipped sync, one the hub stopped following while it synced
 * (agentLost), and one canceled between the last machine and the sync.
 * Otherwise nothing is left, and this returns undefined.
 */
export function manifestsLeft(
  r: Pick<UpgradeRequest, "kind" | "state" | "toVersion" | "manifests"> & Partial<Pick<UpgradeRequest, "machines" | "reason">>,
): { says: string; command?: string; keep?: string } | undefined {
  if (r.kind !== "kubernetes" || upgradeOpen(r) || r.manifests?.state === "done") {
    return undefined;
  }
  const machines = r.machines ?? [];
  const allAt = machines.length > 0 && machines.every((m) => m.state === "done" || m.state === "alreadyAt" || m.state === "notChosen");
  if (!allAt && !(r.state === "done" && !r.manifests)) {
    return undefined;
  }
  const fit = COMMAND_VERSION.test(r.toVersion);
  const command = fit ? `talosctl upgrade-k8s --to ${r.toVersion}` : undefined;
  // talosctl upgrade-k8s moves every machine's kubelet unless told not to.
  const leftOut = machines.some((m) => m.state === "notChosen")
    ? " The command below also upgrades kubelets on machines you didn't select; add --upgrade-kubelet=false to skip them."
    : "";
  if (!r.manifests) {
    return {
      says: `Bootstrap manifests, including kube-proxy, were not updated.${leftOut} Run:`,
      command,
    };
  }
  if (r.manifests.reason === "manifestsLeft") {
    return { says: `Bootstrap manifests were left as they are, as requested.${leftOut} To sync them later, run:`, command };
  }
  if (r.manifests.state === "failed" && r.manifests.reason === "manifestsNotOwned") {
    return {
      says:
        "An obsolete object was left in the cluster; the agent log names it. The first command deletes it, the second keeps it." +
        leftOut,
      command,
      keep: fit ? `talosctl upgrade-k8s --to ${r.toVersion} --manifests-no-prune` : undefined,
    };
  }
  if (r.manifests.state === "failed") {
    const why = machineReasonWords(r.manifests.reason);
    return {
      says: `Bootstrap manifests failed to sync${why ? ` (${why})` : ""}.${leftOut} Fix the cause, then run:`,
      command,
    };
  }
  if (r.reason === "agentLost") {
    return {
      says: `Agent connection lost: bootstrap manifests may not be synced.${leftOut} Run:`,
      command,
    };
  }
  return {
    says: `Bootstrap manifests were not fully synced.${leftOut} Run:`,
    command,
  };
}

/** The manifests step's state as its mark: tone and word, as machineMark gives a machine's. On a final request (open false) a step still pending or syncing did not finish. */
export function manifestsMark(state: string, open = true): [string, string] {
  if (!open && (state === "pending" || state === "syncingManifests")) {
    return ["warn", "Incomplete"];
  }
  switch (state) {
    case "pending":
      return ["off", "Pending"];
    case "syncingManifests":
      return ["acc", "Syncing"];
    case "done":
      return ["ok", "Synced"];
    case "failed":
      return ["crit", "Failed"];
    case "skipped":
      return ["off", "Not started"];
    default:
      return ["off", state];
  }
}

/** One check's reason in plain words; to names the version, kube the Kubernetes the cluster runs. */
export function checkWords(c: UpgradeCheck, to: string, kube?: string): string {
  const n = c.machines ?? 0;
  switch (c.reason) {
    case "supported":
    case "healthy":
    case "runsUpgrades":
    case "nothingOpen":
    case "noBudgetHolds":
      return "";
    case "notSupported":
      return kube !== undefined ? `Talos ${to} doesn't support the Kubernetes version on ${plural(n, "machine")}.` : `Direct upgrade to ${to} isn't supported from the version on ${plural(n, "machine")}.`;
    case "talosTooOld":
      return `${plural(n, "machine")} on Talos older than 1.13. Upgrade to 1.13 with talosctl first.`;
    case "targetUnknown":
      // The agent holds the hub's tables: it would refuse every machine.
      return `Talos ${to.split(".").slice(0, 2).join(".")} needs a newer minosd.`;
    case "machineVersionUnknown":
      return `Talos version unknown on ${plural(n, "machine")}`;
    case "noMachines":
      return "No machines reported yet";
    case "kubernetesUnknown":
      return `Kubernetes version unknown on ${plural(n, "machine")}`;
    case "oneControlPlane":
      return "Single control plane: the Kubernetes API will be down during its reboot.";
    case "twoControlPlanes":
      return "Two control planes: the Kubernetes API will be down while either reboots.";
    case "memberUnhealthy":
      return `${plural(n, "etcd member")} unhealthy`;
    case "memberUnknown":
      return `Health unknown for ${plural(n, "etcd member")}`;
    case "learner":
      return "An etcd member is still a learner";
    case "membersNotControlPlanes":
      return "etcd members don't match the control planes.";
    case "notReported":
      return "No etcd data yet";
    case "applyOff":
      return "Applying is paused. Resume it on the Agent page.";
    case "agentObserves":
      return "Management is off. Turn it on from the Agent page.";
    case "agentCannotUpgrade":
      return "This agent can't run upgrades. Run minosctl manage on from this release.";
    case "upgradeOpen":
      return "Another upgrade is in progress.";
    case "applyOpen":
      return "An apply is in progress. Wait for it to finish.";
    case "agentUpdateOpen":
      return "An agent update is in progress. Wait for it to finish.";
    case "wouldDowngrade":
      return `${plural(n, "machine")} already on a newer version. Downgrades aren't supported.`;
    case "viewNotCurrent":
      return "Cluster data is out of date.";
    case "skipsMinor":
      return "Upgrade one minor version at a time.";
    case "agentCannotUpgradeKubernetes":
      return "This agent can't upgrade Kubernetes. Update it, or use talosctl upgrade-k8s.";
    case "agentFormMove":
      return "minosd takes a cluster to Talos 1.15 or later only when its agent is one Talos runs. Detach the cluster, upgrade Talos with talosctl, then attach it with a minosctl that attaches on Talos 1.15; this release doesn't.";
    case "budgetsHold":
      return `PDBs block pod eviction on ${plural(n, "machine")}. The upgrade will pause there.`;
    case "budgetsUnread":
      return "Checked during the upgrade";
    case "noPinnedPods":
    case "podsPinned":
    case "podsPinnedNotAll":
    case "pinnedDenied":
    case "pinnedUnread":
      return volumesWords(c);
    default:
      return "Unknown result";
  }
}

/** The volumes check in words. */
export function volumesWords(c: UpgradeCheck): string {
  const pinned = `Pods with node-bound volumes on ${plural(c.machines ?? 0, "machine")} stay Pending after a drain until their node is back. To leave them in place, turn off draining in Options.`;
  switch (c.reason) {
    case "noPinnedPods":
      return "";
    case "podsPinned":
      return pinned;
    case "podsPinnedNotAll":
      return `${pinned} Not all machines could be checked.`;
    case "pinnedDenied":
      return "The agent can't list volumes. Run minosctl manage on from this release to grant access.";
    case "pinnedUnread":
      return "No volume data";
    case "viewNotCurrent":
      return checkWords(c, "");
    default:
      return "Unknown result";
  }
}

/** A check's result as its mark: the word and its tone. */
export function resultMark(r: string): [string, "ok" | "warn" | "crit" | "off"] {
  switch (r) {
    case "pass":
      return ["Passed", "ok"];
    case "warn":
      return ["Warning", "warn"];
    case "fail":
      return ["Failed", "crit"];
    default:
      return ["Unknown", "off"];
  }
}

/** The checks of a version that fail: such a version cannot be picked. */
export function failing(t: UpgradeTarget): CheckName[] {
  return CHECKS.filter((k) => t.checks[k].result === "fail");
}

/** The version to go through first, in words, when the path fails on the way: "" otherwise. */
export function viaWords(t: UpgradeTarget): string {
  return t.via && t.checks.path.result === "fail" ? ` Upgrade to ${t.via} first.` : "";
}

/** A version's checks in one short line: "all pass", "1 warn", or the first that fails. */
export function checksLine(t: UpgradeTarget, kind: UpgradeKind = "talos"): string {
  const bad = failing(t);
  const first = bad[0];
  if (first) {
    return `${checkSays(first, t.checks[first], t.version, kind)}${first === "path" ? viaWords(t) : ""}`;
  }
  const warn = CHECKS.filter((k) => t.checks[k].result === "warn").length;
  const unknown = CHECKS.filter((k) => t.checks[k].result === "unknown").length;
  const parts = [warn ? plural(warn, "warning") : "", unknown ? `${count(unknown)} unknown` : ""].filter(Boolean);
  return parts.length ? parts.join(", ") : "Checks passed";
}

/** The marks of a version: patch or next minor, and the newest patch of its minor. */
export function versionMarks(t: UpgradeTarget): string[] {
  return [t.relation === "patch" ? "Patch" : t.relation === "nextMinor" ? "Minor upgrade" : "", t.newestPatch ? `Latest ${t.version.replace(/^v/, "").split(".").slice(0, 2).join(".")}` : ""].filter(Boolean);
}

/** The versions of one minor, newest first; closed when none can be picked for a reason of its own (path or kubernetes). */
export type VersionGroup = { minor: string; versions: UpgradeTarget[]; closed: boolean };

/** The versions by minor, newest first, in the order of the read. */
export function byMinor(ts: readonly UpgradeTarget[]): VersionGroup[] {
  const out: VersionGroup[] = [];
  for (const t of ts) {
    const minor = t.version.split(".").slice(0, 2).join(".");
    const last = out[out.length - 1];
    if (last && last.minor === minor) {
      last.versions.push(t);
    } else {
      out.push({ minor, versions: [t], closed: false });
    }
  }
  for (const g of out) {
    g.closed = g.versions.every((t) => t.checks.path.result === "fail" || t.checks.kubernetes.result === "fail");
  }
  return out;
}

/** A closed minor in one line: why its newest version cannot be picked, and the step on the way. */
export function groupLine(g: VersionGroup, kind: UpgradeKind): string {
  const t = g.versions[0]!;
  const k: CheckName = t.checks.path.result === "fail" ? "path" : "kubernetes";
  if (k === "path" && t.checks.path.reason === "targetUnknown") {
    // Nothing of the cluster is in the way.
    return checkSays(k, t.checks[k], t.version, kind);
  }
  return `${checkName(k, kind)}: ${checkSays(k, t.checks[k], t.version, kind)}${k === "path" ? viaWords(t) : ""}`;
}

/** The checks the same for every version that fail: no version can be picked while one does. */
export function clusterBlock(ts: readonly UpgradeTarget[]): string {
  const t = ts[0];
  if (!t) {
    return "";
  }
  for (const k of ["agent", "open", "etcd"] as const) {
    if (t.checks[k].result === "fail") {
      return checkWords(t.checks[k], t.version);
    }
  }
  return "";
}

/** Why the hub has no list of versions (502), in words. */
export function versionListWords(why: string | undefined, kind: UpgradeKind = "talos"): string {
  if (kind === "kubernetes") {
    return why === "noSource"
      ? "No Kubernetes version source. Set kubernetes-release-url or talos-versions-file on the minosd server."
      : "Couldn't load Kubernetes versions. Check that minosd can reach the release server.";
  }
  return why === "noSource"
    ? "No Talos version source. Set talos-factory-url or talos-versions-file on the minosd server."
    : "Couldn't load Talos versions. Check that minosd can reach Image Factory.";
}

// ---------------------------------------------------------------- the plan

/** One step of a rollout: the machines that go together. */
export interface PlanStep {
  phase: "cp" | "first" | "batch";
  /** The batch's number, from 1, for the workers after the first. */
  batch: number;
  machines: Machine[];
}

/** The drain timeouts offered, in minutes. */
export const DRAIN_MINUTES = [5, 10, 20, 30, 60] as const;

/** The version of what a kind upgrades that a machine runs: its Talos, or its kubelet's Kubernetes. */
export function runs(m: Machine, kind: UpgradeKind = "talos"): string {
  return (kind === "kubernetes" ? m.versions.kubelet : m.versions.talos) ?? "";
}

/** Two versions the same, with or without the "v". */
export function sameVersion(a: string | undefined, b: string): boolean {
  return Boolean(a) && a?.replace(/^v/, "") === b.replace(/^v/, "");
}

/**
 * The rollout of a request in the order the agent takes machines: control planes one at a time,
 * then the first worker alone, then the workers in batches (one at a time in step mode). Machines
 * that already run the version are passed over and listed apart: for Kubernetes only workers whose
 * kubelet runs it, since a control plane's components are not read per machine. Within a phase, by
 * host name: the agent's own order may differ, and its own machine is handed to a standby or, with none ready, goes last.
 */
export function plan(machines: readonly Machine[], to: string, atOnce: string, kind: UpgradeKind = "talos"): { steps: PlanStep[]; already: Machine[] } {
  const by = (a: Machine, b: Machine) => a.hostname.localeCompare(b.hostname);
  const at = (m: Machine) => sameVersion(runs(m, kind), to) && (kind === "talos" || m.role !== "controlplane");
  const already = machines.filter(at);
  const go = machines.filter((m) => !at(m));
  const cps = go.filter((m) => m.role === "controlplane").sort(by);
  const ws = go.filter((m) => m.role !== "controlplane").sort(by);
  const steps: PlanStep[] = cps.map((m) => ({ phase: "cp", batch: 0, machines: [m] }));
  const [first, ...rest] = ws;
  if (first) {
    steps.push({ phase: "first", batch: 0, machines: [first] });
  }
  const size = batchSize(atOnce, ws.length);
  for (let i = 0; i < rest.length; i += size) {
    steps.push({ phase: "batch", batch: i / size + 1, machines: rest.slice(i, i + size) });
  }
  return { steps, already: [...already].sort(by) };
}

/** Control planes not on the version that a Kubernetes request choosing machines leaves out: a kubelet is never newer than an API server. */
export function controlPlanesLeftOut(machines: readonly Machine[], chosen: readonly string[], to: string): Machine[] {
  return machines.filter((m) => m.role === "controlplane" && !chosen.includes(m.id) && !sameVersion(runs(m, "kubernetes"), to));
}

// ---------------------------------------------------------------- a request

/** A request that is not final yet. */
export function upgradeOpen(r: Pick<UpgradeRequest, "state">): boolean {
  return r.state === "pending" || r.state === "sent" || r.state === "running" || r.state === "paused";
}

/** The pauses a request asks for: none, after the first worker, or after every step (step mode). */
export type Pauses = "none" | "first" | "each";

/** A request's pauses, as it runs now: a run without pauses ends both. */
export function pausesOf(r: Pick<UpgradeRequest, "pauseAfterEachStep" | "pauseAfterFirstWorker" | "runsWithoutPauses">): Pauses {
  if (r.pauseAfterEachStep) {
    return "each";
  }
  return r.pauseAfterFirstWorker && !r.runsWithoutPauses ? "first" : "none";
}

/** A control plane's kube-proxy step by its name: "" where kube-proxy is off and no image is named (the request has nothing to move). */
function proxyStep(m: Pick<MachineUpgradeProgress, "kubeProxyOff"> | undefined): string {
  return m?.kubeProxyOff === "noImage" ? "" : m?.kubeProxyOff === "versionOnly" ? PROXY_OFF : "kube-proxy";
}

/** The step's name where kube-proxy is off and its image is named, and what it does there. */
const PROXY_OFF = "kube-proxy: off";
export const PROXY_OFF_SAYS = "kube-proxy is disabled. Only its image version in the configuration changes.";

/**
 * What a step changes, in a few words, with the machine's name: "the kubelet
 * of cp-1". m is the named machine: an agent of this release moves
 * every control plane's API server before the rest of their images, so a
 * control plane whose API server is moved waits for the rest of them. One not
 * begun is said as its images: an earlier agent moves them all in that step,
 * this one its API server.
 */
export function stepWords(s: Pick<UpgradeStep, "part">, name: string, m?: Pick<MachineUpgradeProgress, "state" | "kubeProxyOff">): string {
  switch (s.part) {
    case "kubelet":
      return `kubelet on ${name}`;
    case "controlPlaneImages":
      if (m?.state === "upgradingApiServer") {
        return `controller manager${proxyStep(m) ? ", scheduler and kube-proxy" : " and scheduler"} on ${name}`;
      }
      return `control plane components on ${name}`;
    case "manifests":
      return "bootstrap manifests";
    default:
      return name;
  }
}

/** What a paused request says: why it waits, or what Retry and Continue run. next is the step the agent named, in words (stepWords). */
export function pausedWords(r: Pick<UpgradeRequest, "pauseAfterEachStep" | "kind" | "pausedFor">, next: string | undefined, held: string[] = [], since?: string): string {
  if (r.pausedFor === "drainHeld") {
    return `A pod disruption budget blocks the drain${held.length > 0 ? ` of ${held.join(", ")}` : ""}.${since ? ` Paused for ${since}.` : ""}`;
  }
  if (!r.pauseAfterEachStep) {
    return "Paused after the first worker";
  }
  return next ? `Next: ${next}` : "Paused between steps";
}

/** A request's state as its badge: tone and word. */
export function requestMark(state: string): [string, string] {
  switch (state) {
    case "pending":
      return ["off", "Pending"];
    case "sent":
      return ["acc", "Starting"];
    case "running":
      return ["acc", "In progress"];
    case "paused":
      return ["warn", "Paused"];
    case "done":
      return ["ok", "Completed"];
    case "failed":
      return ["crit", "Failed"];
    case "canceled":
      return ["off", "Canceled"];
    default:
      return ["off", state];
  }
}

/** Why a request failed, with the agent's word for a refusal before any machine when it said one: "Checks failed: schematic unknown. No machines were changed." */
export function requestWhy(r: Pick<UpgradeRequest, "reason" | "refusedBecause">): string {
  const base = requestReasonWords(r.reason);
  const word = r.refusedBecause ? machineReasonWords(r.refusedBecause) : "";
  if (!base || !word || (r.reason !== "pathRefused" && r.reason !== "signatureRefused" && r.reason !== "refused")) {
    return base;
  }
  return `Checks failed: ${word}. No machines were changed.`;
}

/** Why a request failed or was canceled, in one line. */
export function requestReasonWords(reason: UpgradeRequestReason | undefined): string {
  switch (reason) {
    case "agentLost":
      return "Agent connection lost. The upgrade result is unknown.";
    case "agentObserves":
      return "Management was turned off.";
    case "machineFailed":
      return "A machine failed to upgrade. The upgrade stopped.";
    case "rolledBackByTalos":
      return "A machine rolled back to its previous version. The upgrade stopped.";
    case "drainBlocked":
      return "A node drain timed out. Check its pod disruption budgets.";
    case "gateFailed":
      return "A health check failed. The upgrade stopped.";
    case "pathRefused":
      return "This upgrade path isn't supported. No machines were changed.";
    case "signatureRefused":
      return "Image signature verification failed. No machines were changed.";
    case "refused":
      return "Checks failed. No machines were changed.";
    case "notTaken":
      return "The agent didn't start the upgrade. No machines were changed.";
    case "manifestsSyncFailed":
      return "Machines upgraded, but bootstrap manifests failed to sync.";
    default:
      return "";
  }
}

/** A machine's state as its mark: tone and word. */
export function machineMark(state: string): [string, string] {
  switch (state) {
    case "pending":
      return ["off", "Pending"];
    case "installing":
      return ["acc", "Installing"];
    case "installed":
      return ["acc", "Installed"];
    case "cordoned":
      return ["acc", "Cordoned"];
    case "draining":
      return ["acc", "Draining"];
    case "rebooting":
      return ["acc", "Rebooting"];
    case "checking":
      return ["acc", "Verifying"];
    case "done":
      return ["ok", "Upgraded"];
    case "failed":
      return ["crit", "Failed"];
    case "rolledBackByTalos":
      return ["crit", "Rolled back"];
    case "installedNotRebooted":
      return ["warn", "Reboot required"];
    case "skipped":
      return ["off", "Not started"];
    case "notChosen":
      return ["off", "Not selected"];
    case "alreadyAt":
      return ["ok", "Up to date"];
    case "pullingImages":
      return ["acc", "Downloading images"];
    case "upgradingApiServer":
      return ["acc", "API server"];
    case "upgradingControllerManager":
      return ["acc", "Controller manager"];
    case "upgradingScheduler":
      return ["acc", "Scheduler"];
    case "settingKubeProxy":
      return ["acc", "kube-proxy"];
    case "upgradingKubelet":
    case "preparingKubelet":
      return ["acc", "Kubelet"];
    default:
      return ["off", state];
  }
}

/** The step a machine is on, in a few words, while it is in progress. */
export function machineStep(state: string): string {
  switch (state) {
    case "installing":
      return "installing Talos";
    case "installed":
      return "Talos installed";
    case "cordoned":
      return "node cordoned";
    case "draining":
      return "draining node";
    case "rebooting":
      return "rebooting";
    case "checking":
      return "verifying version and health";
    case "pullingImages":
      return "downloading images";
    case "upgradingApiServer":
      return "upgrading API server";
    case "upgradingControllerManager":
      return "upgrading controller manager";
    case "upgradingScheduler":
      return "upgrading scheduler";
    case "settingKubeProxy":
      return "updating kube-proxy configuration";
    case "upgradingKubelet":
      return "upgrading kubelet";
    case "preparingKubelet":
      return "downloading kubelet image";
    default:
      return "";
  }
}

/** A machine state in which the agent is at work on the machine (machineStep says what it does). */
function active(state: string): boolean {
  return machineStep(state) !== "";
}

/** A control plane's states that come only once every control plane's static pods are done. */
const kubeletTurn = new Set(["preparingKubelet", "upgradingKubelet", "done"]);

/**
 * Whether a control plane in upgradingScheduler is done with it and waits
 * for its kubelet: it had no kube-proxy field to move. It is not at work
 * when the request is paused, when another control plane is in its kubelet's
 * turn or at its controller manager, when one later in the agent's order
 * reached its scheduler or kube-proxy field, or when any other machine is at
 * work beside an API server's step. Another in upgradingApiServer tells
 * nothing: it waits for its own turn meanwhile (waitsForApiServers).
 */
function schedulerLast(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "state" | "machines">): boolean {
  if (r.state === "paused") {
    return true;
  }
  const i = r.machines.indexOf(m);
  return r.machines.some((o, j) => {
    if (o === m) {
      return false;
    }
    if (o.controlPlane && (o.state === "upgradingScheduler" || o.state === "settingKubeProxy")) {
      return j > i;
    }
    return (o.state !== "upgradingApiServer" && active(o.state)) || (o.controlPlane && kubeletTurn.has(o.state));
  });
}

/**
 * A control plane of a Kubernetes request whose API server, controller
 * manager, scheduler and kube-proxy field are done and that waits for its
 * kubelet, which goes after every control plane's images. The machine stays
 * settingKubeProxy until its kubelet's turn begins (preparingKubelet; an
 * older agent has no word for that turn and goes on to upgradingKubelet).
 * It waits when the request is paused (nothing is in flight then), when
 * another machine is at work in any other state, when a control plane
 * later in the agent's order is in settingKubeProxy too (the agent reached
 * that one since), or when another control plane is in its kubelet's turn
 * or done (the kubelet turn began, so every static pod is behind: between
 * one kubelet and the next's preparingKubelet nothing else is at work, and
 * the last field set must not read as live). On a final request nothing
 * waits.
 *
 * Where kube-proxy is off and names no image the agent has no such field to
 * move, and the machine stays upgradingScheduler instead (schedulerLast).
 */
export function waitsForKubelet(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "state" | "machines">): boolean {
  if (r.kind !== "kubernetes" || !m.controlPlane || !upgradeOpen(r)) {
    return false;
  }
  // A control plane whose kubelet's turn began and was paused (a takeover in
  // step mode) has nothing in flight: it waits.
  if (m.state === "preparingKubelet") {
    return r.state === "paused";
  }
  if (m.state === "upgradingScheduler") {
    return schedulerLast(m, r);
  }
  if (m.state !== "settingKubeProxy") {
    return false;
  }
  if (r.state === "paused") {
    return true;
  }
  if (r.machines.some((o) => o !== m && o.controlPlane && kubeletTurn.has(o.state))) {
    return true;
  }
  const i = r.machines.indexOf(m);
  return r.machines.some((o, j) => o !== m && (o.state === "settingKubeProxy" ? o.controlPlane && j > i : active(o.state)));
}

/**
 * Whether every control plane's API server is moved and one of them is past
 * the rest of its images too, in its kube-proxy field: the agent is in its
 * second pass. A control plane still to begin (or at its pull) beside one in
 * its kube-proxy field is an earlier agent's order, which took each control
 * plane whole.
 */
function inSecondPass(r: Pick<UpgradeRequest, "machines">): boolean {
  const cps = r.machines.filter((m) => m.controlPlane);
  return cps.some((m) => m.state === "settingKubeProxy") && !cps.some((m) => m.state === "pending" || m.state === "pullingImages");
}

/**
 * A control plane of a Kubernetes request whose API server is moved and that
 * waits for the other control planes' API servers, or for its turn to move
 * the rest of its images: the agent moves every API server before any other
 * component. The machine stays upgradingApiServer until then. It waits when
 * the request is paused, when a control plane later in the agent's order is
 * in upgradingApiServer too (the agent reached that one since), when another
 * control plane is at work in another state than its kube-proxy field, or in
 * its kubelet's turn, or when the second pass began: between one control
 * plane's kube-proxy field and the next one's controller manager the agent
 * reads its gates, and an API server moved long before is not at work.
 */
export function waitsForApiServers(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "state" | "machines">): boolean {
  if (r.kind !== "kubernetes" || !m.controlPlane || !upgradeOpen(r) || m.state !== "upgradingApiServer") {
    return false;
  }
  if (r.state === "paused" || inSecondPass(r)) {
    return true;
  }
  const i = r.machines.indexOf(m);
  // Another in its kube-proxy field, with one still to begin, tells nothing:
  // an earlier agent took each control plane whole, so that one waits for its
  // kubelet and this one is at work.
  return r.machines.some((o, j) => o !== m && o.controlPlane && (o.state === "upgradingApiServer" ? j > i : o.state !== "settingKubeProxy" && (active(o.state) || kubeletTurn.has(o.state))));
}

/** What the agent moves in each of its rounds over the control planes of a Kubernetes request (ADR 0126). */
export function rounds(r: Pick<UpgradeRequest, "machines">): [string, string, string] {
  const cps = r.machines.filter((m) => m.controlPlane && m.state !== "notChosen" && m.state !== "alreadyAt");
  return ["API servers", `controller manager, scheduler${cps.some((m) => proxyStep(m)) ? ", kube-proxy" : ""}`, "kubelets"];
}

/** A control plane's states of the second round. */
const secondRound = new Set(["upgradingControllerManager", "upgradingScheduler", "settingKubeProxy"]);

/**
 * The round (1 to 3) a Kubernetes request is in over its control planes:
 * the agent visits each one three times, so its mark comes back to the
 * first. 0 when there are no rounds to tell: another kind, a final request,
 * one control plane, nothing begun or every one ended, or the order of an
 * earlier agent (one past its API server beside one still to begin).
 * Between two rounds it is the round that ended, until the next begins.
 */
export function kubeRound(r: Pick<UpgradeRequest, "kind" | "state" | "machines">): number {
  const cps = r.machines.filter((m) => m.controlPlane && m.state !== "notChosen" && m.state !== "alreadyAt");
  if (r.kind !== "kubernetes" || !upgradeOpen(r) || cps.length < 2 || cps.every((m) => m.state === "done")) {
    return 0;
  }
  const first = (s: string) => s === "pending" || s === "pullingImages" || s === "upgradingApiServer";
  if (cps.some((m) => kubeletTurn.has(m.state) || (active(m.state) && !first(m.state) && !secondRound.has(m.state)))) {
    return 3;
  }
  if (cps.some((m) => secondRound.has(m.state))) {
    return cps.some((m) => m.state === "pending" || m.state === "pullingImages") ? 0 : 2;
  }
  return cps.some((m) => active(m.state)) ? 1 : 0;
}

/** The machines the agent is at work on now, in its order: none while the request is final or paused between steps. */
export function liveMachines(r: Pick<UpgradeRequest, "kind" | "state" | "machines">): MachineUpgradeProgress[] {
  return upgradeOpen(r) ? r.machines.filter((m) => active(m.state) && !waitsForKubelet(m, r) && !waitsForApiServers(m, r)) : [];
}

/** A step of a machine as its chip shows it: done, being done now, where the machine failed, or still to come. */
export type ChipState = "done" | "now" | "fail" | "todo";

/** The steps a machine goes through in a request of this kind, in order; drain: the request cordons and drains; proxy: the name of a control plane's kube-proxy step, "" for none. */
export function stepNames(kind: UpgradeKind | string, controlPlane: boolean, drain: boolean, proxy = "kube-proxy"): string[] {
  if (kind === "kubernetes") {
    // A control plane's kubelet step takes its drain and uncordon with it.
    return controlPlane ? ["download", "API server", "controller manager", "scheduler", ...(proxy ? [proxy] : []), "kubelet"] : ["download", ...(drain ? ["drain"] : []), "kubelet", ...(drain ? ["uncordon"] : [])];
  }
  return ["install", ...(drain ? ["cordon", "drain"] : []), "reboot", "verify", ...(drain ? ["uncordon"] : [])];
}

/** The step of a state the agent is at work in, by the step's name. */
function stepOf(state: string, kind: string, controlPlane: boolean): string {
  switch (state) {
    case "installing":
      return "install";
    case "cordoned":
    case "draining":
      // A control plane of a Kubernetes request drains within its kubelet step.
      return kind === "kubernetes" && controlPlane ? "kubelet" : "drain";
    case "rebooting":
      return "reboot";
    case "checking":
      return "verify";
    case "pullingImages":
      return "download";
    case "upgradingApiServer":
      return "API server";
    case "upgradingControllerManager":
      return "controller manager";
    case "upgradingScheduler":
      return "scheduler";
    case "settingKubeProxy":
      return "kube-proxy";
    case "upgradingKubelet":
    case "preparingKubelet":
      return "kubelet";
    default:
      return "";
  }
}

/**
 * The step a machine that failed failed on, from its reason; "" when the
 * reason does not tell. Only reasons that name one step are read: a
 * Kubernetes change tried and not kept (tryRolledBack and its kin) is the
 * kubelet on a worker, whose only change it is, and may be any component
 * on a control plane, so there it tells nothing.
 */
function failedStep(reason: string | undefined, kind: string, controlPlane: boolean): string {
  const kube = kind === "kubernetes";
  switch (reason) {
    case "pullFailed":
      return kube ? "download" : "install";
    case "installFailed":
    case "installNotAnswered":
    case "installerNotFound":
    case "otherInstaller":
      return "install";
    case "cordonFailed":
    case "cordoning":
      return kube ? (controlPlane ? "kubelet" : "drain") : "cordon";
    case "drainBlocked":
    case "drainFailed":
      return kube && controlPlane ? "kubelet" : "drain";
    case "bootIDUnread":
    case "rebootNotSeen":
    case "machineNotBack":
      return "reboot";
    case "versionUnexpected":
    case "gatesFailed":
    case "rolledBackByTalos":
      return "verify";
    case "uncordonFailed":
      return kube && controlPlane ? "kubelet" : "uncordon";
    case "apiServerBehind":
      // A control plane stops so before its controller manager or before
      // its kubelet: the reason names no one step of it.
      return kube && controlPlane ? "" : "kubelet";
    case "tryRolledBack":
    case "rollbackNotSeen":
    case "rolledBackEarly":
    case "rollbackUnconfirmed":
      return kube && !controlPlane ? "kubelet" : "";
    default:
      return "";
  }
}

/**
 * A machine's steps as chips, from the request's own data: every step of
 * the machine from the start, those before the one it is on done. The
 * contract says where a machine is, not which steps it went through, so
 * this assumes the agent's order: a machine at a step has done every step
 * before it. A machine done has done them all (one whose node was the only
 * one to take pods was not cordoned or drained; its reason says so). A
 * failed machine is marked red on the step its reason names, the steps
 * before it done; a reason that names no step leaves every chip still to
 * come, and the state and reason say the rest. Rolled back by Talos fails
 * the check after the reboot; installed and not rebooted has done its
 * install only. Not chosen and already at the version have no steps.
 */
export function machineChips(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "drain" | "state" | "machines">): { name: string; state: ChipState; title?: string }[] {
  if (m.state === "notChosen" || m.state === "alreadyAt") {
    return [];
  }
  const names = stepNames(r.kind, m.controlPlane, r.drain, proxyStep(m));
  const chips = (at: number, how: ChipState) => names.map((name, i) => ({ name, state: (i < at ? "done" : i === at ? how : "todo") as ChipState, ...(name === PROXY_OFF ? { title: PROXY_OFF_SAYS } : {}) }));
  switch (m.state) {
    case "done":
      return chips(names.length, "todo");
    case "installed":
    case "installedNotRebooted":
      // Installed: the next step is under way, or about to be.
      return chips(1, m.state === "installed" ? "now" : "todo");
    case "rolledBackByTalos":
      return chips(names.indexOf("verify"), "fail");
    case "failed": {
      const at = names.indexOf(failedStep(m.reason, r.kind, m.controlPlane));
      return chips(at < 0 ? 0 : at, at < 0 ? "todo" : "fail");
    }
  }
  if (waitsForKubelet(m, r)) {
    return chips(names.indexOf("kubelet"), "todo");
  }
  if (waitsForApiServers(m, r)) {
    return chips(names.indexOf("controller manager"), "todo");
  }
  const at = names.indexOf(m.state === "settingKubeProxy" ? proxyStep(m) : stepOf(m.state, r.kind, m.controlPlane));
  return chips(at < 0 ? 0 : at, at < 0 ? "todo" : "now");
}

/** A machine's state as its row says it: tone, word, and whether the agent is at work on it now (live, with a spinner). One that waits between two steps is pending; machineNote says for what. */
export function machineState(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "state" | "machines">): { tone: string; word: string; live: boolean } {
  if (m.state === "pending" || waitsForKubelet(m, r) || waitsForApiServers(m, r)) {
    return { tone: "off", word: "Pending", live: false };
  }
  if (active(m.state) && upgradeOpen(r)) {
    const step = machineStep(m.state);
    return { tone: "acc", word: step.charAt(0).toUpperCase() + step.slice(1), live: true };
  }
  const [tone, word] = machineMark(m.state);
  return { tone, word, live: false };
}

/** What a machine that waits, waits for: "" for nothing to say. putOff: no standby pod of the agent took the upgrade over, so the machine it runs on goes last. */
export function machineNote(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "state" | "machines">): string {
  if (!upgradeOpen(r) || !machineWaits(m, r)) {
    return "";
  }
  return m.putOff ? "Last: the agent runs here" : waitsForKubelet(m, r) ? "Next: kubelet" : waitsForApiServers(m, r) ? "Next: controller manager" : "";
}

function machineWaits(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "state" | "machines">): boolean {
  return m.state === "pending" || waitsForKubelet(m, r) || waitsForApiServers(m, r);
}

/** The line of a running request: the machine the agent is at work on and its step, how many more are at work with it, and how many machines are done. */
export function runningWords(r: Pick<UpgradeRequest, "kind" | "state" | "machines">, name: (m: MachineUpgradeProgress) => string): string {
  const live = liveMachines(r);
  const first = live[0];
  const pr = upgradeProgress(r.machines);
  const on = first ? `${name(first)}: ${machineStep(first.state)}${live.length > 1 ? `, and ${count(live.length - 1)} more` : ""}. ` : "";
  return `${on}${count(pr.done)} of ${plural(pr.n, "machine")} completed`;
}

/** A machine's reason, one word of the agent's list, in plain words. */
const MACHINE_REASON: Record<string, string> = {
  busy: "another operation was in progress",
  unreachable: "machine unreachable",
  membersUnknown: "couldn't list the machines",
  tooManyMachines: "too many machines for one upgrade",
  chosenMachineGone: "a selected machine is no longer in the cluster",
  ownMachineUnknown: "couldn't identify the machine running the agent",
  twoControlPlanes: "API downtime with two control planes was not accepted",
  requestNotValid: "invalid upgrade options",
  versionUnknown: "current version unknown",
  notNewer: "target version is not newer",
  pathRefused: "unsupported upgrade path",
  talosTooOld: "Talos version too old",
  agentFormMove: "the agent runs in a Kubernetes Deployment, and minosd doesn't take it to Talos 1.15 or later; detach the cluster, upgrade with talosctl, then attach it with a minosctl that attaches on 1.15 (this release doesn't)",
  kubernetesUnknown: "Kubernetes version unknown",
  kubernetesNotSupported: "target version doesn't support this Kubernetes",
  schematicUnknown: "schematic unknown",
  extensionsNoSchematic: "has extensions but no Image Factory schematic",
  schematicNotAcknowledged: "extension change not confirmed",
  schematicNotExtensionsOnly: "the custom schematic must contain only official extensions",
  ownSchematicNotExtensionsOnly: "current schematic has more than official extensions and can't be replaced",
  stockOtherArch: "non-amd64 machine without a schematic; use talosctl, or set a schematic if it has no overlay",
  kernelArgsConflict: "machine.install.extraKernelArgs conflicts with grubUseUKICmdline: true; remove one (without extraKernelArgs, only the image's arguments apply)",
  installerRefusesConfig: "configuration is invalid for the target version; run its talosctl validate (--mode metal or cloud)",
  volumesNotReady: "a volume is not ready, and the target version won't start the kubelet until it is; check talosctl get volumestatus",
  notFactory: "installer is not from Image Factory",
  secureBoot: "Secure Boot not supported",
  platformUnknown: "platform unknown",
  registryUnreachable: "image registry unreachable",
  installerNotFound: "no installer image for this schematic",
  signatureMissing: "installer is not signed",
  signatureInvalid: "invalid installer signature",
  signerNotFactory: "installer not signed by Image Factory",
  otherDigest: "signature belongs to a different image",
  notSignature: "unreadable installer signature",
  otherInstaller: "signature is for another platform or schematic",
  notHealthyBefore: "unhealthy before the upgrade",
  versionChanged: "version changed while pending",
  etcdUnhealthy: "etcd unhealthy",
  pullFailed: "image download failed",
  installFailed: "installation failed",
  installNotAnswered: "no response during installation",
  cordonFailed: "couldn't cordon the node",
  cordoning: "cordon not confirmed",
  cordonedByRun: "node cordoned by this upgrade",
  cordonedBefore: "node was already cordoned",
  drainBlocked: "drain blocked by a PDB",
  drainHeld: "drain blocked by a PDB",
  drainFailed: "drain failed",
  bootIDUnread: "couldn't read the boot ID",
  rebootNotSeen: "reboot not detected",
  machineNotBack: "unreachable after reboot",
  rolledBackByTalos: "Talos booted the previous version",
  versionUnexpected: "booted an unexpected version",
  gatesFailed: "health check failed",
  uncordonFailed: "couldn't uncordon the node",
  canceled: "upgrade canceled",
  halted: "upgrade stopped earlier",
  unexpected: "unexpected error; see the agent log",
  endedBefore: "upgrade stopped earlier",
  notDrainedOnlyNode: "not drained: the only schedulable node",
  rightsMissing: "the agent is missing permissions; run minosctl manage on again",
  nodeReplaced: "node replaced during the upgrade, still cordoned",
  cordonKept: "node may still be cordoned",
  controlPlanesFirst: "an unselected control plane is not on the target version; select all control planes",
  configUnread: "couldn't read the configuration",
  imageNotSet: "a component image is not set in the configuration",
  imagePinned: "image pinned by digest or tagged without a version",
  imageNotBuilt: "couldn't prepare the configuration change",
  tryPending: "another configuration change is pending on the machine",
  configChanged: "configuration changed during the upgrade",
  configLocked: "another configuration was being applied",
  applyRefused: "Talos rejected the change",
  tryRolledBack: "health check failed, change rolled back",
  rollbackNotSeen: "couldn't confirm whether the change was applied or rolled back",
  rolledBackEarly: "new version failed to start, change rolled back",
  rollbackUnconfirmed: "new version failed to start, rollback not confirmed",
  apiServerBehind: "an API server is older than the target version",
  removedFlagsInUse: "a control plane component uses a flag removed in this version",
  removedKubeletFlagsInUse: "a kubelet uses a flag removed in this version",
  removedApisInUse: "the cluster uses APIs removed in this version",
  preCheckUnread: "couldn't run the minor upgrade checks",
  manifestsOutsideSync: "a namespace or a CRD is no longer in the bootstrap manifests, and minosd deletes neither",
  manifestsUnread: "couldn't read the bootstrap manifests",
  manifestsDiffer: "bootstrap manifests differ between control planes",
  imageRepositoryNotChecked: "can't verify images from a custom repository; use talosctl upgrade-k8s",
  imageNotFound: "image for this version not found",
  imageRegistryUnreachable: "image registry unreachable",
  imageSignatureMissing: "an image is not signed",
  imageSignatureInvalid: "invalid image signature",
  imageSignerOther: "an image has an unexpected signer",
  imageSignatureOtherImage: "signature belongs to a different image",
  noControlPlaneOnTarget: "no control plane is on the target version",
  proxyNotOnTarget: "kube-proxy manifest is not on the target version",
  manifestsNotApplied: "some manifests were not applied",
  manifestsNotOwned: "an obsolete object was left in the cluster",
  manifestsNotReady: "timed out waiting for workloads to become ready",
  manifestsLeft: "left as they are, as asked",
};

/** A machine's reason in words; an unknown word is said as it is. */
export function machineReasonWords(reason: string | undefined): string {
  return reason ? (MACHINE_REASON[reason] ?? reason) : "";
}

/** Why a machine is in its state: its reason, and the health gate that did not pass with the machine it read. */
export function machineWhy(m: Pick<MachineUpgradeProgress, "reason" | "gate" | "gateMachine">, host: (addr: string) => string): string {
  const why = machineReasonWords(m.reason);
  return m.gate ? `${why}${why ? ": " : ""}${gateText(m.gate, m.gateMachine, host)}` : why;
}

/** How far a request is: which machine of how many, and how many ended done. */
export function upgradeProgress(ms: readonly MachineUpgradeProgress[]) {
  const counted = ms.filter((m) => m.state !== "notChosen");
  const done = counted.filter((m) => m.state === "done" || m.state === "alreadyAt").length;
  const bad = counted.filter((m) => m.state === "failed" || m.state === "rolledBackByTalos" || m.state === "installedNotRebooted").length;
  const active = counted.filter((m) => machineStep(m.state) !== "").length;
  return { n: counted.length, done, bad, active };
}

/** What a caller asked of a request: the words of a refusal name it. */
export type UpgradeAction = "start" | "stop" | "resume" | "pause" | "rest" | "deletePods";

/** Which rule refused a request, a cancel, a resume, a pause, a run without pauses or a deletion of held pods (409), in one line. */
export function upgradeConflictWords(c: UpgradeConflict | string | undefined, action: UpgradeAction = "stop"): string {
  switch (c) {
    case "applyOff":
      return "Applying is paused. Resume it on the Agent page.";
    case "agentObserves":
      return "Management is off. Turn it on from the Agent page.";
    case "requestOpen":
      return "Another upgrade is in progress.";
    case "applyOpen":
      return "An apply is in progress. Wait for it to finish.";
    case "agentUpdateOpen":
      return "An agent update is in progress. Wait for it to finish.";
    case "ended":
      return action === "deletePods" ? "The upgrade has already finished. No pods were deleted." : "The upgrade has already finished.";
    case "notPaused":
      return "The upgrade is not paused or is being canceled.";
    case "agentCannotUpgrade":
      return "This agent can't run upgrades. Run minosctl manage on from this release.";
    case "agentCannotNameSchematic":
      return "This agent can't use a custom schematic. Update it, or select Automatic.";
    case "agentCannotUpgradeKubernetes":
      return "This agent can't upgrade Kubernetes. Update it, or use talosctl upgrade-k8s.";
    case "agentCannotCheck":
      return "This agent can't take confirmed findings. Update it first.";
    case "agentCannotStep":
      return "This agent can't pause between steps. Update it first.";
    case "cancelRequested":
      return "The upgrade is already being canceled.";
    case "podNotHeld":
      return "A selected pod is no longer blocked. Review the list and try again.";
    case "agentCannotDeletePods":
      return action === "deletePods" ? "This agent can delete pods only while the upgrade is paused. Wait, or update the agent." : "This agent can't delete pods. Run minosctl manage on from this release, then retry.";
    default:
      return "The operation was rejected. Reload the page and try again.";
  }
}

/** An image factory schematic's id: 64 lowercase hex digits. */
export const SCHEMATIC = /^[0-9a-f]{64}$/;

/** Which rule refused the body of a request (422), in one line. */
export function upgradeRuleWords(rule: UpgradeCreateRule | string | undefined): string {
  switch (rule) {
    case "notAVersion":
      return "Invalid version.";
    case "preRelease":
      return "This is a pre-release. Select a stable version.";
    case "unknownMachine":
      return "A selected machine is no longer in the cluster. Update your selection.";
    case "machineTwice":
      return "A machine is selected twice. Update your selection.";
    case "noMachine":
      return "Select at least one machine.";
    case "notASchematic":
      return "The schematic ID must be 64 lowercase hex digits.";
    case "overrideWithoutSchematic":
      return "Enter a schematic ID.";
    case "talosOnly":
      return "Some options apply only to Talos upgrades.";
    case "kubernetesOnly":
      return "Some options apply only to Kubernetes upgrades.";
    case "notAFinding":
      return "A confirmed finding is not valid. Rerun the checks.";
    case "versionsUnknown":
      return "Current cluster versions are unknown. Try again in 1-2 minutes.";
    case "twoControlPlanes":
      return "Two control planes: accept the API downtime in Options.";
    case "wouldDowngrade":
      return "A machine is on a newer Kubernetes version. Downgrades aren't supported.";
    case "skipsMinor":
      return "Upgrade one minor version at a time.";
    case "talosNotSupported":
      // One rule for three causes, a Talos minosd cannot upgrade among them: the checks tell them apart.
      return "This upgrade isn't possible with the Talos version on a machine. Rerun the checks to see why.";
    case "controlPlanesFirst":
      return "Select all control planes that are not on this version yet.";
    case "agentFormMove":
      return "minosd takes a cluster to Talos 1.15 or later only when its agent is one Talos runs. Detach the cluster, upgrade Talos with talosctl, then attach it with a minosctl that attaches on Talos 1.15; this release doesn't.";
    default:
      return "Invalid upgrade options.";
  }
}

/** Why the wizard cannot start here, or "" when it can: the role, the mode and the setting, as for an apply. */
export function upgradeBlocked(c: Cluster, operator: boolean): string {
  if (!operator) {
    return "Requires the operator role";
  }
  if (c.attachment.mode !== "manage") {
    return "Management is off. Turn it on from the Agent page.";
  }
  if ((c.apply ?? "report") !== "onRequest") {
    return "Applying paused.";
  }
  return "";
}

// ---------------------------------------------------------------- what is left

/** An address or a host name the agent reported, fit to stand in a command; undefined otherwise. */
function node(s: string | undefined): string | undefined {
  return s && (isIPv4(s) || isIPv6(s) || isHostName(s)) ? s : undefined;
}

/** What a stopped upgrade left on a machine that the owner finishes, with the commands; undefined when nothing. drained: the request cordons and drains. */
export function leftOn(m: MachineUpgradeProgress, to: string, hostname: string | undefined, ended: boolean, drained = false): { says: string; commands: string[] } | undefined {
  const addr = node(m.machine);
  const t = (cmd: string) => (addr ? [`talosctl -n ${addr} ${cmd}`] : []);
  const n = node(hostname);
  // A machine asked to reboot that did not end done keeps its node cordoned
  // (the agent's log says so too): "may", because a node that was never
  // cordoned (the cluster's only schedulable one) ends the same way.
  const uncordon = n ? [`kubectl uncordon ${n}`] : [];
  if (m.state === "installedNotRebooted") {
    const asked = drained && m.reason === "rebootNotSeen";
    return {
      says: `${to} will run after the next reboot. Reboot now, or roll back to ${m.fromVersion ?? "the previous version"} (also reboots).${asked ? " The node may still be cordoned." : ""}`,
      commands: [...t("reboot"), ...t("rollback"), ...(asked ? uncordon : [])],
    };
  }
  if (m.state === "rolledBackByTalos") {
    return {
      says: `Talos is back on ${m.fromVersion ?? "the previous version"}. See the kernel log for the cause.${drained ? " The node may still be cordoned." : ""}`,
      commands: [...t("version"), ...t("dmesg"), ...(drained ? uncordon : [])],
    };
  }
  if (drained && m.state === "failed" && (m.reason === "gatesFailed" || m.reason === "machineNotBack" || m.reason === "versionUnexpected")) {
    // Asked to reboot (or its kubelet tried) and not healthy after it: the
    // agent keeps the node cordoned.
    return { says: "The node may still be cordoned. Uncordon it once the machine is healthy.", commands: n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [] };
  }
  if (m.reason === "cordonKept") {
    // The agent cannot tell whether the cordon is the request's: an earlier
    // session did not hear its answer, an agent of an earlier release did
    // not name the Node, or the node was not read at all.
    return { says: "The node may still be cordoned. Check it, and uncordon it if needed.", commands: n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [] };
  }
  if ((m.state === "done" || m.state === "alreadyAt") && m.reason === "nodeReplaced") {
    return { says: "The node is still cordoned. Check that it's the right node, then uncordon it.", commands: n ? [`kubectl uncordon ${n}`] : [] };
  }
  if (ended && (m.reason === "cordoning" || m.reason === "uncordonFailed") && m.state !== "done") {
    return { says: "The node may still be cordoned. Check it, and uncordon it if needed.", commands: n ? [`kubectl uncordon ${n}`] : [] };
  }
  if (ended && m.state === "failed" && m.reason === "rollbackUnconfirmed") {
    // Talos refused the agent's apply of the configuration from before, and
    // on some Talos lines that refusal also ends the try's timer. A worker's
    // only change is its kubelet, made on a cordoned node; a control plane
    // may have failed on a static pod, before any cordon.
    const back = "The failed change may still be active and won't roll back automatically. Check the running components, then restore the previous image (API server, controller manager, scheduler or kubelet) with talosctl patch machineconfig.";
    const check = [...t("get staticpodstatus"), ...t("service kubelet")];
    if (!drained) {
      return { says: back, commands: check };
    }
    if (m.controlPlane) {
      return { says: `${back} If the kubelet was changed, the node is still cordoned. Check it, then uncordon it.`, commands: [...check, ...(n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [])] };
    }
    return { says: `${back} The node stays cordoned until you uncordon it.`, commands: [...check, ...(n ? [`kubectl uncordon ${n}`] : [])] };
  }
  if (ended && drained && m.state === "failed" && (m.reason === "tryRolledBack" || m.reason === "rollbackNotSeen" || m.reason === "rolledBackEarly")) {
    // A worker's only change is its kubelet, made on a cordoned node; a
    // control plane may have failed on a static pod, before any cordon.
    if (m.controlPlane) {
      return { says: "The change failed. If it was the kubelet, the node is still cordoned. Check it, then uncordon it.", commands: n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [] };
    }
    return { says: "The kubelet upgrade failed and the node is still cordoned. Check the machine, then uncordon it.", commands: n ? [`kubectl uncordon ${n}`] : [] };
  }
  return undefined;
}
