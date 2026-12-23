// The word budget of the interface: each screen, rendered against a
// stand-in for the hub with one observed cluster, says at most so many words
// on first view, and no sentence anywhere on it, first view, folds or
// dialogs, is longer than 25 words.
//
// What counts, as a person sees it:
//   - first view: the text of the screen without an action, the label of a
//     closed fold (<summary>) included, an input's placeholder and the
//     selected option of a select;
//   - not first view: the inside of a <details>, and a <dialog>;
//   - not counted at all: rows of a live list (marked data-row: names, ids,
//     times are data, not text the interface writes), a value shown once
//     (data-secret), a command to copy (data-cmd: the commands of the add
//     and remove wizards, with their values), visually hidden text (.vh),
//     and a cluster's frame
//     (data-frame: name, facts, tabs), which is counted once on its own.
// A word is a run of non-space characters holding a letter or a digit.
// Sentences end at ".", "?" or "!" followed by a space, inside one block
// (a paragraph, a cell, a label); command blocks (<pre>) are left out.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import Access from "./Access";
import AccessUser from "./AccessUser";
import Changes from "./Changes";
import ClusterAttachment from "./ClusterAttachment";
import ClusterChanges from "./ClusterChanges";
import ClusterApply from "./ClusterApply";
import ClusterIntent from "./ClusterIntent";
import ClusterHistory from "./ClusterHistory";
import ClusterAccess from "./ClusterAccess";
import ClusterSettings from "./ClusterSettings";
import ClusterUpgradeNew from "./ClusterUpgradeNew";
import ClusterUpgrades from "./ClusterUpgrades";
import ClusterIntentEdit from "./ClusterIntentEdit";
import ClusterIntentImport from "./ClusterIntentImport";
import ClusterConfigImport from "./ClusterConfigImport";
import ClusterMachines from "./ClusterMachines";
import ClusterSummary from "./ClusterSummary";
import Clusters from "./Clusters";
import MachineDetail from "./MachineDetail";
import Machines from "./Machines";
import Overview from "./Overview";
import Settings from "./Settings";
import inventoryData from "../lib/attach-inventory.gen.json";
import AddPanel from "./ClustersAdd";
import RemovePanel from "./ClustersRemove";
import { BellItems } from "../shell/bell";
import { listedKeys } from "../shell/keylist";
import { NoRole, SignedOut, SignIn, SignOutFailed, Unreachable, WhoAmI } from "../shell/session";
import { ApiError } from "../api/fetcher";
import type { Caller } from "../api/gen/minosd.schemas";
import type { ReactElement } from "react";

/**
 * The most words each screen may say on first view. Raising a cap is a
 * deliberate change: text only goes down unless a new line earns its place.
 * A cap is a screen's measured count, or a chosen design's count plus 10%.
 */
const CAPS: Record<string, number> = {
  "/": 145,
  "/clusters": 36, // with the two buttons of the wizards: Columns, Attach cluster
  "cluster frame": 44,
  // With the Components block (its heading and column names; its rows are
  // data), the Details, Machines and Conditions cards, and the etcd row
  // read from the etcd component ("3 of 3 healthy").
  "/clusters/cl-a": 135,
  "/clusters/cl-a/machines": 38, // with the page's own header (its badge, line of facts and actions)
  "/clusters/cl-a/changes": 38, // with the page's own header (its badge, line of facts and actions)
  // The Mode and Agent cards, what attach created (its rows are data, its
  // group headings are not), Detach, the page's own header, the agent's
  // Update row, and the manage mode's group on a cluster that observes. The
  // by-hand inventory is in the remove wizard; a line points there. Then the
  // Config import row (variant 7A of the whole-configuration mock-ups).
  "/clusters/cl-a/attachment": 152,
  // The tab with applying in its observe state (the owner's step to the
  // manage mode, the setting with its line that Report only cancels an open
  // request, the Apply button), and the page's own header.
  "/clusters/cl-a/intent": 111,
  // The editor: the draft's head with its buttons, Format with its key, the
  // Text card's switch to the changes and its file line, the Problems card
  // and the Draft card.
  "/clusters/cl-a/intent/edit": 60,
  // Import from the cluster: its line of facts with Cancel and Save, each
  // part's name and reach, what is left out, and the line that only fields
  // the manage mode may change are listed.
  "/clusters/cl-a/intent/import": 64,
  // Import the whole configuration, before the read: what is read and what
  // stays on the machines, and why an agent cannot be asked.
  "/clusters/cl-a/intent/config-import": 66,
  "/clusters/cl-a/history": 67, // the stand-in feed, with the page's line of facts
  "/clusters/cl-a/access": 30, // the Access tab (by labels): who reaches it, from where
  // The stand-in settings, with the filter, field count, column headings
  // and the page's own header.
  // and who changes the configuration: three ways, each a heading and a line, the current one marked
  "/clusters/cl-a/settings": 115,
  "/machines": 35,
  "/machines/mc-1": 148, // with the page header's crumbs: Clusters, the cluster, Machines
  "/changes": 49,
  "/access": 40, // by cluster: a cluster list, then who reaches it
  "/access/people": 40, // by people and groups
  "/access/users": 53,
  "/access/bindings": 65, // the access cards
  "/access/users/us-1": 74, // a user's page, with the page header's crumbs: Access, Users
  "/access/tokens": 69,
  "/access/audit": 53,
  "/settings": 262, // what this browser keeps is said whole, with the way to forget it; with every key, those that tabs and the side bar show only in a tooltip included
};

/**
 * Who is signed in (each at its design's count plus 10%): the
 * cards of the states without the console, and for the signed-in state only
 * what the top bar adds. Names, groups, times and the hub's own words
 * are data.
 */
const SESSION_CAPS: Record<string, number> = {
  "1. not signed in": 20, // 18 + 10%
  "2. signed in, the top bar": 5, // 4 + 10%
  "3. no role": 30, // 27 + 10%
  "4. the hub not answering": 22, // 20 + 10%
  "5. signed out": 25, // 22 + 10%
  "5. signed out, not recorded": 36, // 33 + 10%
  "6. sign-out did not finish": 15, // at its count
};

/** The longest sentence any screen may hold, after GOV.UK's guidance. */
const SENTENCE = 25;

// ---------------------------------------------------------------- the counter

const WORD = /\S*[\p{L}\p{N}]\S*/gu;
const BLOCK = new Set(["P", "LI", "TD", "TH", "DIV", "SUMMARY", "H1", "H2", "H3", "DT", "DD", "LABEL", "BUTTON", "PRE", "OPTION", "SECTION", "DETAILS", "TR", "TABLE", "OL", "UL", "FORM", "NAV", "DIALOG", "A"]);
const SPACED = new Set(["SPAN", "KBD", "B", "CODE", "SMALL"]);
// A command to copy (data-cmd) is data, with its values.
const SKIP = ".vh, [data-row], [data-secret], [data-cmd], script, style, svg";

type Region = "view" | "fold" | "dialog";
interface Block {
  region: Region;
  pre: boolean;
  text: string;
}
interface Count {
  view: number;
  fold: number;
  dialog: number;
  blocks: Block[];
}

export function countWords(root: Element, opts: { skip?: string; only?: string } = {}): Count {
  const out: Count = { view: 0, fold: 0, dialog: 0, blocks: [] };
  let cur: { region: Region; pre: boolean; parts: string[] } | null = null;
  const flush = () => {
    const text = cur ? cur.parts.join("").split(/\s+/).join(" ").trim() : "";
    if (cur && text) {
      out.blocks.push({ region: cur.region, pre: cur.pre, text });
    }
    cur = null;
  };
  const add = (text: string, region: Region, pre: boolean) => {
    out[region] += text.match(WORD)?.length ?? 0;
    if (!cur || cur.region !== region) {
      flush();
      cur = { region, pre, parts: [] };
    }
    cur.parts.push(text);
  };
  const walk = (n: Node, region: Region, pre: boolean, inside: boolean) => {
    if (n.nodeType === Node.TEXT_NODE) {
      if (inside) {
        add(n.textContent ?? "", region, pre);
      }
      return;
    }
    if (!(n instanceof Element)) {
      return;
    }
    const skip = opts.skip ? `${SKIP}, ${opts.skip}` : SKIP;
    if (n.matches(skip)) {
      return;
    }
    const nowInside = inside || !opts.only || n.matches(opts.only);
    let r = region;
    if (n.tagName === "DIALOG") {
      r = "dialog";
    } else if (r === "view" && n.parentElement?.tagName === "DETAILS" && n.tagName !== "SUMMARY") {
      r = "fold";
    }
    const isPre = pre || n.tagName === "PRE";
    if (n instanceof HTMLInputElement) {
      if (nowInside && n.placeholder && !n.value) {
        flush();
        add(n.placeholder, r, false);
        flush();
      }
      return;
    }
    if (n instanceof HTMLOptionElement && !n.selected) {
      return;
    }
    const block = BLOCK.has(n.tagName);
    if (block) {
      flush();
    } else if (SPACED.has(n.tagName) && cur) {
      (cur as { parts: string[] }).parts.push(" ");
    }
    for (const child of n.childNodes) {
      walk(child, r, isPre, nowInside);
    }
    if (block) {
      flush();
    } else if (SPACED.has(n.tagName) && cur) {
      (cur as { parts: string[] }).parts.push(" ");
    }
  };
  walk(root, "view", false, false);
  flush();
  return out;
}

/** The sentences of the blocks outside command blocks, with their length in words. */
export function sentences(blocks: Block[]): { n: number; text: string; region: Region }[] {
  return blocks
    .filter((b) => !b.pre)
    .flatMap((b) => b.text.split(/(?<=[.?!])\s+/).map((text) => ({ text, region: b.region, n: text.match(WORD)?.length ?? 0 })));
}

// ---------------------------------------------------------------- the stand-in for the hub

const api = "/api/v1alpha1";
const now = "2026-11-21T10:00:00Z";
const later = "2026-11-21T11:00:00Z";

const alpha = {
  id: "cl-a",
  name: "alpha",
  labels: { env: "prod" },
  etag: "1",
  createdAt: now,
  updatedAt: now,
  attachment: { state: "connected", mode: "observe", agentVersion: "v0.4.0", attachedAt: now, lastSeenAt: now },
  observed: {
    observedAt: now,
    talosVersions: ["v1.14.5"],
    kubernetesVersion: "v1.37.2",
    health: "healthy",
    machines: { total: 3, controlPlane: 3, worker: 0, ready: 3 },
  },
};

const machine = {
  id: "mc-1",
  clusterId: "cl-a",
  hostname: "alpha-cp-1",
  addresses: ["10.0.0.7"],
  role: "controlplane",
  stage: "running",
  ready: true,
  lastSeenAt: now,
  versions: { talos: "v1.14.5", extensions: [] },
};

const joinTokens = [
  { id: "jt-1", clusterId: "cl-a", state: "active", createdAt: now, expiresAt: later },
  { id: "jt-2", clusterId: "cl-a", state: "used", createdAt: now, expiresAt: later, usedAt: now },
];

const fleetAdmin: Caller = {
  kind: "user",
  userId: "us-9",
  person: { issuer: "urn:example:idp", subject: "s-9", email: "robin@example.org", groups: ["ops"], groupsClaim: "present", groupsLeftOut: 0 },
  grants: [{ role: "admin", scope: "fleet", clusterIds: [] }],
  expiresAt: later,
};

const users = [
  { id: "us-1", issuer: "urn:example:idp", subject: "8d1e2c4f", displayName: "Dana Kim", email: "dana@example.org", disabled: false, createdAt: now, lastSignInAt: now, groups: [], groupsClaim: "absent", groupsLeftOut: 0, etag: "1",
    // The bootstrap admin, with own bindings too: the longest Access table.
    bootstrapAdmin: true,
    access: [
      { role: "admin", scope: "fleet", clusterIds: [], source: "bootstrap" },
      { role: "operator", scope: "clusters", clusterIds: ["cl-a"], source: "user", roleBindingId: "rb-5" },
      { role: "viewer", scope: "fleet", clusterIds: [], source: "user", roleBindingId: "rb-7" },
    ] },
  { id: "us-2", issuer: "urn:example:idp", subject: "c0a1f7e2", displayName: "Alex Morgan", disabled: false, createdAt: now, lastSignInAt: now, groups: ["/eng/dev"], groupsClaim: "present", groupsLeftOut: 0, etag: "1",
    bootstrapAdmin: false,
    access: [
      { role: "admin", scope: "fleet", clusterIds: [], source: "user", roleBindingId: "rb-2" },
      { role: "operator", scope: "clusters", clusterIds: ["cl-a"], source: "group", roleBindingId: "rb-4", group: "/eng/dev" },
      { role: "viewer", scope: "fleet", clusterIds: [], source: "group", roleBindingId: "rb-6", group: "/eng/dev" },
    ] },
];

const binding = (id: string, kind: string, sid: string, role: string, clusterIds: string[] = []) => ({ id, subject: { kind, id: sid }, role, scope: clusterIds.length ? "clusters" : "fleet", clusterIds, createdAt: now, etag: "1" });
const bindings = [
  binding("rb-1", "group", "ops", "admin"),
  binding("rb-2", "user", "us-2", "admin"),
  binding("rb-3", "group", "platform", "operator"),
  binding("rb-4", "group", "/eng/dev", "operator", ["cl-a"]),
  binding("rb-5", "user", "us-1", "operator", ["cl-a"]),
  binding("rb-6", "group", "/eng/dev", "viewer"),
  binding("rb-7", "user", "us-1", "viewer"),
  binding("rb-8", "group", "5f2c8a1e-7b3d-4c9a", "viewer", ["cl-a"]),
];
const groups = ["ops", "platform", "/eng/dev"].map((name) => ({ name, users: 2, lastSignInAt: now }));

const tokens = [{ id: "tok-1", description: "CI of the platform repo", role: "operator", scope: "fleet", clusterIds: [], createdAt: now, expiresAt: "2027-02-19T10:00:00Z" }];

// What a cluster of three machines shows as its components: the control
// plane, etcd, the kubelet and the usual workloads of kube-system.
const readComponents = {
  clusterId: "cl-a",
  kubernetes: "read",
  talosNotRead: [] as string[],
  observedAt: "2026-11-20T08:00:00Z",
  components: [
    ...["kube-apiserver", "kube-controller-manager", "kube-scheduler"].map((name) => ({ name, kind: "staticPod", source: "talos", versions: ["v1.35.0"], images: [`registry.k8s.io/${name}:v1.35.0`], ready: 3, desired: 3, state: "healthy" })),
    { name: "etcd", kind: "service", source: "talos", versions: ["3.6.5"], images: [], ready: 3, desired: 3, state: "healthy" },
    { name: "kubelet", kind: "service", source: "talos", versions: ["v1.35.0"], images: [], ready: 3, desired: 3, state: "healthy" },
    { name: "coredns", kind: "deployment", source: "kubernetes", versions: ["v1.12.4"], images: [], ready: 2, desired: 2, state: "healthy" },
    { name: "kube-flannel", kind: "daemonSet", source: "kubernetes", versions: ["v0.27.4"], images: [], ready: 2, desired: 3, state: "degraded" },
    { name: "kube-proxy", kind: "daemonSet", source: "kubernetes", versions: ["v1.35.0"], images: [], ready: 3, desired: 3, state: "healthy" },
  ],
};

function json(status: number, body: unknown): Response {
  return new Response(status === 204 ? null : JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

/** The cluster the stand-in hub answers with: alpha, or a test's form of it. */
let shownCluster: object = alpha;
let shownComponents: object = readComponents;

/** The cluster's intent and the agent's reports against it; null for a cluster with none. */
const intent = { id: "in-1", clusterId: "cl-a", patches: "machine:\n  time:\n    servers: [time.example]\n", version: 4, digest: `sha256:${"0".repeat(64)}`, savedBy: { kind: "user", id: "us-1" }, savedAt: now, createdAt: now, etag: "e-4" };
const intentPaths = [
  { position: 1, document: "v1alpha1", path: "machine.time.servers", matches: 2, differs: 0, absent: 0, invalid: 0, notCompared: 1 },
  { position: 2, document: "v1alpha1", path: "machine.network.nameservers", matches: 1, differs: 1, absent: 0, invalid: 0, notCompared: 1 },
  { position: 3, document: "KubeletConfig", path: "extraArgs.rotate-server-certificates", matches: 1, differs: 0, absent: 0, invalid: 1, notCompared: 1 },
];
const intentReport = (machineId: string, hostname: string, states: string[], comparison = "current") => ({
  machineId, clusterId: "cl-a", hostname, comparison, intentVersion: 4, intentDigest: intent.digest, talosVersion: "v1.14.5", reportedAt: now,
  paths: intentPaths.map((p, i) => ({ document: p.document, path: p.path, state: states[i], ...(states[i] === "invalid" ? { message: "KubeletConfig: extraArgs is also set in machine.kubelet.extraArgs" } : {}) })),
});
const allReports = [
  intentReport("mc-1", "alpha-cp-1", ["matches", "differs", "invalid"]),
  intentReport("mc-2", "alpha-cp-2", ["matches", "matches", "matches"]),
  { ...intentReport("mc-3", "alpha-cp-3", []), comparison: "outdated", intentVersion: 3 },
];
let shownIntent: object | null = intent;
/** The agent's reports against the intent: some differ, or a test's set. */
let intentReports: object[] = allReports;

/** The cluster's apply requests, newest first. */
let shownRequests: Record<string, unknown>[] = [];

/** The cluster's upgrade requests, newest first, and the versions it may be upgraded to. */
let shownUpgrades: Record<string, unknown>[] = [];
/** The machines of the cluster's list, for the upgrade tests only: other screens keep the empty list they were measured on. */
let clusterMachines: object[] | null = null;
const upgradeChecks = {
  path: { result: "pass", reason: "supported" },
  kubernetes: { result: "pass", reason: "supported" },
  etcd: { result: "pass", reason: "healthy" },
  agent: { result: "pass", reason: "runsUpgrades" },
  open: { result: "pass", reason: "nothingOpen" },
};
const upgradeTargets = {
  clusterId: "cl-a", kind: "talos", source: "factory", listedAt: now, stale: false, observedAt: now, truncated: false, notChecked: ["installer", "disruptionBudgets"],
  versions: [
    { version: "v1.15.1", relation: "nextMinor", newestPatch: true, checks: { ...upgradeChecks, kubernetes: { result: "fail", reason: "notSupported", machines: 3 } } },
    { version: "v1.14.7", relation: "patch", newestPatch: true, checks: upgradeChecks },
    { version: "v1.14.6", relation: "patch", newestPatch: false, checks: upgradeChecks },
  ],
};

const kubeUpgradeTargets = {
  ...upgradeTargets,
  kind: "kubernetes",
  source: "release",
  notChecked: ["removedApis", "disruptionBudgets", "removedFlags", "imageSignatures"],
  versions: [
    { version: "v1.37.2", relation: "nextMinor", newestPatch: true, checks: upgradeChecks },
    { version: "v1.36.5", relation: "patch", newestPatch: true, checks: upgradeChecks },
  ],
};

/** The cluster's history as the mock-up shows it: a change by hand, an apply, two versions. */
const history = [
  { kind: "change", id: "ch-1", at: later, machineId: "mc-1", paths: [{ path: "machine.kubelet.extraArgs.max-pods", change: "changed" }], pathsLeftOut: 0, throughMinosd: false },
  {
    kind: "apply", id: "ar-1", at: now,
    request: { id: "ar-1", clusterId: "cl-a", intentVersion: 4, state: "done", cancelRequested: false, requestedBy: { kind: "user", id: "us-1" }, createdAt: now, updatedAt: now, startedAt: now, endedAt: later,
      machines: [{ machine: "10.0.0.7", controlPlane: true, state: "confirmed" }, { machine: "10.0.0.8", controlPlane: true, state: "confirmed" }] },
  },
  { kind: "version", id: "version-4", at: now, version: 4, savedBy: { kind: "user", id: "us-1" }, comparedWith: 3,
    paths: [{ document: "v1alpha1", path: "machine.time.servers", name: "Specifies time (NTP) servers to use for setting the system time", change: "changed", value: '["time.example"]' }], pathsLeftOut: 0 },
  { kind: "version", id: "version-3", at: now, version: 3, savedBy: { kind: "user", id: "us-1" }, pathsNotShown: "previousNotKept", paths: [], pathsLeftOut: 0 },
];

/** The cluster's settings as variant A of the settings mock-up shows them. */
const shownSettings = {
  clusterId: "cl-a", observedAt: now, read: "reported", machines: 6, notRead: [], tooMany: false,
  sections: [
    { name: "v1alpha1 machine.nodeLabels", settings: [
      { document: "v1alpha1", path: "machine.nodeLabels{=team}", kind: "label", machines: 6, differs: 0, moreVariants: false, variants: [{ value: "payments", machines: 6, machineIds: [] }] },
      { document: "v1alpha1", path: "machine.nodeLabels{=gpu}", kind: "label", machines: 1, differs: 0, moreVariants: false, variants: [{ value: "true", machines: 1, machineIds: [] }] },
    ] },
    { name: "v1alpha1 machine.kubelet", settings: [
      { document: "v1alpha1", path: "machine.kubelet.extraArgs{=max-pods}", kind: "text", machines: 6, differs: 0, moreVariants: false, variants: [{ machines: 6, machineIds: [] }] },
      { document: "v1alpha1", path: "machine.kubelet.extraArgs{=rotate-server-certificates}", kind: "text", machines: 4, differs: 2, moreVariants: false, variants: [{ machines: 2, machineIds: [] }, { machines: 2, machineIds: ["mc-1", "mc-2"] }] },
    ] },
    { name: "v1alpha1 machine.time", settings: [
      { document: "v1alpha1", path: "machine.time.servers", kind: "list", machines: 6, differs: 0, moreVariants: false, variants: [{ machines: 6, machineIds: [] }] },
    ] },
  ],
};

/** The hub's proposal for importing the cluster's configuration: a base, a role layer, one machine's patch, what is left out. */
const importProposal = {
  clusterId: "cl-a", observedAt: now, machines: 3, controlPlanes: 3, workers: 0,
  parts: [
    { patches: "machine:\n  features:\n    hostDNS:\n      enabled: true\n  nodeLabels:\n    team: payments\n", paths: 2, machines: 3 },
    { target: { kind: "role", role: "controlplane" }, patches: "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  node-role.kubernetes.io/control-plane: \"\"\n", paths: 1, machines: 3 },
    { target: { kind: "machine", machineId: "mc-1" }, patches: "machine:\n  nodeLabels:\n    disk: nvme\n", paths: 1, machines: 1 },
  ],
  refusedParts: [],
  layersNotProposed: 0,
  leftOut: [
    { document: "v1alpha1", path: "machine.kubelet.extraArgs{=max-pods}", reason: "digest", machines: 3 },
    { document: "v1alpha1", path: "machine.kubelet.image", reason: "image", machines: 3 },
  ],
};

/** Who the stand-in hub says is signed in: an admin of the fleet, or a test's viewer. */
let shownMe: Caller = fleetAdmin;

/** Answers every read with the one cluster; a write gets what `write` answers, or fails as a lost answer. */
function hub(write?: (method: string, path: string) => Response | undefined) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const at = new URL(String(url), location.origin);
      const path = at.pathname;
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        const res = write?.(method, path);
        if (res) return res;
        throw new TypeError("network down");
      }
      if (path === `${api}/clusters`) return json(200, { items: [shownCluster] });
      if (path === `${api}/clusters/cl-a`) return json(200, shownCluster);
      if (path === `${api}/clusters/cl-a/health`) return json(200, { clusterId: "cl-a", status: "healthy", conditions: [], etcdMembers: [] });
      if (path === `${api}/clusters/cl-a/components`) return json(200, shownComponents);
      if (path === `${api}/clusters/cl-a/join-tokens`) return json(200, { items: joinTokens });
      if (path === `${api}/machines/mc-1`) return json(200, machine);
      if (path === `${api}/clusters/cl-a/intent`) return shownIntent ? json(200, shownIntent) : json(404, { title: "Not Found", status: 404, detail: "the cluster has no intent" });
      if (path === `${api}/clusters/cl-a/intent/paths`) return json(200, { items: shownIntent ? intentPaths : [] });
      if (path === `${api}/clusters/cl-a/intent/reports`) return json(200, { items: shownIntent ? intentReports : [] });
      if (path === `${api}/clusters/cl-a/apply-requests`) return json(200, { items: shownRequests });
      if (path === `${api}/clusters/cl-a/history`) return json(200, { items: history });
      if (path === `${api}/clusters/cl-a/upgrade-targets`) return json(200, at.searchParams.get("kind") === "kubernetes" ? kubeUpgradeTargets : upgradeTargets);
      if (clusterMachines && path === `${api}/clusters/cl-a/machines`) return json(200, { items: clusterMachines });
      if (path === `${api}/clusters/cl-a/upgrade-requests`) return json(200, { items: shownUpgrades });
      if (path.startsWith(`${api}/clusters/cl-a/upgrade-requests/`)) {
        const r = shownUpgrades.find((x) => x.id === path.slice(path.lastIndexOf("/") + 1));
        return r ? json(200, r) : json(404, { title: "Not Found", status: 404 });
      }
      if (path === `${api}/clusters/cl-a/settings`) return json(200, shownSettings);
      if (path === `${api}/clusters/cl-a/intent/import-proposal`) return json(200, importProposal);
      if (path.endsWith("attach-inventory.gen.json")) return json(200, inventoryData);
      if (path.startsWith(`${api}/clusters/cl-a/apply-requests/`)) {
        const r = shownRequests.find((x) => x.id === path.slice(path.lastIndexOf("/") + 1));
        return r ? json(200, r) : json(404, { title: "Not Found", status: 404 });
      }
      if (path === `${api}/machines/mc-1/intent-report`) return json(200, shownIntent ? allReports[0] : { ...allReports[0], comparison: "none", paths: [] });
      if (path === `${api}/tokens`) return json(200, { items: tokens });
      if (path === `${api}/me`) return json(200, shownMe);
      if (path === `${api}/role-bindings`) return json(200, { items: bindings });
      if (path === `${api}/users`) return json(200, { items: users });
      if (path === `${api}/users/us-1`) return json(200, users[0]);
      if (path === `${api}/groups`) return json(200, { items: groups });
      // A cluster keeps no description unless a test gives one.
      if (path.endsWith("/description")) return json(404, { title: "Not Found", status: 404, detail: "the cluster keeps no description" });
      return json(200, { items: [] });
    }),
  );
}

function show(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/" element={<Overview />} />
          <Route path="/clusters" element={<Clusters />} />
          <Route path="/clusters/:id" element={<ClusterSummary />} />
          <Route path="/clusters/:id/machines" element={<ClusterMachines />} />
          <Route path="/clusters/:id/changes" element={<ClusterChanges />} />
          <Route path="/clusters/:id/attachment" element={<ClusterAttachment />} />
          <Route path="/clusters/:id/intent" element={<ClusterIntent />} />
          <Route path="/clusters/:id/intent/edit" element={<ClusterIntentEdit />} />
          <Route path="/clusters/:id/intent/import" element={<ClusterIntentImport />} />
          <Route path="/clusters/:id/intent/config-import" element={<ClusterConfigImport />} />
          <Route path="/clusters/:id/intent/requests" element={<ClusterApply />} />
          <Route path="/clusters/:id/intent/requests/:rid" element={<ClusterApply />} />
          <Route path="/clusters/:id/upgrades" element={<ClusterUpgrades />} />
          <Route path="/clusters/:id/upgrades/new" element={<ClusterUpgradeNew />} />
          <Route path="/clusters/:id/upgrades/:uid" element={<ClusterUpgrades />} />
          <Route path="/clusters/:id/history" element={<ClusterHistory />} />
          <Route path="/clusters/:id/access" element={<ClusterAccess />} />
          <Route path="/clusters/:id/settings" element={<ClusterSettings />} />
          <Route path="/machines" element={<Machines />} />
          <Route path="/machines/:id" element={<MachineDetail />} />
          <Route path="/changes" element={<Changes />} />
          <Route path="/access" element={<Access />} />
          <Route path="/access/people" element={<Access />} />
          <Route path="/access/bindings" element={<Access />} />
          <Route path="/access/users" element={<Access />} />
          <Route path="/access/tokens" element={<Access />} />
          <Route path="/access/audit" element={<Access />} />
          <Route path="/access/users/:id" element={<AccessUser />} />
          <Route path="/settings" element={<Settings />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** The screen once every read has answered: a heading, and nothing still loading. */
async function settled(path: string): Promise<Element> {
  const { container } = show(path);
  await screen.findByRole("heading", { level: 1 });
  await waitFor(() => expect(container.textContent).not.toContain("Loading"));
  await act(() => new Promise((r) => setTimeout(r, 20)));
  return container;
}

afterEach(() => {
  vi.unstubAllGlobals();
  shownCluster = alpha;
  shownComponents = readComponents;
  shownMe = fleetAdmin;
  shownIntent = intent;
  shownRequests = [];
  shownUpgrades = [];
  clusterMachines = null;
  intentReports = allReports;
});

function report(name: string, c: Count) {
  // One line per screen in the test's output, for the record of a change.
  console.info(`words ${name}: view ${c.view}, folds ${c.fold}, dialogs ${c.dialog}`);
}

function longSentences(c: Count) {
  return sentences(c.blocks)
    .filter((s) => s.n > SENTENCE)
    .map((s) => `${s.region} ${s.n}: ${s.text}`);
}

// ---------------------------------------------------------------- the budget

describe("the word budget of each screen", () => {
  it.each(Object.keys(CAPS).filter((k) => k.startsWith("/")))("%s", async (path) => {
    hub();
    const root = await settled(path);
    const c = countWords(root, { skip: "[data-frame]" });
    report(path, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, `first view of ${path}`).toBeLessThanOrEqual(CAPS[path] ?? 0);
  });

  it("the cluster frame, counted once", async () => {
    hub();
    const root = await settled("/clusters/cl-a");
    const c = countWords(root, { only: "[data-frame]" });
    report("cluster frame", c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view).toBeLessThanOrEqual(CAPS["cluster frame"] ?? 0);
  });
});

// A cluster whose agent said goodbye is shown as detached by its owner,
// within the same budget as a connected one.
describe("the word budget with a cluster detached by its owner", () => {
  const detached = { ...alpha, attachment: { ...alpha.attachment, state: "detached" } };
  it.each(["/", "/clusters", "/clusters/cl-a", "/clusters/cl-a/attachment", "/clusters/cl-a/changes"])("%s", async (path) => {
    shownCluster = detached;
    hub();
    const root = await settled(path);
    const c = countWords(root, { skip: "[data-frame]" });
    report(`${path}, detached`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, `first view of ${path}`).toBeLessThanOrEqual(CAPS[path] ?? 0);
    if (path === "/clusters/cl-a/attachment" || path === "/clusters/cl-a/changes") {
      expect(root.textContent).toContain("Detached by the owner");
    }
    if (path === "/clusters/cl-a") {
      expect(root.textContent).toContain("detached");
    }
  });
});

// The notes under a cluster's components: each is shown when its state is
// there, no longer than a short sentence, and the summary stays within its
// cap and the words of the notes it shows.
describe("the notes of a cluster's components", () => {
  const variants: Record<string, { data: object; says: string[] }> = {
    denied: { data: { ...readComponents, kubernetes: "denied" }, says: ["attach again to add the agent's Role there"] },
    failed: { data: { ...readComponents, kubernetes: "failed" }, says: ["kube-system could not be read"] },
    tooMany: { data: { ...readComponents, kubernetes: "tooMany" }, says: ["the first 256 are shown"] },
    notReported: { data: { ...readComponents, kubernetes: "notReported" }, says: ["The agent is older than the hub: attach again to see every component."] },
    talosNotRead: {
      data: { ...readComponents, talosNotRead: ["etcdStatus", "kubeletStatus", "services", "staticPods"] },
      says: [
        "Talos did not answer for the static pods: those rows are unknown.",
        "Talos did not answer for its services: etcd or the kubelet is unknown.",
        "Talos did not answer for etcd status: its version is missing.",
        "Talos did not answer for kubelet status: its image is missing.",
      ],
    },
    "notReported and talosNotRead": { data: { ...readComponents, kubernetes: "notReported", talosNotRead: ["services"] }, says: ["The agent is older than the hub", "Talos did not answer for its services"] },
  };
  it.each(Object.keys(variants))("%s", async (name) => {
    const v = variants[name] as { data: object; says: string[] };
    shownComponents = v.data;
    hub();
    const root = await settled("/clusters/cl-a");
    const notes = [...root.querySelectorAll("section[aria-labelledby='comp-h'] p.dim")].map((p) => p.textContent ?? "");
    for (const want of v.says) {
      expect(notes.some((n) => n.includes(want)), `${name}: the notes ${JSON.stringify(notes)} do not say ${want}`).toBe(true);
    }
    const c = countWords(root, { skip: "[data-frame]" });
    report(`/clusters/cl-a, components ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    const noteWords = notes.reduce((n, t) => n + (t.match(WORD)?.length ?? 0), 0);
    for (const n of notes) {
      expect(n.match(WORD)?.length ?? 0, `a note of ${name}: ${n}`).toBeLessThanOrEqual(15);
    }
    expect(c.view, `first view with the notes of ${name}`).toBeLessThanOrEqual((CAPS["/clusters/cl-a"] ?? 0) + noteWords);
  });

  it("no note when everything was read", async () => {
    hub();
    const root = await settled("/clusters/cl-a");
    expect(root.querySelectorAll("section[aria-labelledby='comp-h'] p.dim").length).toBe(0);
  });
});

// ---------------------------------------------------------------- dialogs and messages

/** The words of every dialog open now, and of the messages on the page. */
function shown(name: string): string[] {
  const c = countWords(document.body, { skip: "[data-frame]" });
  report(name, c);
  return longSentences(c);
}

const issuedJoin = { id: "jt-3", clusterId: "cl-a", state: "active", createdAt: now, expiresAt: later, secret: "minosd_join_value" };
const issuedToken = { ...tokens[0], id: "tok-2", secret: "minosd_token_value" };

describe("no sentence over the limit after an action", () => {
  it("on a cluster's attachment tab", async () => {
    hub((m, p) => (m === "POST" && p.endsWith("/join-tokens") ? json(201, issuedJoin) : undefined));
    await settled("/clusters/cl-a/attachment");
    const long: string[] = [];
    fireEvent.click(screen.getByRole("button", { name: "Create a join token" }));
    await screen.findByRole("alertdialog", { name: "Join token for alpha" });
    long.push(...shown("attachment, join token shown once"));
    fireEvent.click(screen.getByRole("button", { name: "I have copied it" }));
    fireEvent.click(screen.getByRole("button", { name: /^Revoke\s*jt-1$/ }));
    long.push(...shown("attachment, revoke"));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(long).toEqual([]);
  });

  it("on a cluster's attachment tab, when the answer is lost", async () => {
    hub();
    await settled("/clusters/cl-a/attachment");
    fireEvent.click(screen.getByRole("button", { name: "Create a join token" }));
    await screen.findByText(/answer was lost/);
    expect(shown("attachment, answer lost")).toEqual([]);
  });

  it("on the tokens tab", async () => {
    hub((m, p) => (m === "POST" && p === `${api}/tokens` ? json(201, issuedToken) : undefined));
    await settled("/access/tokens");
    const long: string[] = [];
    fireEvent.change(screen.getByLabelText("For"), { target: { value: "ci" } });
    fireEvent.click(screen.getByRole("button", { name: "Create a token" }));
    await screen.findByRole("alertdialog", { name: /^Token: / });
    long.push(...shown("tokens, shown once"));
    // The list draws no row without a layout, so its revoke dialog is not reached here.
    expect(long).toEqual([]);
  });

  it("on the tokens tab, when the answer is lost", async () => {
    hub();
    await settled("/access/tokens");
    fireEvent.change(screen.getByLabelText("For"), { target: { value: "ci" } });
    fireEvent.click(screen.getByRole("button", { name: "Create a token" }));
    await screen.findByText(/answer was lost/);
    expect(shown("tokens, answer lost")).toEqual([]);
  });
});

describe("the word budget of who is signed in", () => {
  const me: Caller = {
    kind: "user",
    userId: "us-1",
    person: { issuer: "urn:example:idp", subject: "s-1", email: "sam@example.org", groups: ["contractors", "eu-staff"] },
    grants: [
      { role: "admin", scope: "fleet", clusterIds: [] },
      { role: "operator", scope: "clusters", clusterIds: ["cl-a", "cl-b"] },
      { role: "viewer", scope: "clusters", clusterIds: ["cl-c"] },
    ],
    expiresAt: "2026-11-24T18:40:00Z",
  };
  const states: Record<string, () => ReactElement> = {
    "1. not signed in": () => <SignIn back="/clusters/prod-eu" />,
    "2. signed in, the top bar": () => <WhoAmI me={me} />,
    "3. no role": () => <NoRole me={{ ...me, grants: [] }} />,
    "4. the hub not answering": () => (
      <Unreachable error={new ApiError(503, { title: "Service Unavailable", status: 503, detail: "the identity provider cannot be reached; try again shortly" })} onRetry={() => {}} busy={false} />
    ),
    "5. signed out": () => <SignedOut />,
    "5. signed out, not recorded": () => <SignedOut unrecorded />,
    "6. sign-out did not finish": () => <SignOutFailed />,
  };
  it.each(Object.keys(SESSION_CAPS))("%s", (name) => {
    const State = states[name]!;
    const { container } = render(
      <MemoryRouter>
        <State />
      </MemoryRouter>,
    );
    const c = countWords(container);
    report(name, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view).toBeLessThanOrEqual(SESSION_CAPS[name]!);
  });
});

// The bell's list: its heading and its one action; the notifications are
// rows (data: a cluster's name, what happened, when). Its count plus 10%.
describe("the word budget of the bell", () => {
  const items = [
    { id: "2", sequence: 2, at: "2026-12-02T10:00:00Z", clusterId: "cl-a", kind: "applyEnded" as const, outcome: "failed" as const, applyRequestId: "ar-1" },
    { id: "1", sequence: 1, at: "2026-12-02T09:00:00Z", clusterId: "cl-a", kind: "disconnected" as const },
  ];
  it.each([
    ["with notifications", items, 5],
    ["with none", [], 7],
  ] as const)("%s", (name, shownItems, cap) => {
    const { container } = render(
      <MemoryRouter>
        <BellItems items={[...shownItems]} names={new Map([["cl-a", "alpha"]])} readThrough={1} now={0} failed={false} busy={false} onMarkAll={() => {}} onPick={() => {}} />
      </MemoryRouter>,
    );
    const c = countWords(container);
    report(`the bell, ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view).toBeLessThanOrEqual(cap);
  });
});

// A viewer or an operator sees their own access only: the read-only
// state, at its design's count plus 10%.
describe("the word budget of access for someone who is not a fleet admin", () => {
  it("/access, an operator", async () => {
    shownMe = { ...fleetAdmin, grants: [{ role: "operator", scope: "fleet", clusterIds: [] }, { role: "viewer", scope: "clusters", clusterIds: ["cl-a"] }] };
    hub();
    const root = await settled("/access");
    const c = countWords(root);
    report("/access, an operator", c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view).toBeLessThanOrEqual(42); // 38 + 10%
  });
});

// Digits beside a tab read as counts of something waiting: a tab says its
// name only, and its key is in a tooltip, in aria-keyshortcuts and in the
// keys dialog. A cluster's pages are the tree of the navigation, tested
// with the shell (src/shell/Shell.test.tsx).
describe("the keys of the tab strips", () => {
  it.each(["/access", "/access, an operator"])("%s", async (name) => {
    if (name.endsWith("operator")) {
      shownMe = { ...fleetAdmin, grants: [{ role: "operator", scope: "fleet", clusterIds: [] }] };
    }
    hub();
    const root = await settled(name.split(",")[0] ?? name);
    const strip = root.querySelector("nav.tabs");
    expect(strip).not.toBeNull();
    expect(strip?.querySelectorAll("kbd")).toHaveLength(0);
    const help = listedKeys();
    const links = [...(strip?.querySelectorAll("a") ?? [])];
    expect(links.length).toBeGreaterThan(1);
    links.forEach((a, i) => {
      const digit = String(i + 1);
      expect(a.getAttribute("aria-keyshortcuts")).toBe(digit);
      expect(a.getAttribute("title")).toBe(`Press ${digit}`);
      expect(a.textContent?.trim().startsWith(digit), a.textContent ?? "").toBe(false);
      expect(help.has(digit), digit).toBe(true);
    });
  });
});

describe("no sentence over the limit in the access forms and dialogs", () => {
  it("on the access tab", async () => {
    hub();
    await settled("/access/bindings");
    const long: string[] = [];
    fireEvent.click(screen.getByRole("button", { name: /^Add access/ }));
    fireEvent.click(screen.getByRole("radio", { name: "Chosen clusters" }));
    fireEvent.change(screen.getByRole("combobox", { name: "Group, as the provider sends it" }), { target: { value: "platfrom" } });
    await screen.findByText(/No sign-in has sent this group/);
    long.push(...shown("access, give access"));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Remove ops's admin" }));
    await screen.findByRole("alertdialog", { name: "Remove ops's admin?" });
    long.push(...shown("access, remove own admin"));
    expect(long).toEqual([]);
  });

  it("on a user's page", async () => {
    hub();
    await settled("/access/users/us-1");
    fireEvent.click(screen.getByRole("button", { name: "Delete…" }));
    await screen.findByRole("alertdialog", { name: "Delete Dana Kim?" });
    expect(shown("user, delete")).toEqual([]);
  });
});

// A cluster's intent: the empty tab (at its design's count plus 10%),
// the summary and a machine's page with no intent, and the refusal of a save.
describe("the word budget of a cluster's intent", () => {
  it("/clusters/cl-a/intent, nothing declared", async () => {
    shownIntent = null;
    hub();
    const root = await settled("/clusters/cl-a/intent");
    const c = countWords(root, { skip: "[data-frame]" });
    report("/clusters/cl-a/intent, nothing declared", c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view).toBeLessThanOrEqual(42); // 33 + 10%, then "Add a patch…" for a targeted layer (3 words), then "Import from the cluster" (4): 42 measured
  });

  it.each(["/clusters/cl-a", "/machines/mc-1"])("%s, nothing declared", async (path) => {
    shownIntent = null;
    hub();
    const root = await settled(path);
    const c = countWords(root, { skip: "[data-frame]" });
    report(`${path}, nothing declared`, c);
    expect(c.view).toBeLessThanOrEqual(CAPS[path] ?? 0);
  });

  it("a refused save", async () => {
    hub((m) =>
      m === "PUT"
        ? json(422, {
            title: "Unprocessable Entity",
            status: 422,
            detail: "the intent's text was refused; refused lists the parts by line, path and reason",
            refused: [
              { line: 18, path: "cluster.secretboxEncryptionSecret", reason: "redactedPath" },
              { line: 24, reason: "secretField" },
              { line: 33, reason: "json6902" },
              { line: 40, path: "machine.kubelet.image", reason: "keyMaterial" },
              { line: 44, reason: "notYaml" },
              { line: 46, reason: "notConfigDocument" },
              { line: 48, reason: "empty" },
              { line: 50, path: "machine.$patch", reason: "patchDirective" },
              { line: 52, reason: "limit" },
            ],
          })
        : undefined,
    );
    await settled("/clusters/cl-a/intent/edit");
    fireEvent.click(screen.getByRole("button", { name: /^Review/ }));
    fireEvent.click(screen.getByRole("button", { name: /Save as version 5/ }));
    await screen.findByRole("alert");
    expect(shown("intent, a refused save")).toEqual([]);
  });
});

// Applying the intent, all inside the Intent tab. Each state may say at
// most the intent tab's own cap without applying (51) plus what the design
// of that state counted over its apply area, in the same way (the word
// counter).
describe("the word budget of applying", () => {
  const TAB = 51;
  const MOCK: Record<string, number> = {
    observe: 79, report: 45, ready: 37, matches: 45, viewer: 41, confirm: 133, pending: 27, running: 57, stopping: 62,
    done: 75, failed: 155, "failed-refused": 152, "failed-unsure": 151, "failed-intent": 71, canceled: 111, lost: 142, nottaken: 77,
    "r-applyOff": 151, "r-agentObserves": 184, "r-intentNotCurrent": 158, "r-intentRefused": 149, "r-requestOpen": 149, "r-ended": 61, history: 98,
  };
  // Words the design did not have: the line that Report only cancels an open request (7), the
  // window named as 2 or 5 min and how long a machine has been under its try,
  // and a cancel heard by the agent.
  const REVIEW: Record<string, number> = { pending: 7, running: 15, stopping: 15 };
  // The Configuration page says more than the tab: the cards of the parts of the version, of what reaches each
  // machine, of which part wins and of the commands, 55 words on the stand-in.
  const PAGE: Record<string, number> = { observe: 0, report: 55, ready: 55, matches: 55, viewer: 55 };
  // The page before applying, where the observe step is not shown, holds a
  // lower cap of its own, measured, with the page's own header (the
  // version's badge, when and by whom it was saved, Versions).
  const PRE: Record<string, number> = { report: 125, ready: 112, matches: 115 };
  const manage = (apply: string) => ({ ...alpha, apply, attachment: { ...alpha.attachment, mode: "manage" } });
  const m = (addr: string, id: string | undefined, cp: boolean, state: string, reason?: string) => ({
    machine: addr, ...(id ? { machineId: id } : {}), controlPlane: cp, state, ...(reason ? { reason } : {}), startedAt: now, ...(state !== "applying" && state !== "pending" && state !== "skipped" ? { endedAt: now } : {}),
  });
  const r = (over: Record<string, unknown>) => ({
    id: "ar-1", clusterId: "cl-a", intentVersion: 4, state: "running", cancelRequested: false, requestedBy: { kind: "user", id: "us-1" },
    createdAt: now, updatedAt: now, sentAt: now, startedAt: now, machines: [] as object[], ...over,
  });
  const run = [m("10.0.0.7", "mc-1", true, "confirmed"), m("10.0.0.8", "mc-2", true, "applying"), m("10.0.0.9", "mc-3", true, "pending")];
  const halted = (first: object) => [m("10.0.0.7", "mc-1", true, "confirmed"), first, m("10.0.0.9", "mc-3", true, "skipped", "halted")];
  const states: [string, string, object, Record<string, unknown>[]][] = [
    ["observe", "/clusters/cl-a/intent", alpha, []],
    ["report", "/clusters/cl-a/intent", manage("report"), []],
    ["ready", "/clusters/cl-a/intent", manage("onRequest"), []],
    ["matches", "/clusters/cl-a/intent", manage("onRequest"), []],
    ["pending", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "pending", sentAt: undefined, startedAt: undefined })]],
    ["running", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ machines: run })]],
    ["stopping", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ cancelRequested: true, canceledBy: { kind: "user", id: "us-1" }, machines: run })]],
    ["done", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "done", endedAt: later, machines: [m("10.0.0.7", "mc-1", true, "confirmed"), m("10.0.0.8", "mc-2", true, "confirmed"), m("10.0.0.9", "mc-3", true, "refused", "noChange")] })]],
    ["failed", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "failed", reason: "machineNotConfirmed", endedAt: later, machines: halted(m("10.0.0.8", "mc-2", true, "rolledBack", "gatesFailed")) })]],
    ["failed-refused", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "failed", reason: "machineNotConfirmed", endedAt: later, machines: [m("10.0.0.7", "mc-1", true, "refused", "fieldNotLive"), m("10.0.0.8", "mc-2", true, "skipped", "halted"), m("10.0.0.9", "mc-3", true, "skipped", "halted")] })]],
    ["failed-unsure", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "failed", reason: "machineNotConfirmed", endedAt: later, machines: halted(m("10.0.0.8", "mc-2", true, "failed", "rollbackNotSeen")) })]],
    ["failed-intent", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "failed", reason: "intentChanged", startedAt: undefined, endedAt: later })]],
    ["canceled", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "canceled", reason: "canceled", canceledBy: { kind: "user", id: "us-1" }, endedAt: later, machines: [m("10.0.0.7", "mc-1", true, "confirmed"), m("10.0.0.8", "mc-2", true, "rolledBack", "canceled"), m("10.0.0.9", "mc-3", true, "skipped", "canceled")] })]],
    ["lost", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "failed", reason: "agentLost", endedAt: later, machines: run })]],
    ["nottaken", "/clusters/cl-a/intent/requests/ar-1", manage("onRequest"), [r({ state: "failed", reason: "notTaken", sentAt: undefined, startedAt: undefined, endedAt: later })]],
    ["history", "/clusters/cl-a/intent/requests", manage("onRequest"), [r({ state: "done", endedAt: later }), r({ id: "ar-0", state: "failed", reason: "agentLost", endedAt: later })]],
  ];
  it.each(states)("%s", async (name, path, cluster, requests) => {
    shownCluster = cluster;
    shownRequests = requests;
    if (name === "matches") {
      intentReports = ["mc-1", "mc-2", "mc-3"].map((id, i) => intentReport(id, `alpha-cp-${i + 1}`, ["matches", "matches", "matches"]));
    }
    hub();
    const root = await settled(path);
    await screen.findByRole("heading", { name: name === "history" ? "Apply requests" : path.includes("/requests/") ? "Apply of v4" : "Declared" });
    const c = countWords(root, { skip: "[data-frame]" });
    report(`apply: ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, name).toBeLessThanOrEqual(TAB + (MOCK[name] ?? 0) + (REVIEW[name] ?? 0) + (PAGE[name] ?? 0));
    if (PRE[name]) {
      expect(c.view, `${name}, without the observe step`).toBeLessThanOrEqual(PRE[name] ?? 0);
    }
  });

  it("viewer", async () => {
    shownCluster = manage("onRequest");
    shownMe = { ...fleetAdmin, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }] };
    hub();
    const root = await settled("/clusters/cl-a/intent");
    await screen.findAllByText(/Your role views only/);
    const c = countWords(root, { skip: "[data-frame]" });
    report("apply: viewer", c);
    expect(c.view).toBeLessThanOrEqual(TAB + (MOCK.viewer ?? 0) + (PAGE.viewer ?? 0));
  });

  it.each(["", "applyOff", "agentObserves", "intentNotCurrent", "intentRefused", "requestOpen"])("confirm %s", async (conflict) => {
    shownCluster = manage("onRequest");
    hub((method) => (method === "POST" ? json(409, { title: "Conflict", status: 409, conflict }) : undefined));
    const root = await settled("/clusters/cl-a/intent");
    fireEvent.click(await screen.findByRole("button", { name: /^Apply version 4 to \d+ machines?…/ }));
    await screen.findByRole("heading", { name: "Apply version 4?" });
    if (conflict) {
      fireEvent.click(screen.getByRole("button", { name: /^Apply version 4 to / }));
      await screen.findByRole("alert");
    }
    const c = countWords(root, { skip: "[data-frame]" });
    const name = conflict ? `r-${conflict}` : "confirm";
    report(`apply: ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, name).toBeLessThanOrEqual(TAB + (MOCK[name] ?? 0));
  });

  it("r-ended", async () => {
    shownCluster = manage("onRequest");
    shownRequests = [r({ state: "sent", startedAt: undefined })];
    hub((method) => (method === "POST" ? json(409, { title: "Conflict", status: 409, conflict: "ended" }) : undefined));
    const root = await settled("/clusters/cl-a/intent/requests/ar-1");
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    await screen.findByRole("alert");
    const c = countWords(root, { skip: "[data-frame]" });
    report("apply: r-ended", c);
    expect(c.view).toBeLessThanOrEqual(TAB + (MOCK["r-ended"] ?? 0));
  });
});

// Upgrading Talos (a wizard of five steps, one per screen, then the page
// of an upgrade). Each step and each state of the page
// is capped at its count when it was built, on a cluster that manages and
// takes requests, three control planes.
describe("the word budget of upgrading", () => {
  const CAPS: Record<string, number> = {
    // The steps: the step bar (ten words) on each, then the step's own; the
    // checks name seven checks, two of them the agent's, each with its words.
    // Options gains the installer's schematic: its label and two choices,
    // and the pauses: a label and three choices where a checkbox was.
    what: 17, version: 48, checks: 118, options: 58, review: 68,
    // Kubernetes: the checks name nine, four of them the agent's or nobody's;
    // options and review say that control planes go first and nothing
    // reboots, and review that the last step syncs the manifests.
    "k-version": 38, "k-checks": 140, "k-options": 74, "k-review": 95,
    // The list, and the page of an upgrade in each state: its header, the
    // progress line, the machines' steps, the Details card, and what a
    // stopped upgrade left with its commands. Running gains Pause after this
    // machine; a pause between steps says the cluster is whole and what
    // Continue runs; a Kubernetes request done by an older agent, what is
    // left to finish; one the agent synced, nothing.
    // The machines' table names its columns and each machine's role. A
    // failed machine whose node may stay cordoned says so, with its kubectl
    // uncordon. A held pause says what each budget asks (its counts).
    list: 37, pending: 51, running: 69, paused: 70, done: 57, failed: 122, stopped: 120, "step-paused": 86, "held-paused": 133, "k-step-paused": 97, "k-done": 85, "k-done-synced": 77,
  };
  const manage = { ...alpha, apply: "onRequest", attachment: { ...alpha.attachment, mode: "manage" } };
  const mu = (addr: string, id: string, state: string, extra: Record<string, unknown> = {}) => ({ machine: addr, machineId: id, controlPlane: true, state, fromVersion: "v1.14.5", startedAt: now, ...extra });
  const u = (over: Record<string, unknown>) => ({
    id: "ur-1", clusterId: "cl-a", kind: "talos", toVersion: "v1.14.7", allowPreRelease: false, drain: true, drainTimeoutSeconds: 600, pauseAfterFirstWorker: false, allowTwoControlPlanes: false,
    state: "running", cancelRequested: false, requestedBy: { kind: "user", id: "us-1" }, createdAt: now, updatedAt: now, startedAt: now, machines: [] as object[], ...over,
  });
  const steps: [string, string, string][] = [
    ["what", "/clusters/cl-a/upgrades/new", "What to upgrade"],
    ["version", "/clusters/cl-a/upgrades/new?step=version&to=v1.14.7", "Version"],
    ["checks", "/clusters/cl-a/upgrades/new?step=checks&to=v1.14.7", "Checks for Talos v1.14.7 on 3 machines"],
    ["options", "/clusters/cl-a/upgrades/new?step=options&to=v1.14.7", "Options"],
    ["review", "/clusters/cl-a/upgrades/new?step=review&to=v1.14.7", "Review"],
    // Kubernetes: the same steps, worded for the kind.
    ["k-version", "/clusters/cl-a/upgrades/new?kind=kubernetes&step=version&to=v1.37.2", "Version"],
    ["k-checks", "/clusters/cl-a/upgrades/new?kind=kubernetes&step=checks&to=v1.37.2", "Checks for Kubernetes v1.37.2 on 3 machines"],
    ["k-options", "/clusters/cl-a/upgrades/new?kind=kubernetes&step=options&to=v1.37.2", "Options"],
    ["k-review", "/clusters/cl-a/upgrades/new?kind=kubernetes&step=review&to=v1.37.2", "Review"],
  ];
  const three = [1, 2, 3].map((i) => ({ ...machine, id: `mc-${i}`, hostname: `alpha-cp-${i}`, addresses: [`10.0.0.${6 + i}`] }));
  it.each(steps)("%s", async (name, path, heading) => {
    shownCluster = manage;
    clusterMachines = three;
    hub();
    const root = await settled(path);
    await screen.findByRole("heading", { name: heading });
    const c = countWords(root, { skip: "[data-frame]" });
    report(`upgrade: ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, name).toBeLessThanOrEqual(CAPS[name] ?? 0);
  });
  const pages: [string, string, Record<string, unknown>[]][] = [
    ["list", "/clusters/cl-a/upgrades", [u({ state: "done", endedAt: later }), u({ id: "ur-0", state: "failed", reason: "drainBlocked", endedAt: later })]],
    ["pending", "/clusters/cl-a/upgrades/ur-1", [u({ state: "pending", startedAt: undefined })]],
    ["running", "/clusters/cl-a/upgrades/ur-1", [u({ machines: [mu("10.0.0.7", "mc-1", "done", { endedAt: later }), mu("10.0.0.8", "mc-2", "draining"), mu("10.0.0.9", "mc-3", "pending")] })]],
    ["paused", "/clusters/cl-a/upgrades/ur-1", [u({ state: "paused", pauseAfterFirstWorker: true, machines: [mu("10.0.0.7", "mc-1", "done", { endedAt: later }), mu("10.0.0.8", "mc-2", "done", { endedAt: later }), mu("10.0.0.9", "mc-3", "pending")] })]],
    ["done", "/clusters/cl-a/upgrades/ur-1", [u({ state: "done", endedAt: later, machines: ["10.0.0.7", "10.0.0.8", "10.0.0.9"].map((a, i) => mu(a, `mc-${i + 1}`, "done", { endedAt: later })) })]],
    ["failed", "/clusters/cl-a/upgrades/ur-1", [u({ state: "failed", reason: "rolledBackByTalos", endedAt: later, machines: [mu("10.0.0.7", "mc-1", "done", { endedAt: later }), mu("10.0.0.8", "mc-2", "rolledBackByTalos", { reason: "rolledBackByTalos", endedAt: later }), mu("10.0.0.9", "mc-3", "skipped", { reason: "halted" })] })]],
    ["stopped", "/clusters/cl-a/upgrades/ur-1", [u({ state: "canceled", reason: "canceled", cancelRequested: true, canceledBy: { kind: "user", id: "us-1" }, endedAt: later, machines: [mu("10.0.0.7", "mc-1", "done", { endedAt: later }), mu("10.0.0.8", "mc-2", "installedNotRebooted", { reason: "canceled", endedAt: later }), mu("10.0.0.9", "mc-3", "skipped", { reason: "canceled" })] })]],
    // Step mode: paused between steps, with the step Continue runs.
    ["step-paused", "/clusters/cl-a/upgrades/ur-1", [u({ state: "paused", pauseAfterEachStep: true, nextStep: { machine: "10.0.0.8", machineId: "mc-2", part: "machine" }, machines: [mu("10.0.0.7", "mc-1", "done", { endedAt: later }), mu("10.0.0.8", "mc-2", "pending"), mu("10.0.0.9", "mc-3", "pending")] })]],
    // Paused on a disruption budget: the held pods under the machine's row.
    ["held-paused", "/clusters/cl-a/upgrades/ur-1", [u({ state: "paused", pausedFor: "drainHeld", nextStep: { machine: "10.0.0.8", machineId: "mc-2", part: "machine" }, machines: [mu("10.0.0.7", "mc-1", "done", { endedAt: later }), mu("10.0.0.8", "mc-2", "pending", { reason: "drainHeld", holds: [{ namespace: "istio-system", pod: "istiod-79d674fb96-b6jkk", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["istiod"], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, always: false, controllerKind: "Deployment", controllerName: "istiod" }] }), mu("10.0.0.9", "mc-3", "pending")] })]],
  ];
  // Kubernetes: paused before a kubelet, done by an older agent with the
  // manifests left to the owner, and done with the manifests synced.
  const kubePages: [string, Record<string, unknown>[]][] = [
    ["k-step-paused", [u({ kind: "kubernetes", toVersion: "v1.37.2", state: "paused", pauseAfterEachStep: true, nextStep: { machine: "10.0.0.7", machineId: "mc-1", part: "kubelet" }, machines: ["10.0.0.7", "10.0.0.8", "10.0.0.9"].map((a, i) => mu(a, `mc-${i + 1}`, "pending")) })]],
    ["k-done", [u({ kind: "kubernetes", toVersion: "v1.37.2", state: "done", endedAt: later, machines: ["10.0.0.7", "10.0.0.8", "10.0.0.9"].map((a, i) => mu(a, `mc-${i + 1}`, "done", { endedAt: later })) })]],
    ["k-done-synced", [u({ kind: "kubernetes", toVersion: "v1.37.2", state: "done", endedAt: later, manifests: { state: "done", machine: "10.0.0.7", endedAt: later }, machines: ["10.0.0.7", "10.0.0.8", "10.0.0.9"].map((a, i) => mu(a, `mc-${i + 1}`, "done", { endedAt: later })) })]],
  ];
  it.each(kubePages)("%s", async (name, upgrades) => {
    shownCluster = manage;
    clusterMachines = three;
    shownUpgrades = upgrades;
    hub();
    const root = await settled("/clusters/cl-a/upgrades/ur-1");
    await screen.findByRole("heading", { name: "Upgrade Kubernetes to v1.37.2" });
    const c = countWords(root, { skip: "[data-frame]" });
    report(`upgrade: ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, name).toBeLessThanOrEqual(CAPS[name] ?? 0);
  });
  it.each(pages)("%s", async (name, path, upgrades) => {
    shownCluster = manage;
    clusterMachines = three;
    shownUpgrades = upgrades;
    hub();
    const root = await settled(path);
    await screen.findByRole("heading", { name: name === "list" ? "Upgrades" : "Upgrade Talos to v1.14.7" });
    const c = countWords(root, { skip: "[data-frame]" });
    report(`upgrade: ${name}`, c);
    expect(longSentences(c)).toEqual([]);
    expect(c.view, name).toBeLessThanOrEqual(CAPS[name] ?? 0);
  });
});

// ---------------------------------------------------------------- the wizards

type WizardOpen = { kind: "add" } | { kind: "connect" | "remove"; id: string };

/** The panel the Clusters screen shows for an address. */
function Wizard({ open, onClose, onRemoved }: { open: WizardOpen; onClose(): void; onRemoved(name: string): void }) {
  return open.kind === "remove" ? <RemovePanel id={open.id} onClose={onClose} onRemoved={onRemoved} /> : <AddPanel id={open.kind === "connect" ? open.id : undefined} onClose={onClose} />;
}

/**
 * The add and remove wizards (a right-side panel): the title, the steps,
 * the body and the buttons, without the commands (data-cmd). Each state is
 * capped at its design's count plus 10%, or at its count when it says more
 * than the design: the wait for Talos's kind
 * and "save, read, apply" in the commands, the Talos line and "skip it" in
 * the remove wizard, every object of the inventory in the folds, values
 * counted as words.
 */
const WIZARD_CAPS: Record<string, { view: number; fold?: number }> = {
  "add-name": { view: 74, fold: 0 }, // 68 + 10%; what attach installs is in minosctl's plan, not in a fold
  "add-name-err": { view: 80, fold: 0 }, // 73 + 10%
  // The attach panel titles three steps (Cluster, Run one line in a terminal, Following the terminal), sums the
  // cluster up once it is added, counts the ticks and says, while the link is unused, that it is shown
  // only in the panel: each state is capped at its count. The folds name the line's inventory and
  // hold minosctl's command with its four fields, for scripts.
  "add-cmd": { view: 132, fold: 47 },
  "add-cmd-113": { view: 131, fold: 46 },
  // Where the hub serves the attach on its agents' address too: the question of which address
  // the machine reaches, then the line on the agents' address with its one sentence and its fold.
  "add-agents": { view: 139, fold: 47 },
  "add-agents-on": { view: 141, fold: 22 },
  // A hub without minosctl: no line, minosctl's command with its four fields in view and why, with
  // where the archives go. A hub whose API runs apart from its link: the line and why the agents'
  // address serves none.
  "add-nominosctl": { view: 158, fold: 22 },
  "add-apart": { view: 160, fold: 47 },
  "add-wait": { view: 109, fold: 22 },
  "add-ok": { view: 87, fold: 22 }, // the six steps of the line, each named
  "add-expired": { view: 95, fold: 22 },
  "add-used": { view: 105, fold: 22 },
  "add-noagent": { view: 129, fold: 22 }, // with the two checks, which name the cluster's kubeconfig and context
  "add-refused": { view: 110, fold: 22 },
  // The remove states: one minosctl detach command with the four fields (the commands by hand are in
  // the documentation, one fold away). The fold names the agent's objects in kube-system, the manage
  // mode's ClusterRole and ClusterRoleBinding of no namespace (two words each), the Nodes ClusterRole and
  // its binding (one word each), and what a manifests
  // sync leaves on the bootstrap manifests. The fold says the namespace goes only when nothing
  // foreign is in it, and marks the four objects only the manage mode makes.
  "rm-cmd": { view: 92, fold: 114 },
  "rm-ok": { view: 90, fold: 114 },
  "rm-silent": { view: 101, fold: 114 },
  "rm-gone": { view: 43, fold: 9 }, // 39 + 10%; the undo of Add's commands one fold away
  "rm-pending": { view: 43, fold: 9 }, // as the cluster that is gone
};

const minutesAgo = (m: number) => new Date(Date.now() - m * 60_000).toISOString();
const inAnHour = () => new Date(Date.now() + 3_600_000).toISOString();

interface Scene {
  cluster: { attachment: { state: string } } & Record<string, unknown>;
  /** What a read of the link answers after it is made; by default it is unused. */
  link?: (made: Record<string, unknown>) => Record<string, unknown>;
  links?: Record<string, unknown>[];
  tokens?: Record<string, unknown>[];
  createCluster?: number;
  /** The hub serves the attach on its agents' address too. */
  agents?: boolean;
  /** Why the hub gives no link on its agents' address. */
  notOffered?: string;
}

const pendingCluster = { ...alpha, id: "cl-n", name: "edge-ams-2", attachment: { state: "pending", mode: "observe" }, observed: undefined };
const patches = {
  lines: [
    { line: "1.13", attach: "machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: true\n", detach: "machine:\n  features:\n    kubernetesTalosAPIAccess:\n      $patch: delete\n" },
    { line: "1.14", attach: "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n", detach: "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n$patch: delete\n" },
  ],
};

function wizardHub(scene: Scene) {
  let made: Record<string, unknown> | null = null;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const path = new URL(String(url), location.origin).pathname;
      const method = init?.method ?? "GET";
      const cid = String(scene.cluster.id);
      if (method === "POST" && path === `${api}/clusters`) {
        return scene.createCluster === 409 ? json(409, { status: 409, detail: "name in use" }) : json(201, scene.cluster);
      }
      if (method === "POST" && path === `${api}/clusters/${cid}/attach-links`) {
        const body = JSON.parse(String(init?.body ?? "{}")) as { expiresInSeconds?: number };
        made = {
          id: `al-${Date.now()}`,
          clusterId: cid,
          createdAt: new Date().toISOString(),
          expiresAt: new Date(Date.now() + (body.expiresInSeconds ?? 3600) * 1000).toISOString(),
          state: "active",
          secretUrl: ["https:", "", "hub.example:8443", "attach", "minosd_attach_SECRET"].join("/"),
          fetchTrust: { publiclyTrusted: false, pin: `sha256//${"q".repeat(43)}=` },
          agentImage: "ghcr.io/minosfleet/minosd-agent:v0.2.0@sha256:" + "0".repeat(64),
          talosPatches: patches.lines.map((l) => ({ line: l.line, patch: l.attach })),
          clusterState: "pending",
          talosVersions: [],
          ...(scene.notOffered ? { viaAgentsNotOffered: scene.notOffered } : {}),
          ...(scene.agents ? { viaAgents: { secretUrl: ["https:", "", "link.example:8443", "attach", "minosd_attach_SECRET"].join("/"), caSha256: "ab".repeat(32), scriptSha256: "cd".repeat(32) } } : {}),
        };
        return json(201, made);
      }
      if (method === "DELETE") return json(204, null);
      if (method !== "GET") throw new TypeError("network down");
      if (path === `${api}/clusters/${cid}`) return json(200, scene.cluster);
      if (made && path === `${api}/clusters/${cid}/attach-links/${String(made.id)}`) {
        // A read of a link carries none of what only its create answers.
        const read = Object.fromEntries(Object.entries(made).filter(([k]) => ["id", "clusterId", "createdAt", "expiresAt", "state", "usedAt"].includes(k)));
        return json(200, scene.link ? scene.link(read) : read);
      }
      if (path === `${api}/clusters/${cid}/attach-links`) return json(200, { items: scene.links ?? [] });
      if (path === `${api}/clusters/${cid}/join-tokens`) return json(200, { items: scene.tokens ?? [] });
      if (path === `${api}/clusters/${cid}/machines`) return json(200, { items: [machine, { ...machine, id: "mc-2", addresses: ["10.0.0.8"] }] });
      if (path === `${api}/talos-access-patches`) return json(200, patches);
      if (path.endsWith("attach-inventory.gen.json")) return json(200, inventoryData);
      // A cluster keeps no description unless a test gives one.
      if (path.endsWith("/description")) return json(404, { title: "Not Found", status: 404, detail: "the cluster keeps no description" });
      return json(200, { items: [] });
    }),
  );
}

function openWizard(open: WizardOpen) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Wizard open={open} onClose={() => {}} onRemoved={() => {}} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return client;
}

async function addTo(name = "edge-ams-2") {
  fireEvent.change(await screen.findByLabelText("Name"), { target: { value: name } });
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
}

/** The words of the open panel: its title, and its steps, body and buttons. */
function panelWords(name: string) {
  const dialog = document.querySelector("dialog");
  const parts = [dialog?.querySelector(".dh"), dialog?.querySelector(".pw") ?? dialog?.querySelector(".db")].filter((e): e is Element => Boolean(e));
  const c = parts.map((e) => countWords(e)).reduce((a, b) => ({ view: a.view + b.view, fold: a.fold + b.fold, dialog: a.dialog + b.dialog, blocks: [...a.blocks, ...b.blocks] }));
  report(`wizard ${name}`, c);
  return c;
}

const used = (m: number) => (l: Record<string, unknown>) => ({ ...l, state: "used", usedAt: minutesAgo(m) });

const WIZARD_STATES: Record<string, { open: WizardOpen; scene: () => Scene; steps(): Promise<void> }> = {
  "add-name": { open: { kind: "add" }, scene: () => ({ cluster: pendingCluster }), steps: async () => void (await screen.findByLabelText("Name")) },
  "add-name-err": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, createCluster: 409 }),
    steps: async () => {
      await addTo("prod-eu-core");
      await screen.findByText("prod-eu-core is in the hub already.");
    },
  },
  "add-cmd": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster }),
    steps: async () => {
      await addTo();
      await screen.findByText("Link unused");
    },
  },
  "add-agents": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, agents: true }),
    steps: async () => {
      await addTo();
      await screen.findByText("Link unused");
    },
  },
  "add-nominosctl": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, notOffered: "noMinosctl" }),
    steps: async () => {
      await addTo();
      await screen.findByText("Link unused");
    },
  },
  "add-apart": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, notOffered: "otherProcess" }),
    steps: async () => {
      await addTo();
      await screen.findByText("Link unused");
    },
  },
  "add-agents-on": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, agents: true }),
    steps: async () => {
      await addTo();
      await screen.findByText("Link unused");
      fireEvent.click(screen.getByRole("radio", { name: /only the agents' address/ }));
      await waitFor(() => expect(screen.getByRole("group", { name: "the line" }).textContent).toContain("--ca-sha256"));
    },
  },
  "add-cmd-113": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster }),
    steps: async () => {
      // The line is picked before the cluster is added; it is then part of the step's summary.
      fireEvent.click(await screen.findByRole("radio", { name: "1.13" }));
      await addTo();
      await screen.findByText("Link unused");
      fireEvent.click(screen.getByRole("radio", { name: "15 min" }));
      fireEvent.change(screen.getByLabelText("Kubeconfig"), { target: { value: "~/edge-ams-2/kubeconfig" } });
      await waitFor(() => expect(screen.getByRole("group", { name: "the command" }).textContent).toContain("~/edge-ams-2/kubeconfig"));
    },
  },
  "add-wait": { open: { kind: "add" }, scene: () => ({ cluster: pendingCluster, link: used(0) }), steps: async () => void (await addTo(), await screen.findByText("Waiting for the agent…")) },
  "add-ok": {
    open: { kind: "add" },
    // Connected with this link: its report is from after the fetch.
    scene: () => ({ cluster: { ...alpha, id: "cl-n", name: "edge-ams-2", observed: { ...alpha.observed, observedAt: minutesAgo(0) } }, link: used(1) }),
    steps: async () => void (await addTo(), await screen.findByText("Connected ✓")),
  },
  "add-expired": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, link: (l) => ({ ...l, state: "expired" }) }),
    steps: async () => void (await addTo(), await screen.findByText("The link expired unused.")),
  },
  "add-used": {
    open: { kind: "connect", id: "cl-n" },
    scene: () => ({ cluster: pendingCluster, links: [{ id: "al-0", clusterId: "cl-n", createdAt: minutesAgo(5), expiresAt: inAnHour(), state: "used", usedAt: minutesAgo(4) }] }),
    steps: async () => void (await screen.findByText("This link is spent.")),
  },
  "add-noagent": { open: { kind: "add" }, scene: () => ({ cluster: pendingCluster, link: used(3) }), steps: async () => void (await addTo(), await screen.findByText("No agent yet")) },
  "add-refused": {
    open: { kind: "add" },
    scene: () => ({ cluster: pendingCluster, link: used(20), tokens: [{ id: "jt-9", clusterId: "cl-n", state: "expired", createdAt: minutesAgo(20), expiresAt: minutesAgo(5) }] }),
    steps: async () => void (await addTo(), await screen.findByText("The hub refuses the agent:")),
  },
  "rm-cmd": { open: { kind: "remove", id: "cl-a" }, scene: () => ({ cluster: alpha }), steps: async () => void (await screen.findByText("Waiting for the goodbye…")) },
  "rm-ok": { open: { kind: "remove", id: "cl-a" }, scene: () => ({ cluster: { ...alpha, attachment: { ...alpha.attachment, state: "detached" } } }), steps: async () => void (await screen.findByText("The agent disconnected ✓")) },
  "rm-silent": {
    open: { kind: "remove", id: "cl-a" },
    scene: () => ({ cluster: { ...alpha, attachment: { ...alpha.attachment, state: "disconnected", lastSeenAt: minutesAgo(3) } } }),
    steps: async () => void (await screen.findByText("No goodbye;")),
  },
  "rm-gone": {
    open: { kind: "remove", id: "cl-a" },
    scene: () => ({ cluster: alpha }),
    steps: async () => {
      fireEvent.click(await screen.findByRole("button", { name: "The cluster is gone?" }));
      await screen.findByText(/For a cluster that no longer exists/);
    },
  },
  "rm-pending": { open: { kind: "remove", id: "cl-n" }, scene: () => ({ cluster: pendingCluster }), steps: async () => void (await screen.findByText(/No agent has joined it/)) },
};

describe("the word budget of the wizards", () => {
  it.each(Object.keys(WIZARD_STATES))("%s", async (name) => {
    const st = WIZARD_STATES[name]!;
    wizardHub(st.scene());
    openWizard(st.open);
    await st.steps();
    await act(() => new Promise((r) => setTimeout(r, 20)));
    const c = panelWords(name);
    expect(longSentences(c)).toEqual([]);
    const cap = WIZARD_CAPS[name];
    expect(cap, `a cap for ${name}`).toBeDefined();
    expect(c.view, `first view of ${name}`).toBeLessThanOrEqual(cap?.view ?? 0);
    expect(c.fold, `folds of ${name}`).toBeLessThanOrEqual(cap?.fold ?? 0);
  });
});
