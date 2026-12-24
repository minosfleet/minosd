// What needs the owner's attention in a cluster, read from the cluster as
// the API returns it. One plain sentence per kind, with its next step, and
// commands that check the same thing without minosd.

import type { Cluster } from "../api/gen/minosd.schemas";
import { plural, utc } from "./format";
import { readFailureWords } from "./readfailure";
import { fromWhere, syncOf, upgradeName } from "./sync";
import { viewState, type Tone } from "./tone";

export { agentTone, healthTone, isLive, lastKnown, machineTone, viewState, type Tone } from "./tone";


export type IssueKind = "unhealthy" | "agent-silent" | "agent-offline" | "cannot-read" | "degraded" | "not-ready" | "mixed-versions" | "waiting" | "intent" | "control-plane-mixed" | "talos-access-off" | "went-back" | "upgrade-requested";

export interface Issue {
  kind: IssueKind;
  tone: Tone;
  cluster: Cluster;
  /** A few words, for the list. */
  title: string;
  /** The facts of this cluster, for the list. */
  detail: string;
  /** What it means, in one sentence. */
  sentence: string;
  /** What to do next. */
  next: string;
  /** How to check it with the standard tools alone. */
  commands: string[];
  /** A short tag for the Attention column of the clusters list. */
  tag: string;
  /** Where the next step is done, when it is a screen of the console. */
  to?: { path: string; text: string };
}

const rank: Record<Tone, number> = { crit: 0, warn: 1, acc: 2, off: 3 };

/** The issues of one cluster, most severe first. */
export function issuesOf(c: Cluster): Issue[] {
  const out: Issue[] = [];
  const o = c.observed;
  const add = (i: Omit<Issue, "cluster">) => out.push({ ...i, cluster: c });

  if (c.attachment.state === "pending") {
    add({
      kind: "waiting", tone: "off", title: "Waiting for its agent", tag: "no agent yet",
      detail: "created in the hub; no agent has joined",
      sentence: "The cluster is known to the hub, but no agent has joined it yet, so nothing is observed.",
      next: "Create a join token and install the agent in the cluster.",
      commands: ["kubectl get namespace minosd-system"],
    });
    return out;
  }
  // Detached by the owner: the owner's own act, nothing to attend to. The
  // last report is history, so nothing of it is raised either.
  if (c.attachment.state === "detached") {
    return out;
  }
  if (viewState(c.attachment) === "cannotRead" && c.attachment.readFailure) {
    const w = readFailureWords(c.attachment.readFailure.reason);
    add({
      kind: "cannot-read", tone: "crit", title: "Cannot read the cluster", tag: "cannot read",
      detail: w.what,
      sentence: `The agent is running and talks to the hub, but ${w.what}. What the hub shows is its last view.`,
      next: w.next,
      commands: w.commands,
    });
  } else if (c.attachment.state === "stale") {
    add({
      kind: "agent-silent", tone: "warn", title: "Agent silent", tag: "agent silent",
      detail: "no report from the agent for over two minutes",
      sentence: "The agent has not reported for over two minutes. What the hub shows is its last report.",
      next: "Check the agent's pods in the minosd-system namespace.",
      commands: ["kubectl -n minosd-system get deployments,pods"],
    });
  }
  if (c.attachment.state === "disconnected") {
    add({
      kind: "agent-offline", tone: "crit", title: "Agent offline", tag: "agent offline",
      detail: "no report from the agent; the view is stale",
      sentence: "The agent stopped reporting. What the hub shows is the last report, and it may be out of date.",
      next: "Check the agent's pods in the minosd-system namespace.",
      commands: ["kubectl -n minosd-system get deployments,pods", "kubectl -n minosd-system describe pods"],
    });
  }
  if (!o) {
    return out;
  }
  if (o.health === "unhealthy") {
    add({
      kind: "unhealthy", tone: "crit", title: "Cluster unhealthy", tag: "unhealthy",
      detail: "health conditions are failing",
      sentence: "The agent reports failing health conditions.",
      next: "Check etcd and the control plane with talosctl.",
      commands: ["talosctl health", "talosctl etcd members", "kubectl get nodes"],
    });
  } else if (o.health === "degraded") {
    add({
      kind: "degraded", tone: "warn", title: "Cluster degraded", tag: "degraded",
      detail: "some health conditions are not met",
      sentence: "Some health conditions are not met; the cluster still serves.",
      next: "Look at the conditions that are not met, then at the machines they name.",
      commands: ["talosctl health", "kubectl get nodes"],
    });
  }
  const notReady = o.machines.total - o.machines.ready;
  if (notReady > 0) {
    add({
      kind: "not-ready", tone: "warn", title: "Machines not ready", tag: `${notReady} not ready`,
      detail: `${notReady} of ${plural(o.machines.total, "machine")} not ready`,
      sentence: "Some machines are not ready: Kubernetes does not schedule work on them.",
      next: "Find the machines that are not ready and read their services.",
      commands: ["kubectl get nodes", "talosctl services"],
    });
  }
  if (o.talosVersions.length > 1) {
    add({
      kind: "mixed-versions", tone: "warn", title: "Mixed Talos versions", tag: "mixed versions",
      detail: `machines run ${o.talosVersions.join(" and ")}`,
      sentence: "Machines of the cluster run different Talos versions: an upgrade in progress, or one that stopped half way.",
      next: "Finish or undo the upgrade with talosctl.",
      commands: ["talosctl version", "kubectl get nodes -o wide"],
    });
  }
  // The machines against the cluster's intent, as the hub counts them for
  // every read of the cluster: the fleet's list and the cluster's page say
  // the same. Health and configuration answer different questions, so a
  // healthy cluster can still need this.
  const cfg = o.intent;
  if (cfg && cfg.invalid > 0) {
    add({
      kind: "intent", tone: "crit", title: "Configuration invalid", tag: "config invalid",
      detail: `the intent cannot be taken on ${plural(cfg.invalid, "node")}`,
      sentence: `${plural(cfg.invalid, "node")} cannot take the cluster's intent: an apply would be refused there.`,
      next: "Open the configuration and fix the paths it marks invalid.",
      to: { path: `/clusters/${c.id}/intent`, text: "Open the configuration" },
      // No command: the one that would show it prints the whole configuration, secrets included.
      commands: [],
    });
  } else if (cfg && cfg.differs + cfg.absent > 0) {
    // A change made outside minosd asks for a look; a version nobody applied yet waits for its apply.
    const s = syncOf(c);
    if (s?.kind === "changed") {
      add({
        kind: "intent", tone: "warn", title: "Configuration out of sync", tag: "out of sync",
        detail: s.words,
        sentence: `${plural(cfg.changedOnMachine, "machine")} changed outside minosd.`,
        next: "View the diff, then apply the configuration or change it.",
        to: { path: s.to, text: "View diff" },
        commands: [],
      });
    } else if (s) {
      add({
        kind: "intent", tone: "acc", title: "New version not applied", tag: "not applied",
        detail: `Version ${cfg.version}${fromWhere(c)}`,
        sentence: `Version ${cfg.version} would change ${plural(cfg.differs + cfg.absent, "machine")}.`,
        next: "Review the changes and apply them.",
        to: { path: s.to, text: "Review changes" },
        commands: [],
      });
    }
  }
  // Waiting does not help: said apart from a difference, which the hub knows.
  if (cfg && cfg.cannotCompare > 0) {
    add({
      kind: "intent", tone: "warn", title: "Cannot be compared", tag: "cannot compare",
      detail: `${plural(cfg.cannotCompare, "machine")} cannot be compared with the configuration`,
      sentence: `${plural(cfg.cannotCompare, "machine")} cannot be compared with the cluster's configuration: whether ${cfg.cannotCompare === 1 ? "it differs" : "they differ"} is not known.`,
      next: "Open the configuration: it says why, and what to do.",
      to: { path: `/clusters/${c.id}/intent`, text: "Open the configuration" },
      commands: [],
    });
  }
  // A machine that joined after the import: Apply leaves it until it is
  // imported, so its configuration is the owner's to look at first.
  if (cfg && cfg.notImported > 0) {
    add({
      kind: "intent", tone: "warn", title: "Not in the configuration", tag: "not imported",
      detail: `${plural(cfg.notImported, "machine")} not in the configuration`,
      sentence: `${plural(cfg.notImported, "machine")} ${cfg.notImported === 1 ? "is" : "are"} not in the cluster's configuration: Apply leaves ${cfg.notImported === 1 ? "it" : "them"} until imported.`,
      next: "Open the configuration and import the machine.",
      to: { path: `/clusters/${c.id}/intent`, text: "Open the configuration" },
      commands: [],
    });
  }
  // An upgrade the description asks for: a push starts none.
  for (const u of o.requestedUpgrades ?? []) {
    add({
      kind: "upgrade-requested", tone: "acc", title: `${upgradeName(u.kind)} upgrade requested`, tag: "upgrade requested",
      detail: `${u.fromVersion} → ${u.toVersion}${fromWhere(c)}`,
      sentence: `${u.file} asks for ${upgradeName(u.kind)} ${u.toVersion}. The cluster runs ${u.fromVersion}.`,
      next: "Review the upgrade and start it.",
      to: { path: `/clusters/${c.id}/upgrades`, text: "Review upgrade" },
      commands: [],
    });
  }
  // Older than the hub's last finished upgrade left it (the hub computes it
  // at each read): a stale apply from a file, or a machine that joined on
  // an older version. Silent otherwise, so it is said first among versions.
  for (const b of o.behind ?? []) {
    const what = b.kind === "kubernetes" ? "Kubernetes" : "Talos";
    const older = b.older.join(", ");
    const by = b.requestedBy.kind === "user" && b.requestedBy.name ? ` by ${b.requestedBy.name}` : "";
    add({
      kind: "went-back", tone: "crit", title: `${what} went back`, tag: "went back",
      detail: `${b.expected} → ${older}, not through this hub`,
      sentence:
        `Machines run ${what} ${older}, older than ${b.expected}, where this hub's last upgrade left the cluster (done ${utc(b.endedAt)}${by}). ` +
        `It was not done through this hub: a configuration with older ${b.kind === "kubernetes" ? "images" : "versions"} was applied outside it (talosctl, or a tool from Git), or a machine joined on an older version.`,
      next: `Set ${b.expected} where you keep the configuration, or upgrade again from Upgrades.`,
      to: { path: `/clusters/${c.id}/upgrades`, text: "Upgrades" },
      commands: b.kind === "kubernetes" ? ["kubectl get nodes -o wide", "kubectl -n kube-system get pods -l tier=control-plane -o wide"] : ["talosctl version"],
    });
  }
  if (o.talosAPIAccessOff) {
    add({
      kind: "talos-access-off", tone: "warn", title: "Talos API access is off", tag: "access off",
      detail: "no control plane grants the agent Talos API access",
      sentence: "Talos API access was switched off in the machine configuration: the agent's credential is no longer renewed and stops working within hours.",
      next: "Detach the cluster, or switch Talos API access on again.",
      commands: ["talosctl get machineconfig -o yaml | grep -i -A3 TalosAPIAccess", "kubectl -n minosd-system get pods"],
    });
  }
  return out.sort((a, b) => rank[a.tone] - rank[b.tone]);
}

/** The issues of a fleet, most severe first; of one severity the cluster's health and agent before its configuration; then by cluster name. */
export function fleetIssues(clusters: Cluster[]): Issue[] {
  const last = (i: Issue) => (i.kind === "intent" || i.kind === "upgrade-requested" ? 1 : 0);
  return clusters
    .flatMap(issuesOf)
    .sort((a, b) => rank[a.tone] - rank[b.tone] || last(a) - last(b) || a.cluster.name.localeCompare(b.cluster.name));
}

/**
 * How a health condition is shown: "Holds" when it is true; when it is
 * false, "Failing" in an unhealthy cluster and "Not met" otherwise.
 */
export function conditionWord(status: string, clusterHealth: string | undefined): { tone: Tone | "ok"; word: string } {
  if (status === "true") {
    return { tone: "ok", word: "Holds" };
  }
  if (status === "false") {
    return clusterHealth === "unhealthy" ? { tone: "crit", word: "Failing" } : { tone: "warn", word: "Not met" };
  }
  return { tone: "off", word: "Unknown" };
}

