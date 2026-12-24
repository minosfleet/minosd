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
  kubernetes: "Kubernetes",
  etcd: "etcd",
  agent: "Agent",
  open: "Nothing else running",
};

/** A check's name for a kind: for Kubernetes, the check named kubernetes holds the version to each machine's Talos. */
export function checkName(k: CheckName, kind: UpgradeKind = "talos"): string {
  return kind === "kubernetes" && k === "kubernetes" ? "Talos supports it" : CHECK_NAME[k];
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
      case "supported":
        return `${to} is at most one minor on from the lowest Kubernetes running.`;
      case "wouldDowngrade":
        return `${plural(n, "machine")} ${n === 1 ? "runs" : "run"} a newer Kubernetes: this would take ${n === 1 ? "it" : "them"} back.`;
    }
  }
  if (k === "kubernetes") {
    switch (c.reason) {
      case "supported":
        return `Every machine's Talos supports Kubernetes ${to}.`;
      case "notSupported":
        return `The Talos of ${plural(n, "machine")} does not support Kubernetes ${to}: upgrade Talos first.`;
      case "targetUnknown":
        return `The Talos of ${plural(n, "machine")} is newer than this minosd knows: update minosd first.`;
    }
  }
  if (k === "etcd" && c.reason === "oneControlPlane") {
    return "One control plane: the Kubernetes API is down while its API server restarts.";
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
    ? "A Talos upgrade just ended: the hub waits for the agent's next read of the versions. Run the checks again in a minute or two."
    : "The agent does not report now: the view is old, and the hub does not judge the cluster by it.";
}

/** What the hub does not check, by whom it is checked, and its words. */
export function notCheckedRow(k: UpgradeNotChecked | string, patch = false): { by: "AGENT" | "NOT CHECKED"; name: string; says: string } {
  switch (k) {
    case "installer":
      return { by: "AGENT", name: "Installer and signature", says: "Checked by the agent before any machine changes." };
    case "disruptionBudgets":
      return { by: "AGENT", name: "Disruption budgets", says: "A disruption budget stops the drain on its machine." };
    case "removedApis":
      return { by: "AGENT", name: "Removed APIs", says: patch ? "A patch version removes none." : "The agent looks for objects of the APIs this version removes, and stops before any machine if it finds one." };
    case "removedFlags":
      return { by: "AGENT", name: "Removed flags", says: patch ? "A patch version removes none." : "The agent looks for flags this version removes, and stops before any machine if one is set." };
    case "imageSignatures":
      return { by: "AGENT", name: "Image signatures", says: "Checked by the agent before any machine changes." };
    default:
      return { by: "NOT CHECKED", name: String(k), says: "Not checked by the hub." };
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
    ? " It also moves the kubelet of every machine, the ones this request left out too; add --upgrade-kubelet=false to leave them."
    : "";
  if (!r.manifests) {
    return {
      says: `The bootstrap manifests are not synced: kube-proxy and the add-ons Talos renders stay as they were, within the skew policy.${leftOut} To finish, run:`,
      command,
    };
  }
  if (r.manifests.reason === "manifestsLeft") {
    return { says: `The bootstrap manifests are left as they are, as asked.${leftOut} To sync them later, run:`, command };
  }
  if (r.manifests.state === "failed" && r.manifests.reason === "manifestsNotOwned") {
    return {
      says:
        "The machines run the version and the bootstrap manifests were applied. An object in Talos's inventory that Talos no longer renders carries no inventory annotation, so it was kept; the agent's log names it. " +
        "The first command below deletes it. To keep it, take its key out of the ConfigMap kube-system/talos-bootstrap-manifests-inventory first, or run the second command, which deletes nothing." +
        leftOut,
      command,
      keep: fit ? `talosctl upgrade-k8s --to ${r.toVersion} --manifests-no-prune` : undefined,
    };
  }
  if (r.manifests.state === "failed") {
    const why = machineReasonWords(r.manifests.reason);
    return {
      says: `The machines run the version; the bootstrap manifests did not sync${why ? ` (${why})` : ""}.${leftOut} Once the cause is fixed, finish with:`,
      command,
    };
  }
  if (r.reason === "agentLost") {
    return {
      says: `The machines run the version; the sync of the bootstrap manifests is not known to have finished: the hub stopped hearing from the agent.${leftOut} To finish, run:`,
      command,
    };
  }
  return {
    says: `The machines run the version; the sync of the bootstrap manifests did not finish.${leftOut} To finish, run:`,
    command,
  };
}

/** The manifests step's state as its mark: tone and word, as machineMark gives a machine's. On a final request (open false) a step still pending or syncing did not finish. */
export function manifestsMark(state: string, open = true): [string, string] {
  if (!open && (state === "pending" || state === "syncingManifests")) {
    return ["warn", "not finished"];
  }
  switch (state) {
    case "pending":
      return ["off", "pending"];
    case "syncingManifests":
      return ["acc", "syncing"];
    case "done":
      return ["ok", "synced"];
    case "failed":
      return ["crit", "failed"];
    case "skipped":
      return ["off", "not run"];
    default:
      return ["off", state];
  }
}

/** One check's reason in plain words; to names the version, kube the Kubernetes the cluster runs. */
export function checkWords(c: UpgradeCheck, to: string, kube?: string): string {
  const n = c.machines ?? 0;
  switch (c.reason) {
    case "supported":
      return kube !== undefined ? `Kubernetes ${kube || "of every machine"} is supported by Talos ${to}.` : `Talos supports the step to ${to} from every machine's version.`;
    case "notSupported":
      return kube !== undefined ? `The Kubernetes of ${plural(n, "machine")} is not supported by Talos ${to}.` : `Talos does not support the step to ${to} from the version of ${plural(n, "machine")}.`;
    case "targetUnknown":
      // The agent holds the hub's tables: it would refuse every machine.
      return `Talos ${to.split(".").slice(0, 2).join(".")} needs a newer minosd: this one does not know it yet.`;
    case "machineVersionUnknown":
      return `The Talos version of ${plural(n, "machine")} is not known.`;
    case "noMachines":
      return "The hub knows no machine of this cluster yet.";
    case "kubernetesUnknown":
      return `The Kubernetes version of ${plural(n, "machine")} is not known.`;
    case "healthy":
      return "Every member healthy and voting, with a leader.";
    case "oneControlPlane":
      return "One control plane: the Kubernetes API is down while it reboots.";
    case "twoControlPlanes":
      return "Two control planes: etcd loses its quorum while one reboots.";
    case "memberUnhealthy":
      return `${plural(n, "member")} not healthy.`;
    case "memberUnknown":
      return `The health of ${plural(n, "member")} is not known.`;
    case "learner":
      return "A member is a learner, not voting yet.";
    case "membersNotControlPlanes":
      return "The members are not one per control plane.";
    case "notReported":
      return "The cluster's view has no control plane or member yet.";
    case "runsUpgrades":
      return "The agent manages and runs upgrades.";
    case "applyOff":
      return "Requests are paused for this cluster: resume them on the Attachment page.";
    case "agentObserves":
      return "The agent observes: switch Management on.";
    case "agentCannotUpgrade":
      return "The agent does not run upgrades: run minosctl manage on with this release.";
    case "nothingOpen":
      return "No apply, agent update or upgrade is running.";
    case "upgradeOpen":
      return "Another upgrade of this cluster is not finished.";
    case "applyOpen":
      return "An apply of this cluster is not finished.";
    case "agentUpdateOpen":
      return "An update of the agent is not finished.";
    case "wouldDowngrade":
      return `${plural(n, "machine")} ${n === 1 ? "runs" : "run"} a newer version: this would take ${n === 1 ? "it" : "them"} back.`;
    case "viewNotCurrent":
      return "The view is old: the hub does not judge the cluster by it.";
    case "skipsMinor":
      return "More than one minor on: upgrade one minor at a time.";
    case "agentCannotUpgradeKubernetes":
      return "The agent does not upgrade Kubernetes: update the agent, or use talosctl upgrade-k8s.";
    case "noBudgetHolds":
      return "No disruption budget holds a pod now.";
    case "budgetsHold":
      return `A disruption budget holds a pod on ${plural(n, "machine")}: the upgrade pauses there.`;
    case "budgetsUnread":
      return "Not known before the run: an agent of this release checks them before each machine and pauses on a hold.";
    case "noPinnedPods":
    case "podsPinned":
    case "podsPinnedNotAll":
    case "pinnedDenied":
    case "pinnedUnread":
      return volumesWords(c, false);
    default:
      return `The hub says ${String(c.reason)}.`;
  }
}

/** The volumes check in words; kubernetes: an upgrade of kind kubernetes, where no machine reboots. */
export function volumesWords(c: UpgradeCheck, kubernetes: boolean): string {
  const n = c.machines ?? 0;
  const stay = kubernetes ? "they stay in place while the kubelet restarts." : "they stay in place and restart with the machine.";
  const pinned = `use a volume only their node can mount. A drain evicts them and they wait, Pending, until that node is back; a budget that counts them may then hold the drain. Without a drain (Options) ${stay}`;
  switch (c.reason) {
    case "noPinnedPods":
      return "No pod uses a volume only its node can mount.";
    case "podsPinned":
      return `Pods on ${plural(n, "machine")} ${pinned}`;
    case "podsPinnedNotAll":
      return `Pods on ${plural(n, "machine")} ${pinned} The agent could not read every machine: others may have such pods too.`;
    case "pinnedDenied":
      return "Not known: the agent may not list volumes. minosctl manage on with this release gives it the right.";
    case "pinnedUnread":
      return "Not known: the agent did not report volumes.";
    case "viewNotCurrent":
      return checkWords(c, "");
    default:
      return `The hub says ${String(c.reason)}.`;
  }
}

/** A check's result as its mark: the word and its tone. */
export function resultMark(r: string): [string, "ok" | "warn" | "crit" | "off"] {
  switch (r) {
    case "pass":
      return ["PASS", "ok"];
    case "warn":
      return ["WARN", "warn"];
    case "fail":
      return ["FAIL", "crit"];
    default:
      return ["UNKNOWN", "off"];
  }
}

/** The checks of a version that fail: such a version cannot be picked. */
export function failing(t: UpgradeTarget): CheckName[] {
  return CHECKS.filter((k) => t.checks[k].result === "fail");
}

/** The version to go through first, in words, when the path fails on the way: "" otherwise. */
export function viaWords(t: UpgradeTarget): string {
  return t.via && t.checks.path.result === "fail" ? ` Go through ${t.via} first.` : "";
}

/** A version's checks in one short line: "all pass", "1 warn", or the first that fails. */
export function checksLine(t: UpgradeTarget, kind: UpgradeKind = "talos"): string {
  const bad = failing(t);
  const first = bad[0];
  if (first) {
    return `${checkName(first, kind)}: ${checkSays(first, t.checks[first], t.version, kind)}${first === "path" ? viaWords(t) : ""}`;
  }
  const warn = CHECKS.filter((k) => t.checks[k].result === "warn").length;
  const unknown = CHECKS.filter((k) => t.checks[k].result === "unknown").length;
  const parts = [warn ? `${count(warn)} warn` : "", unknown ? `${count(unknown)} unknown` : ""].filter(Boolean);
  return parts.length ? parts.join(", ") : "every check passes";
}

/** The marks of a version: patch or next minor, and the newest patch of its minor. */
export function versionMarks(t: UpgradeTarget): string[] {
  return [t.relation === "patch" ? "patch" : t.relation === "nextMinor" ? "next minor" : "", t.newestPatch ? "newest patch" : ""].filter(Boolean);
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
      ? "The hub has no list of Kubernetes versions: its operator gives it kubernetes-release-url or talos-versions-file."
      : "The hub could not read the Kubernetes release markers and holds no earlier copy.";
  }
  return why === "noSource"
    ? "The hub has no list of Talos versions: its operator gives it talos-factory-url or talos-versions-file."
    : "The hub could not read the list of Talos versions and holds no earlier copy.";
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

/**
 * A control plane's kube-proxy step by its name: "" where kube-proxy is off
 * and no image is named (the request has nothing to move), the version alone
 * where it is off and one is named. An older agent does not say: the field.
 * Nor does any agent of a machine it has not begun: kube-proxy, and no more.
 */
function proxyStep(m: (Pick<MachineUpgradeProgress, "kubeProxyOff"> & { state?: string }) | undefined): string {
  switch (m?.kubeProxyOff) {
    case "noImage":
      return "";
    case "versionOnly":
      return "kube-proxy version";
    default:
      return m?.state === "pending" ? "kube-proxy" : "kube-proxy field";
  }
}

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
      return `the kubelet of ${name}`;
    case "controlPlaneImages":
      if (m?.state === "upgradingApiServer") {
        const proxy = proxyStep(m);
        return `the controller manager${proxy ? `, scheduler and ${proxy}` : " and scheduler"} of ${name}`;
      }
      return `the control-plane images of ${name}`;
    case "manifests":
      return "the bootstrap manifests";
    default:
      return name;
  }
}

/**
 * What a paused request says: where it waits, that the cluster is whole
 * meanwhile, and what Continue runs. next is the step the agent named,
 * in words (stepWords); absent from an agent of an earlier release.
 */
export function pausedWords(r: Pick<UpgradeRequest, "pauseAfterEachStep" | "kind" | "pausedFor">, next: string | undefined, held: string[] = [], since?: string): string {
  if (r.pausedFor === "drainHeld") {
    const at = held.length > 0 ? ` at ${held.join(", ")}` : "";
    const its = held.length > 1 ? "their drains; their nodes are" : "its drain; its node is";
    return `Paused${at}: a disruption budget held ${its} uncordoned.${since ? ` Paused for ${since}.` : ""}`;
  }
  if (!r.pauseAfterEachStep) {
    return "Paused after the first worker, as asked: Continue goes on with the workers.";
  }
  const whole = r.kind === "kubernetes" ? "no node is cordoned, no change is being tried" : "no node is cordoned, no machine is being changed";
  return `Paused between steps: ${whole}, nothing times out. Continue runs ${next ?? "the next step"}, then it pauses again.`;
}

/** A request's state as its badge: tone and word. */
export function requestMark(state: string): [string, string] {
  switch (state) {
    case "pending":
      return ["off", "pending"];
    case "sent":
      return ["acc", "taken"];
    case "running":
      return ["acc", "running"];
    case "paused":
      return ["warn", "paused"];
    case "done":
      return ["ok", "done"];
    case "failed":
      return ["crit", "failed"];
    case "canceled":
      return ["off", "stopped"];
    default:
      return ["off", state];
  }
}

/** Why a request failed, with the agent's word for a refusal before any machine when it said one: "The agent refused it before any machine: its schematic is not known." */
export function requestWhy(r: Pick<UpgradeRequest, "reason" | "refusedBecause">): string {
  const base = requestReasonWords(r.reason);
  const word = r.refusedBecause ? machineReasonWords(r.refusedBecause) : "";
  if (!base || !word || (r.reason !== "pathRefused" && r.reason !== "signatureRefused" && r.reason !== "refused")) {
    return base;
  }
  return `The agent refused it before any machine: ${word}.`;
}

/** Why a request failed or was canceled, in one line. */
export function requestReasonWords(reason: UpgradeRequestReason | undefined): string {
  switch (reason) {
    case "agentLost":
      return "The hub lost the agent that ran it.";
    case "agentObserves":
      return "The agent observes now: Management was switched off.";
    case "canceled":
      return "Stopped by a caller, after the machine it was on.";
    case "machineFailed":
      return "A machine did not end upgraded: the rollout stopped there.";
    case "rolledBackByTalos":
      return "Talos booted a machine's previous version again: the rollout stopped there.";
    case "drainBlocked":
      return "A machine could not be drained in time: a disruption budget, for one.";
    case "gateFailed":
      return "A health gate did not pass: the rollout stopped there.";
    case "pathRefused":
      return "The agent refused it before any machine: Talos does not support the step.";
    case "signatureRefused":
      return "The agent refused it before any machine: an image's signature did not verify.";
    case "refused":
      return "The agent refused it before any machine.";
    case "notTaken":
      return "The agent never took it: nothing was done.";
    case "manifestsSyncFailed":
      return "Every machine runs the version; the bootstrap manifests did not sync.";
    default:
      return "";
  }
}

/** A machine's state as its mark: tone and word. */
export function machineMark(state: string): [string, string] {
  switch (state) {
    case "pending":
      return ["off", "pending"];
    case "installing":
      return ["acc", "installing"];
    case "installed":
      return ["acc", "installed"];
    case "cordoned":
      return ["acc", "cordoned"];
    case "draining":
      return ["acc", "draining"];
    case "rebooting":
      return ["acc", "rebooting"];
    case "checking":
      return ["acc", "checking"];
    case "done":
      return ["ok", "done"];
    case "failed":
      return ["crit", "failed"];
    case "rolledBackByTalos":
      return ["crit", "rolled back by Talos"];
    case "installedNotRebooted":
      return ["warn", "installed, not rebooted"];
    case "skipped":
      return ["off", "not reached"];
    case "notChosen":
      return ["off", "not chosen"];
    case "alreadyAt":
      return ["ok", "already at it"];
    case "pullingImages":
      return ["acc", "pulling images"];
    case "upgradingApiServer":
      return ["acc", "apiserver"];
    case "upgradingControllerManager":
      return ["acc", "controller manager"];
    case "upgradingScheduler":
      return ["acc", "scheduler"];
    case "settingKubeProxy":
      return ["acc", "kube-proxy field"];
    case "upgradingKubelet":
    case "preparingKubelet":
      return ["acc", "kubelet"];
    default:
      return ["off", state];
  }
}

/** The step a machine is on, in a few words, while it is in progress. */
export function machineStep(state: string): string {
  switch (state) {
    case "installing":
      return "pulling and installing, no reboot yet";
    case "installed":
      return "installed, next the drain or the reboot";
    case "cordoned":
      return "node cordoned";
    case "draining":
      return "draining the node";
    case "rebooting":
      return "reboot, waiting for the new boot";
    case "checking":
      return "booted, reading its version and health";
    case "pullingImages":
      return "pulling the version's images";
    case "upgradingApiServer":
      return "API server tried, waiting for it";
    case "upgradingControllerManager":
      return "controller manager tried, waiting for it";
    case "upgradingScheduler":
      return "scheduler tried, waiting for it";
    case "settingKubeProxy":
      return "kube-proxy image field";
    case "upgradingKubelet":
      return "kubelet tried, waiting for its node";
    case "preparingKubelet":
      return "its kubelet's turn: pulling and reading, before the try";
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
  const steps = new Set(r.machines.filter((m) => m.controlPlane && m.state !== "notChosen" && m.state !== "alreadyAt").map(proxyStep));
  const proxy = steps.has("kube-proxy field") || steps.has("kube-proxy") ? ", kube-proxy" : steps.has("kube-proxy version") ? ", kube-proxy version" : "";
  return ["API servers", `controller manager, scheduler${proxy}`, "kubelets"];
}

/**
 * What a Kubernetes request says of the control planes that have kube-proxy
 * off and name its image: only its version moves. "" where none is so. Of the
 * whole cluster only when every control plane said it is off, one the request
 * does not touch included (it says so when it runs the version already, and
 * nothing when it was not chosen).
 */
export function proxyVersionOnly(r: Pick<UpgradeRequest, "machines">): string {
  const cps = r.machines.filter((m) => m.controlPlane);
  const only = cps.filter((m) => m.kubeProxyOff === "versionOnly" && m.state !== "alreadyAt");
  if (!only.length) {
    return "";
  }
  const where = cps.every((m) => m.kubeProxyOff) ? "this cluster" : plural(only.length, "control plane");
  return `kube-proxy is off on ${where}: only its version in the configuration changes, nothing starts.`;
}

/** A machine's mark and word (machineMark), its kube-proxy step by the name its chip has. */
export function machineWord(m: Pick<MachineUpgradeProgress, "state" | "kubeProxyOff">): [string, string] {
  const [tone, word] = machineMark(m.state);
  return [tone, m.state === "settingKubeProxy" ? proxyStep(m) || word : word];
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
export function stepNames(kind: UpgradeKind | string, controlPlane: boolean, drain: boolean, proxy = "kube-proxy field"): string[] {
  if (kind === "kubernetes") {
    // A control plane's kubelet step takes its drain and uncordon with it.
    return controlPlane ? ["pull", "apiserver", "controller-manager", "scheduler", ...(proxy ? [proxy] : []), "kubelet"] : ["pull", ...(drain ? ["drain"] : []), "kubelet", ...(drain ? ["uncordon"] : [])];
  }
  return ["install", ...(drain ? ["cordon", "drain"] : []), "reboot", "check", ...(drain ? ["uncordon"] : [])];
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
      return "check";
    case "pullingImages":
      return "pull";
    case "upgradingApiServer":
      return "apiserver";
    case "upgradingControllerManager":
      return "controller-manager";
    case "upgradingScheduler":
      return "scheduler";
    case "settingKubeProxy":
      return "kube-proxy field";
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
      return kube ? "pull" : "install";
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
      return "check";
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
export function machineChips(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "drain" | "state" | "machines">): { name: string; state: ChipState }[] {
  if (m.state === "notChosen" || m.state === "alreadyAt") {
    return [];
  }
  const names = stepNames(r.kind, m.controlPlane, r.drain, proxyStep(m));
  const chips = (at: number, how: ChipState) => names.map((name, i) => ({ name, state: i < at ? "done" : i === at ? how : "todo" }) as { name: string; state: ChipState });
  switch (m.state) {
    case "done":
      return chips(names.length, "todo");
    case "installed":
    case "installedNotRebooted":
      // Installed: the next step is under way, or about to be.
      return chips(1, m.state === "installed" ? "now" : "todo");
    case "rolledBackByTalos":
      return chips(names.indexOf("check"), "fail");
    case "failed": {
      const at = names.indexOf(failedStep(m.reason, r.kind, m.controlPlane));
      return chips(at < 0 ? 0 : at, at < 0 ? "todo" : "fail");
    }
  }
  if (waitsForKubelet(m, r)) {
    return chips(names.indexOf("kubelet"), "todo");
  }
  if (waitsForApiServers(m, r)) {
    return chips(names.indexOf("controller-manager"), "todo");
  }
  const at = names.indexOf(m.state === "settingKubeProxy" ? proxyStep(m) : stepOf(m.state, r.kind, m.controlPlane));
  return chips(at < 0 ? 0 : at, at < 0 ? "todo" : "now");
}

/**
 * A machine's state as its row says it: tone, word, and whether the agent is
 * at work on it now (live, with a spinner). A machine not reached yet
 * waits; one at work runs (rebooting is said as such); a control plane
 * that waits for its kubelet says so and is not live; other states keep
 * their mark.
 */
export function machineState(m: MachineUpgradeProgress, r: Pick<UpgradeRequest, "kind" | "state" | "machines">): { tone: string; word: string; live: boolean } {
  if (waitsForKubelet(m, r)) {
    return { tone: "off", word: "waits for kubelet", live: false };
  }
  if (waitsForApiServers(m, r)) {
    return { tone: "off", word: kubeRound(r) > 1 ? "waits for its turn" : "waits for API servers", live: false };
  }
  if (m.state === "pending") {
    return { tone: "off", word: "waiting", live: false };
  }
  const [tone, word] = machineWord(m);
  if (active(m.state) && upgradeOpen(r)) {
    return { tone: "acc", word: m.state === "rebooting" ? "rebooting" : "running", live: true };
  }
  return { tone, word, live: false };
}

/**
 * The line of a running request: the machine the agent is at work on and
 * its step, how many more are at work with it, and how many machines are
 * done. For Kubernetes, while a control plane's images are still to move,
 * that the kubelets come after the last control plane.
 */
export function runningWords(r: Pick<UpgradeRequest, "kind" | "state" | "machines">, name: (m: MachineUpgradeProgress) => string): string {
  const live = liveMachines(r);
  const first = live[0];
  const pr = upgradeProgress(r.machines);
  const step = first?.state === "settingKubeProxy" && first.kubeProxyOff === "versionOnly" ? "kube-proxy version in its configuration" : machineStep(first?.state ?? "");
  const on = first ? `${name(first)}: ${step}${live.length > 1 ? `, and ${count(live.length - 1)} more` : ""}. ` : "";
  const images = ["pending", "pullingImages", "upgradingApiServer", "upgradingControllerManager", "upgradingScheduler", "settingKubeProxy"];
  const kubelets = r.kind === "kubernetes" && r.machines.some((m) => m.controlPlane && images.includes(m.state)) && !r.machines.some((m) => m.controlPlane && kubeletTurn.has(m.state)) ? "; kubelets go after the last control plane" : "";
  return `${on}${count(pr.done)} of ${plural(pr.n, "machine")} done${kubelets}.`;
}

/** A machine's reason, one word of the agent's list, in plain words. */
const MACHINE_REASON: Record<string, string> = {
  busy: "the agent was busy with another request",
  unreachable: "the machine did not answer",
  membersUnknown: "the agent could not list the machines",
  tooManyMachines: "more machines than a request takes",
  chosenMachineGone: "a chosen machine is gone",
  ownMachineUnknown: "the agent could not find its own machine",
  twoControlPlanes: "two control planes, not allowed by the request",
  requestNotValid: "the request was not valid",
  versionUnknown: "its version is not known",
  notNewer: "the version is not newer than its own",
  pathRefused: "Talos does not support the step",
  talosTooOld: "its Talos is too old for this upgrade",
  kubernetesUnknown: "its Kubernetes version is not known",
  kubernetesNotSupported: "its Kubernetes is not supported by the version",
  schematicUnknown: "its schematic is not known",
  extensionsNoSchematic: "it runs extensions but has no image factory schematic",
  schematicNotAcknowledged: "the chosen schematic is not its own, and the change was not confirmed",
  schematicNotExtensionsOnly: "the chosen schematic holds more than official extensions",
  ownSchematicNotExtensionsOnly: "its own schematic holds more than official extensions: it is never replaced",
  stockOtherArch: "no schematic, no extensions, not amd64: upgrade it with talosctl, or name a schematic if it has no overlay",
  kernelArgsConflict: "the version's installer refuses its configuration: machine.install.extraKernelArgs stands beside grubUseUKICmdline: true; delete extraKernelArgs (the image's arguments will then be the only ones) or grubUseUKICmdline",
  installerRefusesConfig: "the version's installer would refuse its configuration: talosctl validate of that version says why (--mode metal, or cloud for a cloud machine)",
  notFactory: "its installer does not come from the image factory",
  secureBoot: "secure boot is not supported yet",
  platformUnknown: "its platform is not known",
  registryUnreachable: "the registry did not answer",
  installerNotFound: "no installer for its schematic",
  signatureMissing: "the installer has no signature",
  signatureInvalid: "the installer's signature did not verify",
  signerNotFactory: "the installer was not signed by the factory",
  otherDigest: "the signature is of another image",
  notSignature: "what is attached is not a signature",
  otherInstaller: "the installer is not the one checked",
  notHealthyBefore: "not healthy before it was changed",
  versionChanged: "its version changed while it waited",
  etcdUnhealthy: "etcd was not healthy",
  pullFailed: "the installer could not be pulled",
  installFailed: "the install failed",
  installNotAnswered: "the install was not answered",
  cordonFailed: "its node could not be cordoned",
  cordoning: "the cordon was not confirmed",
  cordonedByRun: "its node was cordoned by this upgrade",
  cordonedBefore: "its node was cordoned before",
  drainBlocked: "a disruption budget blocked the drain",
  drainHeld: "a disruption budget held the drain",
  drainFailed: "the drain failed",
  bootIDUnread: "its boot could not be read",
  rebootNotSeen: "no reboot was seen",
  machineNotBack: "it did not come back",
  rolledBackByTalos: "Talos booted the previous version",
  versionUnexpected: "it booted another version",
  gatesFailed: "a health gate did not pass",
  uncordonFailed: "its node could not be uncordoned",
  canceled: "stopped by a caller",
  halted: "the rollout stopped before it",
  unexpected: "the agent met something it did not expect",
  endedBefore: "the rollout ended before it",
  notDrainedOnlyNode: "its node was the only one that takes pods: not cordoned or drained",
  rightsMissing: "the agent lacks a right it needs; run minosctl manage on again",
  nodeReplaced: "its node stays cordoned: the Node at its address is not the one this upgrade cordoned",
  cordonKept: "its node may be left cordoned: the agent cannot tell whether the cordon is this upgrade's",
  controlPlanesFirst: "a control plane not chosen does not run the version in every component, or names another kube-proxy image or none: choose every control plane",
  configUnread: "its configuration could not be read",
  imageNotSet: "its configuration names no image for a component",
  imagePinned: "an image is pinned by digest or its tag is not a version",
  imageNotBuilt: "the change could not be made on its configuration",
  tryPending: "it holds a configuration it does not keep",
  configChanged: "its configuration changed while it was upgraded",
  configLocked: "it was applying another configuration",
  applyRefused: "Talos refused the change",
  tryRolledBack: "a health gate did not pass, and Talos took the change back",
  rollbackNotSeen: "the change was not seen kept or taken back",
  rolledBackEarly: "the change could not run, and the agent put the configuration from before back at once",
  rollbackUnconfirmed: "the change could not run, and the configuration from before was not seen back",
  apiServerBehind: "a control plane's API server is older than the version",
  removedFlagsInUse: "a control-plane component uses a flag the version removes",
  removedKubeletFlagsInUse: "a kubelet uses a flag the version removes",
  removedApisInUse: "the cluster holds objects of an API the version removes",
  preCheckUnread: "the checks of the minor step could not be read",
  manifestsOutsideSync: "a namespace or a CRD is no longer in the bootstrap manifests, and minosd deletes neither",
  manifestsUnread: "a control plane, its manifests or the inventory could not be read",
  manifestsDiffer: "the control planes render different bootstrap manifests",
  imageRepositoryNotChecked: "an image is not of the repository whose signatures the agent checks: upgrade with talosctl upgrade-k8s",
  imageNotFound: "the registry has no image of the version",
  imageRegistryUnreachable: "an image's registry did not answer",
  imageSignatureMissing: "an image has no signature",
  imageSignatureInvalid: "an image's signature did not verify",
  imageSignerOther: "an image was not signed by its project",
  imageSignatureOtherImage: "an image's signature is of another image",
  noControlPlaneOnTarget: "no control plane runs the version",
  proxyNotOnTarget: "the rendered kube-proxy is not of the version",
  manifestsNotApplied: "not all the bootstrap manifests were applied",
  manifestsNotOwned: "an object in Talos's inventory carries no inventory annotation, so it was kept",
  manifestsNotReady: "the bootstrap manifests were not ready in time",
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
      return "Requests are paused for this cluster: resume them on the Attachment page.";
    case "agentObserves":
      return "The agent observes now: switch Management on in the cluster.";
    case "requestOpen":
      return "Another upgrade of this cluster is not finished.";
    case "applyOpen":
      return "An apply of this cluster is not finished: upgrade after it ends.";
    case "agentUpdateOpen":
      return "An update of the agent is not finished: upgrade after it ends.";
    case "ended":
      return action === "stop" ? "It ended before the stop arrived: nothing to stop." : action === "deletePods" ? "It has ended: no pod was deleted." : "It has ended: nothing to pause or run.";
    case "notPaused":
      return "It is not paused, or a stop was asked: nothing to resume.";
    case "agentCannotUpgrade":
      return "The agent does not run upgrades: run minosctl manage on with this release first.";
    case "agentCannotNameSchematic":
      return "The agent cannot install a chosen schematic: update it, or choose Automatic.";
    case "agentCannotUpgradeKubernetes":
      return "The agent does not upgrade Kubernetes: update the agent, or use talosctl upgrade-k8s.";
    case "agentCannotCheck":
      return "The agent is of an earlier release and takes no confirmed findings: update the agent.";
    case "agentCannotStep":
      return "The agent does not run upgrades step by step: update the agent first.";
    case "cancelRequested":
      return "A stop was asked already: the request is ending.";
    case "podNotHeld":
      return action === "deletePods" ? "The request no longer waits for a picked pod: read the list again." : "A picked pod is no longer held on this machine: read the list again.";
    case "agentCannotDeletePods":
      return action === "deletePods" ? "This agent deletes picked pods only at the pause: wait for it, or update the agent." : "The agent may not delete pods: run minosctl manage on with this release, then Continue.";
    default:
      return c ? `The hub refused it (${c}).` : "The hub refused it.";
  }
}

/** An image factory schematic's id: 64 lowercase hex digits. */
export const SCHEMATIC = /^[0-9a-f]{64}$/;

/** Which rule refused the body of a request (422), in one line. */
export function upgradeRuleWords(rule: UpgradeCreateRule | string | undefined): string {
  switch (rule) {
    case "notAVersion":
      return "The hub does not take this as a Talos version.";
    case "preRelease":
      return "That version is a pre-release: the console offers stable versions only.";
    case "unknownMachine":
      return "A chosen machine is no longer in the cluster. Choose again.";
    case "machineTwice":
      return "A machine was chosen twice. Choose again.";
    case "noMachine":
      return "No machine was chosen.";
    case "notASchematic":
      return "The schematic is not 64 lowercase hex digits.";
    case "overrideWithoutSchematic":
      return "The override was confirmed without a schematic.";
    case "talosOnly":
      return "A schematic and two control planes are options of a Talos upgrade only.";
    case "kubernetesOnly":
      return "Confirmed findings and the bootstrap manifests are options of a Kubernetes upgrade only.";
    case "notAFinding":
      return "A confirmed finding is not of a form the hub takes: run the checks again.";
    case "versionsUnknown":
      return "The hub does not know the versions the cluster runs now: no report yet, or none since the last Talos upgrade. Try again after the agent's next report.";
    case "twoControlPlanes":
      return "The cluster has two control planes: go back to the options and allow it.";
    case "wouldDowngrade":
      return "A machine runs a newer Kubernetes: this would take it back.";
    case "skipsMinor":
      return "More than one minor on: upgrade one minor at a time.";
    case "talosNotSupported":
      return "The Talos of a chosen machine does not support that Kubernetes: upgrade Talos first.";
    case "controlPlanesFirst":
      return "A control plane not on that version was left out: choose every such control plane too.";
    default:
      return "The hub refused the request's fields.";
  }
}

/** Why the wizard cannot start here, or "" when it can: the role, the mode and the setting, as for an apply. */
export function upgradeBlocked(c: Cluster, operator: boolean): string {
  if (!operator) {
    return "Your role views only: an operator of the cluster upgrades.";
  }
  if (c.attachment.mode !== "manage") {
    return "Upgrading needs Management on: switch it on the Attachment page.";
  }
  if ((c.apply ?? "report") !== "onRequest") {
    return "Requests are paused (Management: on · applying paused).";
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
      says: `${to} is installed and boots at the machine's next reboot. Reboot it now, or roll back to stay on ${m.fromVersion ?? "its version"} (that reboots it too).${asked ? " Its node may stay cordoned." : ""}`,
      commands: [...t("reboot"), ...t("rollback"), ...(asked ? uncordon : [])],
    };
  }
  if (m.state === "rolledBackByTalos") {
    return {
      says: `Talos booted ${m.fromVersion ?? "the previous version"} again: nothing to undo. Its kernel log says why ${to} did not stay.${drained ? " Its node may stay cordoned." : ""}`,
      commands: [...t("version"), ...t("dmesg"), ...(drained ? uncordon : [])],
    };
  }
  if (drained && m.state === "failed" && (m.reason === "gatesFailed" || m.reason === "machineNotBack" || m.reason === "versionUnexpected")) {
    // Asked to reboot (or its kubelet tried) and not healthy after it: the
    // agent keeps the node cordoned.
    return { says: "Its node may still be cordoned: give it back once the machine is healthy.", commands: n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [] };
  }
  if (m.reason === "cordonKept") {
    // The agent cannot tell whether the cordon is the request's: an earlier
    // session did not hear its answer, an agent of an earlier release did
    // not name the Node, or the node was not read at all.
    return { says: "A node may be left cordoned: check it with kubectl get node, and uncordon it if it is.", commands: n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [] };
  }
  if ((m.state === "done" || m.state === "alreadyAt") && m.reason === "nodeReplaced") {
    return { says: "It runs the version and its node stays cordoned: check that it is the node to give back, then uncordon it.", commands: n ? [`kubectl uncordon ${n}`] : [] };
  }
  if (ended && (m.reason === "cordoning" || m.reason === "uncordonFailed") && m.state !== "done") {
    return { says: "Its node may still be cordoned. Give it back once you have checked it.", commands: n ? [`kubectl uncordon ${n}`] : [] };
  }
  if (ended && m.state === "failed" && m.reason === "rollbackUnconfirmed") {
    // Talos refused the agent's apply of the configuration from before, and
    // on some Talos lines that refusal also ends the try's timer. A worker's
    // only change is its kubelet, made on a cordoned node; a control plane
    // may have failed on a static pod, before any cordon.
    const back = `It may still run the change that could not run, with nothing left to take it back. Check what it runs, and set the image field the request changed (the API server's, controller manager's, scheduler's or kubelet's) back to the image it ran before the request, with talosctl patch machineconfig.`;
    const check = [...t("get staticpodstatus"), ...t("service kubelet")];
    if (!drained) {
      return { says: back, commands: check };
    }
    if (m.controlPlane) {
      return { says: `${back} If the change was its kubelet, its node stays cordoned: check, then uncordon it.`, commands: [...check, ...(n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [])] };
    }
    return { says: `${back} Its node stays cordoned until you give it back.`, commands: [...check, ...(n ? [`kubectl uncordon ${n}`] : [])] };
  }
  if (ended && drained && m.state === "failed" && (m.reason === "tryRolledBack" || m.reason === "rollbackNotSeen" || m.reason === "rolledBackEarly")) {
    // A worker's only change is its kubelet, made on a cordoned node; a
    // control plane may have failed on a static pod, before any cordon.
    if (m.controlPlane) {
      return { says: "A change was tried and did not stay. If it was the kubelet, its node stays cordoned: check, then uncordon it.", commands: n ? [`kubectl get node ${n}`, `kubectl uncordon ${n}`] : [] };
    }
    return { says: "Its kubelet was tried and did not stay, so its node stays cordoned. Check the machine, then uncordon it.", commands: n ? [`kubectl uncordon ${n}`] : [] };
  }
  return undefined;
}
