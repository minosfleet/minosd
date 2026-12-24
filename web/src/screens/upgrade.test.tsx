// Upgrading Talos and Kubernetes from the console: the wizard's five steps
// at their addresses, the kind in the address, a version whose checks fail
// that cannot be picked, the checks only the agent makes or nobody does
// said as such, the options and the body they make (step mode included),
// two control planes allowed only on purpose, a Kubernetes request that
// leaves out a control plane held, the plan in the order the agent takes
// machines, Start with its key and each refusal in words; and an upgrade's
// page in each state: the step of the machine it is on, Stop, Pause after
// this machine, Continue with the step it runs, Run the rest without
// pauses, what a stopped upgrade left with its commands, and what a
// Kubernetes upgrade leaves to its owner.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { MachineUpgradeProgress, UpgradeRequest } from "../api/gen/minosd.schemas";

import ClusterUpgradeNew from "./ClusterUpgradeNew";
import ClusterUpgrades from "./ClusterUpgrades";

const api = "/api/v1alpha1";
const now = "2026-12-04T09:30:00Z";

const baseCluster = {
  id: "cl-a",
  name: "alpha",
  labels: {},
  apply: "onRequest",
  etag: "7",
  createdAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 4, controlPlane: 1, worker: 3, ready: 4 } },
};
const machine = (id: string, host: string, role: string, addr: string) => ({
  id, clusterId: "cl-a", hostname: host, role, stage: "running", ready: true, addresses: [addr], lastSeenAt: now, versions: { talos: "v1.14.5", kubelet: "v1.36.3", extensions: [] },
});
const machines = [machine("mc-3", "alpha-w-2", "worker", "10.0.0.9"), machine("mc-1", "alpha-cp-1", "controlplane", "10.0.0.7"), machine("mc-2", "alpha-w-1", "worker", "10.0.0.8"), machine("mc-4", "alpha-w-3", "worker", "10.0.0.10")];

const pass = (reason: string) => ({ result: "pass", reason });
const checks = { path: pass("supported"), kubernetes: pass("supported"), etcd: pass("oneControlPlane"), agent: pass("runsUpgrades"), open: pass("nothingOpen") };
const baseTargets = {
  clusterId: "cl-a",
  kind: "talos",
  source: "factory",
  listedAt: now,
  stale: false,
  observedAt: now,
  truncated: false,
  notChecked: ["installer", "disruptionBudgets"],
  versions: [
    { version: "v1.15.1", relation: "nextMinor", newestPatch: true, checks: { ...checks, kubernetes: { result: "fail", reason: "notSupported", machines: 4 } } },
    { version: "v1.14.7", relation: "patch", newestPatch: true, checks },
    { version: "v1.14.6", relation: "patch", newestPatch: false, checks: { ...checks, etcd: { result: "warn", reason: "oneControlPlane" } } },
  ],
};

const kubeTargets = {
  ...baseTargets,
  kind: "kubernetes",
  source: "release",
  notChecked: ["removedApis", "disruptionBudgets", "removedFlags", "imageSignatures"],
  versions: [
    { version: "v1.37.2", relation: "nextMinor", newestPatch: true, checks: { ...checks, etcd: pass("healthy") } },
    { version: "v1.36.5", relation: "patch", newestPatch: true, checks: { ...checks, path: { result: "fail", reason: "wouldDowngrade", machines: 1 } } },
  ],
};

const operator = { kind: "user", userId: "us-2", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: "2026-12-05T00:00:00Z" };
const viewer = { ...operator, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }] };

const up = (over: Record<string, unknown>) => ({
  id: "ur-1", clusterId: "cl-a", kind: "talos", toVersion: "v1.14.7", allowPreRelease: false, drain: true, drainTimeoutSeconds: 600, pauseAfterFirstWorker: false, allowTwoControlPlanes: false,
  state: "pending", cancelRequested: false, requestedBy: { kind: "user", id: "us-2" }, createdAt: now, updatedAt: now, machines: [] as unknown[], ...over,
});
const mu = (addr: string, id: string, cp: boolean, state: string, extra: Record<string, unknown> = {}) => ({ machine: addr, machineId: id, controlPlane: cp, state, fromVersion: "v1.14.5", ...extra });

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}
let sent: Sent[] = [];
let cluster: Record<string, unknown> = baseCluster;
let me: object = operator;
let targets: () => Response = () => json(200, baseTargets);
let kubeAnswer: () => Response = () => json(200, kubeTargets);
let targetReads = 0;
let requests: Record<string, unknown>[] = [];
/** The read of the cluster's machines fails (503) while set. */
let machinesFail = false;
const noComponents = { clusterId: "cl-a", kubernetes: "read", talosNotRead: [] as string[], components: [] as unknown[] };
let components: object = noComponents;
let listed: URLSearchParams[] = [];
/** The cluster's checks of upgrades, by id. */
let upgradeChecks: Record<string, Record<string, unknown>> = {};
let answer: (s: Sent) => Response = () => json(500, { title: "Internal Server Error", status: 500 });

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        const s = { method, path: u.pathname, headers: new Headers(init?.headers), body: init?.body ? JSON.parse(String(init.body)) : undefined };
        sent.push(s);
        return answer(s);
      }
      const one = /^\/api\/v1alpha1\/clusters\/cl-a\/upgrade-requests\/([^/]+)$/.exec(u.pathname);
      if (one) {
        const r = requests.find((x) => x.id === one[1]);
        return r ? json(200, r) : json(404, { title: "Not Found", status: 404 });
      }
      const chk = /^\/api\/v1alpha1\/clusters\/cl-a\/upgrade-checks\/([^/]+)$/.exec(u.pathname);
      if (chk) {
        const r = upgradeChecks[chk[1] ?? ""];
        return r ? json(200, r) : json(404, { title: "Not Found", status: 404 });
      }
      switch (u.pathname) {
        case `${api}/me`:
          return json(200, me);
        case `${api}/clusters/cl-a`:
          return json(200, cluster);
        case `${api}/clusters/cl-a/machines`:
          return machinesFail ? json(503, { title: "Service Unavailable", status: 503 }) : json(200, { items: machines });
        case `${api}/clusters/cl-a/components`:
          return json(200, components);
        case `${api}/clusters/cl-a/upgrade-targets`:
          targetReads++;
          return u.searchParams.get("kind") === "kubernetes" ? kubeAnswer() : targets();
        case `${api}/clusters/cl-a/upgrade-requests`: {
          listed.push(u.searchParams);
          const states = u.searchParams.getAll("state").flatMap((s) => s.split(","));
          return json(200, { items: requests.filter((r) => !states.length || states.includes(String(r.state))) });
        }
      }
      return json(200, { items: [] });
    }),
  );
}

const seen = { where: "" };
function Where() {
  const l = useLocation();
  useEffect(() => {
    seen.where = l.pathname + l.search;
  });
  return null;
}

function show(at: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Where />
        <Routes>
          <Route path="/clusters/:id/upgrades" element={<ClusterUpgrades />} />
          <Route path="/clusters/:id/upgrades/new" element={<ClusterUpgradeNew />} />
          <Route path="/clusters/:id/upgrades/:uid" element={<ClusterUpgrades />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  sent = [];
  cluster = baseCluster;
  me = operator;
  targets = () => json(200, baseTargets);
  kubeAnswer = () => json(200, kubeTargets);
  targetReads = 0;
  requests = [];
  machinesFail = false;
  components = noComponents;
  listed = [];
  upgradeChecks = {};
  answer = () => json(500, { title: "Internal Server Error", status: 500 });
});

const next = (name: RegExp | string) => fireEvent.click(screen.getByRole("button", { name }));

/** Walks the wizard to the Options step with v1.14.7 picked. */
async function toOptions() {
  show("/clusters/cl-a/upgrades/new");
  await screen.findByRole("heading", { name: "What to upgrade" });
  next("Next: version");
  await screen.findByRole("radio", { name: /v1\.14\.7/ });
  fireEvent.click(screen.getByRole("radio", { name: /v1\.14\.7/ }));
  next("Next: checks");
  await screen.findByRole("heading", { name: /Checks for Talos v1\.14\.7/ });
  next("Next: options");
  await screen.findByRole("heading", { name: "Options" });
}

describe("the wizard", () => {
  it("What: Talos by default; Kubernetes is picked into the address and names the wizard", async () => {
    hub();
    show("/clusters/cl-a/upgrades/new");
    await screen.findByRole("heading", { name: "What to upgrade" });
    expect((screen.getByRole("radio", { name: /Talos/ }) as HTMLInputElement).checked).toBe(true);
    expect(screen.getByRole("heading", { name: "Upgrade Talos" })).toBeTruthy();
    expect(screen.getByRole("list", { name: "Steps" }).querySelector("[aria-current='step']")?.textContent).toBe("1 What");
    const kube = screen.getByRole("radio", { name: /Kubernetes/ }) as HTMLInputElement;
    expect(kube.disabled).toBe(false);
    expect(screen.getByText("v1.35.1 on 4 machines")).toBeTruthy();
    fireEvent.click(kube);
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/new?kind=kubernetes"));
    await screen.findByRole("heading", { name: "Upgrade Kubernetes" });
    next("Next: version");
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/new?kind=kubernetes&step=version"));
    await screen.findByRole("radiogroup", { name: "Kubernetes versions, newest first" });
  });

  it("Version: newest first with marks; a version a check fails cannot be picked and says why; the step is in the address", async () => {
    hub();
    show("/clusters/cl-a/upgrades/new?step=version");
    const group = await screen.findByRole("radiogroup", { name: "Talos versions, newest first" });
    const radios = within(group).getAllByRole("radio") as HTMLInputElement[];
    // A minor none of whose versions can be picked is one line with its reason, no radio.
    expect(radios.map((r) => r.value)).toEqual(["v1.14.7", "v1.14.6"]);
    expect(group.textContent).toContain("v1.15Kubernetes: The Kubernetes of 4 machines is not supported by Talos v1.15.1.1 version");
    expect(group.textContent).toContain("v1.14v1.14.7patchnewest patch");
    expect(group.textContent).toContain("1 warn");
    expect((screen.getByRole("button", { name: "Next: checks" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(radios[0] as HTMLInputElement);
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/new?step=version&to=v1.14.7"));
    expect((screen.getByRole("button", { name: "Next: checks" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("Version: the picked version says its warnings under its row; the others only count them", async () => {
    hub();
    show("/clusters/cl-a/upgrades/new?step=version");
    const group = await screen.findByRole("radiogroup", { name: "Talos versions, newest first" });
    const says = "etcd: One control plane: the Kubernetes API is down while it reboots.";
    expect(group.textContent).toContain("1 warn");
    expect(group.textContent).not.toContain(says);
    const radios = within(group).getAllByRole("radio") as HTMLInputElement[];
    fireEvent.click(radios[1] as HTMLInputElement);
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/new?step=version&to=v1.14.6"));
    const row = radios[1]?.closest("label") as HTMLElement;
    expect(row.textContent).toContain(`WARN ${says}`);
    fireEvent.click(radios[0] as HTMLInputElement);
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/new?step=version&to=v1.14.7"));
    expect(group.textContent).not.toContain(says);
  });

  it("a link to a later step with a version that fails a check shows the Version step", async () => {
    hub();
    show("/clusters/cl-a/upgrades/new?step=review&to=v1.15.1");
    await screen.findByRole("heading", { name: "Version" });
  });

  it("Version: a stale list, an empty one, and a hub with no list are said", async () => {
    targets = () => json(200, { ...baseTargets, stale: true, truncated: true });
    hub();
    show("/clusters/cl-a/upgrades/new?step=version");
    await screen.findByText(/last good copy/);
    expect(screen.getByText(/oldest versions are left out/)).toBeTruthy();
    cleanup();
    targets = () => json(200, { ...baseTargets, versions: [] });
    show("/clusters/cl-a/upgrades/new?step=version");
    await screen.findByText("Every machine runs the newest version the hub knows.");
    cleanup();
    targets = () => json(502, { title: "Bad Gateway", status: 502, versionList: "noSource" });
    show("/clusters/cl-a/upgrades/new?step=version");
    await screen.findByText(/talos-factory-url or talos-versions-file/);
  });

  it("Version: a check the same for every version that fails blocks them all, in words", async () => {
    targets = () => json(200, { ...baseTargets, versions: baseTargets.versions.map((v) => ({ ...v, checks: { ...v.checks, agent: { result: "fail", reason: "agentCannotUpgrade" } } })) });
    hub();
    show("/clusters/cl-a/upgrades/new?step=version");
    await screen.findByText("The agent does not run upgrades: run minosctl manage on with this release.");
    const group = screen.getByRole("radiogroup", { name: "Talos versions, newest first" });
    expect((within(group).getAllByRole("radio") as HTMLInputElement[]).every((r) => r.disabled)).toBe(true);
  });

  it("Checks: the five of the hub with their words, the two of the agent said as the agent's, and Run checks again", async () => {
    targets = () => json(200, { ...baseTargets, versions: [{ ...baseTargets.versions[1], checks: { ...checks, etcd: { result: "warn", reason: "oneControlPlane" } } }] });
    hub();
    show("/clusters/cl-a/upgrades/new?step=checks&to=v1.14.7");
    const table = await screen.findByRole("table", { name: "Checks" });
    const rows = [...table.querySelectorAll("tr")].map((r) => r.textContent);
    expect(rows).toEqual([
      "PASSUpgrade pathTalos supports the step to v1.14.7 from every machine's version.",
      "PASSKubernetesKubernetes v1.35.1 is supported by Talos v1.14.7.",
      "WARNetcdOne control plane: the Kubernetes API is down while it reboots.",
      "PASSAgentThe agent manages and runs upgrades.",
      "PASSNothing else runningNo apply, agent update or upgrade is running.",
      "AGENTInstaller and signatureChecked by the agent before any machine changes.",
      "AGENTDisruption budgetsA disruption budget stops the drain on its machine.",
    ]);
    // The report: its time of day and its age.
    expect(screen.getByText(/^From the agent's report of \d\d:\d\d:\d\d \([^)]+ ago\)\./)).toBeTruthy();

    // A second read that finds etcd healthy now: the rows say CHECKING while it runs, then the row it changed is marked.
    const before = targetReads;
    targets = () => json(200, { ...baseTargets, versions: [{ ...baseTargets.versions[1], checks }] });
    next("Run checks again");
    expect(screen.getByRole("button", { name: "Checking…" })).toHaveProperty("disabled", true);
    expect([...table.querySelectorAll("td.res")].map((d) => d.textContent)).toEqual(["CHECKING", "CHECKING", "CHECKING", "CHECKING", "CHECKING", "AGENT", "AGENT"]);
    await waitFor(() => expect(targetReads).toBe(before + 1));
    const status = await screen.findByText(/^Checked again at \d\d:\d\d:\d\d: 1 changed, etcd\.$/, {}, { timeout: 3000 });
    expect(status.getAttribute("role")).toBe("status");
    const etcd = [...table.querySelectorAll("tr")].find((r) => r.querySelector("th")?.textContent === "etcd");
    expect(etcd?.className).toBe("chg");
    expect(etcd?.querySelector("td.res")?.textContent).toBe("PASS");
    expect(etcd?.querySelector(".was")?.textContent).toBe("was WARN");
    expect(table.querySelectorAll("tr.chg")).toHaveLength(1);

    // Again with nothing new: said so, and no row is marked.
    next("Run checks again");
    await screen.findByText(/^Checked again at \d\d:\d\d:\d\d: nothing changed since the report of \d\d:\d\d:\d\d\.$/, {}, { timeout: 3000 });
    expect(table.querySelectorAll("tr.chg")).toHaveLength(0);

    // The hub does not answer: said, the rows stay.
    targets = () => json(500, { title: "down" });
    next("Run checks again");
    await screen.findByText(/^Checked again at \d\d:\d\d:\d\d: the hub did not answer; the rows are from before\.$/, {}, { timeout: 3000 });
    expect([...table.querySelectorAll("td.res")].map((d) => d.textContent)).toEqual(["PASS", "PASS", "PASS", "PASS", "PASS", "AGENT", "AGENT"]);
  });

  it("Checks: the budgets the agent reported hold pods, named under their row by machine", async () => {
    const hold = { namespace: "istio-system", pod: "istiod-0", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["istiod"], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, always: false };
    targets = () =>
      json(200, {
        ...baseTargets,
        notChecked: ["installer"],
        budgets: { result: "warn", reason: "budgetsHold", machines: 1 },
        budgetHolds: [{ machine: "10.0.0.8", machineId: "mc-2", holds: [hold] }],
        versions: [baseTargets.versions[1]],
      });
    hub();
    show("/clusters/cl-a/upgrades/new?step=checks&to=v1.14.7");
    const table = await screen.findByRole("table", { name: "Checks" });
    await waitFor(() => expect([...table.querySelectorAll("tr")].map((r) => r.textContent)).toContain("WARNDisruption budgetsA disruption budget holds a pod on 1 machine: the upgrade pauses there."));
    const held = await screen.findByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" });
    expect(held.textContent).toContain("istio-system/istiod-0");
    expect(within(held).queryByRole("checkbox")).toBeNull();
    expect(table.textContent).not.toContain("A disruption budget stops the drain");
  });

  it("Checks: pods whose volume only their node can mount are named under their own row, which points to the drain option", async () => {
    const pin = { namespace: "nats", pod: "nats-0", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", claim: "js-nats-0", controllerKind: "StatefulSet", controllerName: "nats" };
    targets = () =>
      json(200, {
        ...baseTargets,
        volumes: { result: "warn", reason: "podsPinned", machines: 1 },
        pinnedPods: [{ machine: "10.0.0.8", machineId: "mc-2", pods: [pin, { ...pin, pod: "nats-1", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b02", claim: "js-nats-1" }] }],
        versions: [baseTargets.versions[1]],
      });
    hub();
    show("/clusters/cl-a/upgrades/new?step=checks&to=v1.14.7");
    const table = await screen.findByRole("table", { name: "Checks" });
    await waitFor(() => expect([...table.querySelectorAll("tr")].map((r) => r.textContent).some((t) => t?.startsWith("WARNVolumes on one nodePods on 1 machine use a volume only their node can mount.") && t.includes("Without a drain (Options)"))).toBe(true));
    const pinned = await screen.findByRole("table", { name: "Pods whose volume only their node can mount" });
    expect([...pinned.querySelectorAll(":scope > tbody > tr")].map((r) => [...r.querySelectorAll("td")].map((d) => d.textContent))).toEqual([
      ["alpha-w-1", "nats/nats-0", "js-nats-0", "StatefulSet nats"],
      ["", "nats/nats-1", "js-nats-1", "StatefulSet nats"],
    ]);
    // No second way to switch the drain off: the Options step has it.
    expect(within(table).queryByRole("button", { name: /drain/i })).toBeNull();
  });

  const chk = (id: string, over: Record<string, unknown> = {}) => ({
    id, clusterId: "cl-a", kind: "kubernetes", toVersion: "v1.37.2", allowPreRelease: false, state: "ready", findings: [], findingsMore: false, manifests: [], manifestsMore: false, manifestsRead: true,
    requestedBy: { kind: "user", id: "us-2" }, createdAt: now, checkedAt: now, expiresAt: now, ...over,
  });
  const api2 = { name: "api//podgroups.v1alpha2.scheduling.k8s.io", kind: "api", value: "podgroups.v1alpha2.scheduling.k8s.io", machines: [], objects: 3 };
  const flag2 = { name: "flag/kubelet/event-storage-age-limit", kind: "flag", component: "kubelet", value: "event-storage-age-limit", machines: [{ machine: "10.0.0.8", machineId: "mc-2" }, { machine: "10.0.0.99" }] };
  /** The hub answers the wizard's checks one by one with these; a request made is ur-1. */
  const answering = (...answers: Record<string, unknown>[]) => {
    let n = 0;
    kubeAnswer = () => json(200, { ...kubeTargets, agentChecks: true });
    answer = (s) => {
      if (s.path === `${api}/clusters/cl-a/upgrade-checks`) {
        const id = `uc-${++n}`;
        upgradeChecks[id] = chk(id, answers[Math.min(n, answers.length) - 1]);
        return json(201, { ...chk(id), state: "pending" });
      }
      requests = [up({ kind: "kubernetes", toVersion: "v1.37.2" })];
      return json(201, requests[0]);
    };
  };
  const marks = (table: HTMLElement) => Object.fromEntries([...table.querySelectorAll("tr")].map((r) => [r.querySelector("th")?.textContent, r.querySelector("td.res")?.textContent]));
  const nextButton = () => screen.getByRole("button", { name: "Next: options" }) as HTMLButtonElement;
  const atChecks = async () => {
    hub();
    show("/clusters/cl-a/upgrades/new?kind=kubernetes&step=checks&to=v1.37.2");
    return screen.findByRole("table", { name: "Checks" });
  };

  it("Checks: the agent's findings stand under their check, each confirmed by a tick of its own, and the request names them", async () => {
    answering({ state: "checking" });
    const table = await atChecks();
    await waitFor(() => expect(marks(table)["Removed APIs"]).toBe("CHECKING"));
    expect(nextButton().disabled).toBe(true);
    upgradeChecks["uc-1"] = chk("uc-1", { findings: [api2, flag2], manifests: [{ action: "change", group: "apps", kind: "DaemonSet", namespace: "kube-system", name: "kube-proxy" }, { action: "create", kind: "Secret", namespace: "kube-system" }] });
    await waitFor(() => expect(marks(table)["Removed APIs"]).toBe("CONFIRM"), { timeout: 4000 });
    expect(marks(table)).toMatchObject({ "Removed flags": "CONFIRM", "Image signatures": "PASS", "Bootstrap manifests": "CHANGES", "Disruption budgets": "AGENT" });
    expect(sent).toHaveLength(1);
    expect(sent[0]?.body).toEqual({ kind: "kubernetes", toVersion: "v1.37.2" });
    expect(sent[0]?.headers.get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
    expect(screen.getByText("2 objects: 1 changed, 1 created.")).toBeTruthy();
    expect(table.textContent).toContain("Secret kube-system (name hidden)");
    expect(screen.getByText("Confirm 2 findings to continue.")).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: /podgroups\.v1alpha2\.scheduling\.k8s\.io, 3 objects.*Kubernetes 1\.37 does not serve this API/ }));
    expect(screen.getByText("Confirm 1 finding to continue.")).toBeTruthy();
    expect(nextButton().disabled).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: /--event-storage-age-limit, kubelet on alpha-w-1 and 10\.0\.0\.99/ }));
    expect(nextButton().disabled).toBe(false);
    fireEvent.click(screen.getByRole("checkbox", { name: /Leave bootstrap manifests as they are/ }));
    expect(marks(table)["Bootstrap manifests"]).toBe("SKIPPED");
    next("Next: options");
    // Back asks for no other check, and the ticks are kept.
    next("Back");
    await screen.findByRole("table", { name: "Checks" });
    expect((screen.getAllByRole("checkbox") as HTMLInputElement[]).every((x) => x.checked)).toBe(true);
    expect(sent).toHaveLength(1);
    next("Next: options");
    next("Next: review");
    await screen.findByRole("heading", { name: "Review" });
    expect(screen.getByText("The bootstrap manifests are left as they are.")).toBeTruthy();
    expect(screen.getByText("--event-storage-age-limit, kubelet")).toBeTruthy();
    next(/^Upgrade Kubernetes to v1\.37\.2/);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.body).toMatchObject({ acceptedFindings: [api2.name, flag2.name], bootstrapManifests: "leave" });
  });

  it("Checks: a signature that did not verify stops the wizard, and Run checks again asks anew", async () => {
    answering({ refusedBecause: "imageSignatureInvalid", manifestsRead: false }, {});
    const table = await atChecks();
    await waitFor(() => expect(marks(table)["Image signatures"]).toBe("FAIL"));
    expect(table.textContent).toContain("An image's signature did not verify. This can't be skipped.");
    expect(marks(table)["Removed APIs"]).toBe("NOT REACHED");
    expect(nextButton().disabled).toBe(true);
    next("Run checks again");
    await waitFor(() => expect(marks(table)["Image signatures"]).toBe("PASS"), { timeout: 4000 });
    expect(sent.map((s) => s.path)).toEqual(Array(2).fill(`${api}/clusters/cl-a/upgrade-checks`));
    await waitFor(() => expect(nextButton().disabled).toBe(false));
  });

  it("Checks: an agent that gives no answer stops nobody: it checks again itself", async () => {
    answering({ state: "failed", failure: "agentLost" });
    const table = await atChecks();
    await screen.findByText(/The agent did not answer the check\. The agent checks again before any machine changes\./);
    expect(marks(table)["Removed APIs"]).toBe("AGENT");
    expect(nextButton().disabled).toBe(false);
    next("Next: options");
    next("Next: review");
    next(/^Upgrade Kubernetes to v1\.37\.2/);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.body).not.toHaveProperty("acceptedFindings");
    expect(sent[1]?.body).not.toHaveProperty("bootstrapManifests");
  });

  it("Options and Review: chosen machines, no drain, batches, a pause; the plan in order; Start sends that body with a key and opens the request", async () => {
    hub();
    await toOptions();
    fireEvent.click(screen.getByRole("radio", { name: "Chosen" }));
    expect((screen.getByRole("button", { name: "Next: review" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Choose at least one machine.")).toBeTruthy();
    const picks = screen.getByRole("group", { name: "Chosen machines" });
    for (const host of ["alpha-cp-1", "alpha-w-1", "alpha-w-2", "alpha-w-3"]) {
      fireEvent.click(within(picks).getByRole("checkbox", { name: new RegExp(host) }));
    }
    fireEvent.click(screen.getByRole("checkbox", { name: "Drain each machine before its reboot" }));
    fireEvent.click(screen.getByRole("radio", { name: "5" }));
    fireEvent.click(screen.getByRole("radio", { name: "After the first worker" }));
    next("Next: review");
    const plan = await screen.findByRole("table", { name: "The plan, in the order the agent takes machines" });
    const rows = [...plan.querySelectorAll("tbody tr")].map((r) => [...r.querySelectorAll("td")].map((d) => d.textContent));
    expect(rows).toEqual([
      ["1", "alpha-cp-1", "control plane", "v1.14.5", "alone"],
      ["2", "alpha-w-1", "worker", "v1.14.5", "alone, then a pause"],
      ["3", "alpha-w-2", "worker", "v1.14.5", "batch 1, 2 together"],
      ["4", "alpha-w-3", "worker", "v1.14.5", "batch 1, 2 together"],
    ]);
    // The hub does not know which machine the agent runs on: the exception is said before the order it changes.
    const but = screen.getByText(/This order, but the agent's machine goes last without a ready standby pod/);
    expect(but.compareDocumentPosition(plan) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    answer = (s) => {
      if (s.path === `${api}/clusters/cl-a/upgrade-requests`) {
        requests = [up({ id: "ur-9" })];
        return json(201, requests[0]);
      }
      return json(500, {});
    };
    next("Upgrade Talos to v1.14.7 on 4 machines");
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/ur-9"));
    const post = sent.find((s) => s.method === "POST");
    expect(post?.headers.get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
    expect(post?.body).toEqual({
      kind: "talos",
      toVersion: "v1.14.7",
      machineIds: ["mc-1", "mc-2", "mc-3", "mc-4"],
      workersAtOnce: "5",
      drain: false,
      drainTimeoutSeconds: 600,
      pauseAfterFirstWorker: true,
      allowTwoControlPlanes: false,
    });
  });

  it("Options and Review: machines that were not read are said so, never as none or as upgraded already", async () => {
    machinesFail = true;
    hub();
    await toOptions();
    fireEvent.click(screen.getByRole("radio", { name: "Chosen" }));
    expect(screen.getByRole("group", { name: "Chosen machines" }).textContent).toBe("The machines were not read: the hub did not answer.");
    fireEvent.click(screen.getByRole("radio", { name: /^All/ }));
    next("Next: review");
    await screen.findByRole("heading", { name: "Review" });
    expect(screen.getByText("The machines were not read: the hub did not answer.")).toBeTruthy();
    expect(screen.queryByText("Every chosen machine runs it already.")).toBeNull();
    expect(document.body.textContent).not.toContain("0 machines");
    expect((screen.getByRole("button", { name: "Upgrade Talos to v1.14.7" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("Start refused: a 409 names its rule, a 422 its rule, a lost answer sends the same key again", async () => {
    hub();
    await toOptions();
    next("Next: review");
    await screen.findByRole("table", { name: /The plan/ });
    answer = () => json(409, { title: "Conflict", status: 409, conflict: "applyOpen" });
    next(/^Upgrade Talos to v1\.14\.7 on 4 machines$/);
    await screen.findByText("An apply of this cluster is not finished: upgrade after it ends.");
    answer = () => json(422, { title: "Unprocessable", status: 422, rule: "unknownMachine" });
    next(/^Upgrade Talos to v1\.14\.7 on 4 machines$/);
    await screen.findByText("A chosen machine is no longer in the cluster. Choose again.");
    answer = () => {
      throw new TypeError("network down");
    };
    next(/^Upgrade Talos to v1\.14\.7 on 4 machines$/);
    await screen.findByText(/Start again: it is not made twice/);
    const keys = sent.map((s) => s.headers.get("Idempotency-Key"));
    expect(new Set(keys).size).toBe(1);
  });

  it("two control planes: Next holds until they are allowed, with the warning, and the body says so", async () => {
    targets = () => json(200, { ...baseTargets, versions: [{ ...baseTargets.versions[1], checks: { ...checks, etcd: { result: "warn", reason: "twoControlPlanes" } } }] });
    hub();
    await toOptions();
    expect(screen.getByText(/etcd loses its quorum while one of them reboots/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Next: review" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: "Allow it" }));
    next("Next: review");
    await screen.findByRole("table", { name: /The plan/ });
    answer = () => json(201, up({}));
    requests = [up({})];
    next(/^Upgrade Talos to v1\.14\.7/);
    await waitFor(() => expect(sent.length).toBe(1));
    expect((sent[0]?.body as { allowTwoControlPlanes: boolean }).allowTwoControlPlanes).toBe(true);
  });

  it("a named schematic: automatic by default; this one holds Next until it is an id and the change is confirmed, Review says it, the body carries both", async () => {
    hub();
    await toOptions();
    expect((screen.getByRole("radio", { name: "Automatic" }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("radio", { name: "This one" }));
    expect(screen.getByText(/its extensions change to this one's\. Only official extensions are accepted/)).toBeTruthy();
    expect(screen.getByText(/A machine without a schematic of its own loses anything else its image carried/)).toBeTruthy();
    const nextButton = () => screen.getByRole("button", { name: "Next: review" }) as HTMLButtonElement;
    expect(nextButton().disabled).toBe(true);
    expect(screen.getByText("The schematic is 64 lowercase hex digits.")).toBeTruthy();
    const id = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515";
    fireEvent.change(screen.getByRole("textbox", { name: "Schematic id" }), { target: { value: id.toUpperCase() } });
    expect(nextButton().disabled).toBe(true);
    fireEvent.change(screen.getByRole("textbox", { name: "Schematic id" }), { target: { value: ` ${id} ` } });
    expect(nextButton().disabled).toBe(true);
    expect(screen.getByText("Confirm that extensions may change.")).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: "Use it anyway" }));
    next("Next: review");
    await screen.findByRole("table", { name: /The plan/ });
    expect(screen.getByText(id)).toBeTruthy();
    expect(screen.getByText(/for every machine: extensions may change/)).toBeTruthy();
    answer = () => json(201, up({ schematic: id, schematicOverride: true }));
    requests = [up({ schematic: id, schematicOverride: true })];
    next(/^Upgrade Talos to v1\.14\.7/);
    await waitFor(() => expect(sent.length).toBe(1));
    const body = sent[0]?.body as { schematic?: string; schematicOverride?: boolean };
    expect(body.schematic).toBe(id);
    expect(body.schematicOverride).toBe(true);
  });

  it("automatic sends no schematic, and a 409 of an agent that cannot name one is said", async () => {
    hub();
    await toOptions();
    fireEvent.click(screen.getByRole("radio", { name: "This one" }));
    fireEvent.click(screen.getByRole("radio", { name: "Automatic" }));
    next("Next: review");
    await screen.findByRole("table", { name: /The plan/ });
    answer = () => json(409, { title: "Conflict", status: 409, conflict: "agentCannotNameSchematic" });
    next(/^Upgrade Talos to v1\.14\.7/);
    await screen.findByText("The agent cannot install a chosen schematic: update it, or choose Automatic.");
    const body = sent[0]?.body as Record<string, unknown>;
    expect("schematic" in body || "schematicOverride" in body).toBe(false);
  });

  it("Talos in step mode: workers at once held at one, the plan pauses after every machine, the body asks for step mode and no batches", async () => {
    hub();
    await toOptions();
    fireEvent.click(screen.getByRole("radio", { name: "5" }));
    fireEvent.click(screen.getByRole("radio", { name: "After every machine" }));
    expect(screen.getByText(/The next machine starts only when you press Continue\. While it waits, no node is cordoned and nothing is in flight\./)).toBeTruthy();
    expect((screen.getByRole("radio", { name: "5" }) as HTMLInputElement).disabled).toBe(true);
    next("Next: review");
    const plan = await screen.findByRole("table", { name: /The plan/ });
    expect([...plan.querySelectorAll("tbody tr td:last-child")].map((d) => d.textContent)).toEqual(Array(4).fill("alone, then a pause"));
    answer = () => json(201, up({ pauseAfterEachStep: true }));
    requests = [up({ pauseAfterEachStep: true })];
    next(/^Upgrade Talos to v1\.14\.7 on 4 machines$/);
    await waitFor(() => expect(sent.length).toBe(1));
    expect(sent[0]?.body).toEqual({ kind: "talos", toVersion: "v1.14.7", drain: true, drainTimeoutSeconds: 600, pauseAfterFirstWorker: false, pauseAfterEachStep: true, allowTwoControlPlanes: false });
  });

  it("Kubernetes: versions and checks of the kind, the agent's checks with the dry run, options without the Talos ones, a left-out control plane held, the body of the kind", async () => {
    hub();
    show("/clusters/cl-a/upgrades/new?kind=kubernetes&step=version");
    const group = await screen.findByRole("radiogroup", { name: "Kubernetes versions, newest first" });
    expect(screen.getByText(/From the Kubernetes release markers/)).toBeTruthy();
    expect(group.textContent).toContain("Upgrade path: 1 machine runs a newer Kubernetes: this would take it back.");
    fireEvent.click(within(group).getByRole("radio", { name: /v1\.37\.2/ }));
    next("Next: checks");
    const table = await screen.findByRole("table", { name: "Checks" });
    expect(screen.getByRole("heading", { name: "Checks for Kubernetes v1.37.2 on 4 machines" })).toBeTruthy();
    const rows = [...table.querySelectorAll("tr")].map((r) => r.textContent);
    expect(rows).toEqual([
      "PASSUpgrade pathv1.37.2 is at most one minor on from the lowest Kubernetes running.",
      "PASSTalos supports itEvery machine's Talos supports Kubernetes v1.37.2.",
      "PASSetcdEvery member healthy and voting, with a leader.",
      "PASSAgentThe agent manages and runs upgrades.",
      "PASSNothing else runningNo apply, agent update or upgrade is running.",
      "AGENTRemoved APIsThe agent looks for objects of the APIs this version removes, and stops before any machine if it finds one.",
      "AGENTDisruption budgetsA disruption budget stops the drain on its machine.",
      "AGENTRemoved flagsThe agent looks for flags this version removes, and stops before any machine if one is set.",
      "AGENTImage signaturesChecked by the agent before any machine changes.",
    ]);
    next("Next: options");
    await screen.findByRole("heading", { name: "Options" });
    expect(screen.queryByRole("radio", { name: "Automatic" })).toBeNull();
    expect(screen.getByRole("checkbox", { name: "Drain each machine before its kubelet changes" })).toBeTruthy();
    fireEvent.click(screen.getByRole("radio", { name: "Chosen" }));
    fireEvent.click(within(screen.getByRole("group", { name: "Chosen machines" })).getByRole("checkbox", { name: /alpha-w-1/ }));
    expect(screen.getByText("Choose every control plane not on v1.37.2 too.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Next: review" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(screen.getByRole("group", { name: "Chosen machines" })).getByRole("checkbox", { name: /alpha-cp-1/ }));
    fireEvent.click(screen.getByRole("radio", { name: "After every step" }));
    expect(screen.getByText(/A step is one control plane's images \(its API server, then the rest, once every API server is moved\), or one machine's kubelet\./)).toBeTruthy();
    next("Next: review");
    const plan = await screen.findByRole("table", { name: /The plan/ });
    expect([...plan.querySelectorAll("tbody tr")].map((r) => r.querySelectorAll("td")[3]?.textContent)).toEqual(["v1.36.3", "v1.36.3"]);
    expect(screen.getByText(/No machine reboots/)).toBeTruthy();
    expect(screen.getByText("The last step syncs the bootstrap manifests, as talosctl upgrade-k8s does.")).toBeTruthy();
    answer = () => json(201, up({ kind: "kubernetes", toVersion: "v1.37.2" }));
    requests = [up({ kind: "kubernetes", toVersion: "v1.37.2" })];
    next(/^Upgrade Kubernetes to v1\.37\.2 on 2 machines$/);
    await waitFor(() => expect(sent.length).toBe(1));
    expect(sent[0]?.body).toEqual({ kind: "kubernetes", toVersion: "v1.37.2", machineIds: ["mc-2", "mc-1"], drain: true, drainTimeoutSeconds: 600, pauseAfterFirstWorker: false, pauseAfterEachStep: true });
  });

  it.each([
    ["connected", "A Talos upgrade just ended: the hub waits for the agent's next read of the versions."],
    ["stale", "The agent does not report now: the view is old"],
  ])("Kubernetes: a view that is not current says the one cause it has: %s", async (state, words) => {
    hub();
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, state } };
    const old = { result: "unknown", reason: "viewNotCurrent" };
    kubeAnswer = () => json(200, { ...kubeTargets, versions: [{ ...kubeTargets.versions[0], checks: { ...kubeTargets.versions[0]!.checks, path: old } }] });
    show("/clusters/cl-a/upgrades/new?kind=kubernetes&step=version");
    const group = await screen.findByRole("radiogroup", { name: "Kubernetes versions, newest first" });
    fireEvent.click(within(group).getByRole("radio", { name: /v1\.37\.2/ }));
    expect(group.textContent).toContain(`Upgrade path: ${words}`);
    next("Next: checks");
    const table = await screen.findByRole("table", { name: "Checks" });
    expect(table.querySelector("tr")?.textContent).toContain(`UNKNOWNUpgrade path${words}`);
  });

  it("Kubernetes: a hub with no list of Kubernetes versions says which settings give one", async () => {
    kubeAnswer = () => json(502, { title: "Bad Gateway", status: 502, versionList: "noSource" });
    hub();
    show("/clusters/cl-a/upgrades/new?kind=kubernetes&step=version");
    await screen.findByText(/kubernetes-release-url or talos-versions-file/);
  });

  it("says why it cannot start: a viewer, a cluster that observes, requests paused", async () => {
    me = viewer;
    hub();
    show("/clusters/cl-a/upgrades/new");
    await screen.findByText(/Your role views only/);
    expect(screen.queryByRole("list", { name: "Steps" })).toBeNull();
    cleanup();
    me = operator;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, mode: "observe" } };
    show("/clusters/cl-a/upgrades/new");
    await screen.findByText(/Upgrading needs Management on/);
    cleanup();
    cluster = { ...baseCluster, apply: "report" };
    show("/clusters/cl-a/upgrades");
    await screen.findByText(/Requests are paused/);
    expect((screen.getByRole("button", { name: "Upgrade…" }) as HTMLButtonElement).disabled).toBe(true);
    // The way to resume is named, on the list and in the wizard: a link to the Attachment page, where the switch is.
    expect(screen.getByRole("link", { name: "Resume it on the Attachment tab" }).getAttribute("href")).toBe("/clusters/cl-a/attachment");
    cleanup();
    show("/clusters/cl-a/upgrades/new");
    await screen.findByText(/Requests are paused/);
    expect(screen.getByRole("link", { name: "Resume it on the Attachment tab" }).getAttribute("href")).toBe("/clusters/cl-a/attachment");
    expect(screen.queryByRole("button", { name: "Resume applying" })).toBeNull();
    // A viewer of a paused cluster gets the reason alone.
    cleanup();
    me = viewer;
    show("/clusters/cl-a/upgrades");
    await screen.findByText(/Your role views only/);
    expect(screen.queryByRole("link", { name: "Resume it on the Attachment tab" })).toBeNull();
  });
});

describe("an upgrade's page", () => {
  it("running: the machine it is on and its step, every machine's steps as chips, Stop after this machine sends a cancel", async () => {
    requests = [
      up({
        state: "running",
        startedAt: now,
        machines: [mu("10.0.0.7", "mc-1", true, "done", { startedAt: now, endedAt: "2026-12-04T09:34:10Z" }), mu("10.0.0.8", "mc-2", false, "rebooting", { startedAt: now }), mu("10.0.0.9", "mc-3", false, "pending")],
      }),
    ];
    answer = () => {
      requests = [{ ...requests[0], cancelRequested: true }];
      return json(200, requests[0]);
    };
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    expect(table.textContent).toContain("alpha-cp-1");
    expect(table.textContent).toContain("v1.14.5 → v1.14.7");
    expect(table.textContent).toContain("4 min 10 s");
    expect(screen.getByText("alpha-w-1: reboot, waiting for the new boot. 1 of 3 machines done.")).toBeTruthy();
    const row = (host: string) => within(table).getByText(host).closest("tr") as HTMLElement;
    const chips = (host: string) => Array.from(row(host).querySelectorAll(".cs .c")).map((c) => `${c.textContent?.replace(/,.*$/, "").replace("✓", "")}:${c.classList[1]}`).join(" ");
    expect(chips("alpha-cp-1")).toBe("install:done cordon:done drain:done reboot:done check:done uncordon:done");
    expect(chips("alpha-w-1")).toBe("install:done cordon:done drain:done reboot:now check:todo uncordon:todo");
    expect(chips("alpha-w-2")).toBe("install:todo cordon:todo drain:todo reboot:todo check:todo uncordon:todo");
    expect(row("alpha-w-1").className).toBe("now");
    // A machine at work says how long it has taken in the same form as one that ended.
    expect(row("alpha-w-1").querySelector(".tm")?.textContent).toMatch(/^\d+ min \d+ s$/);
    expect(row("alpha-w-1").textContent).toContain("rebooting");
    expect(row("alpha-w-2").textContent).toContain("waiting");
    expect(screen.getAllByText(/Stop is not a rollback/)).toHaveLength(1);
    next("Stop after this machine");
    await waitFor(() => expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/cancel`));
    await screen.findByText(/Stopping: the agent ends alpha-w-1/);
    expect(screen.queryByRole("button", { name: "Stop after this machine" })).toBeNull();
  });

  it("a control plane the agent reports after the workers is the machine it runs on, put off: its own group, last, in the order run", async () => {
    requests = [
      up({
        state: "running",
        startedAt: now,
        machines: [mu("10.0.0.8", "mc-2", false, "done", { startedAt: now, endedAt: now }), mu("10.0.0.9", "mc-3", false, "rebooting", { startedAt: now }), mu("10.0.0.7", "mc-1", true, "pending")],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    const text = table.textContent ?? "";
    expect(text).not.toContain("Control planes, one at a time");
    const at = (s: string) => text.indexOf(s);
    expect(at("First worker, alone")).toBeGreaterThanOrEqual(0);
    expect(at("alpha-w-1")).toBeGreaterThan(at("First worker, alone"));
    expect(at("Workers, one at a time")).toBeGreaterThan(at("alpha-w-1"));
    expect(at("alpha-w-2")).toBeGreaterThan(at("Workers, one at a time"));
    expect(at("Last: the machine the agent runs on")).toBeGreaterThan(at("alpha-w-2"));
    expect(at("alpha-cp-1")).toBeGreaterThan(at("Last: the machine the agent runs on"));
  });

  it("a finished request is shown in the order it ran, not the order of its report: the control plane that went last stays last", async () => {
    requests = [
      up({
        state: "done",
        startedAt: now,
        endedAt: "2026-12-04T09:50:00Z",
        machines: [
          mu("10.0.0.7", "mc-1", true, "done", { startedAt: "2026-12-04T09:40:00Z", endedAt: "2026-12-04T09:45:00Z" }),
          mu("10.0.0.8", "mc-2", false, "done", { startedAt: "2026-12-04T09:31:00Z", endedAt: "2026-12-04T09:32:00Z" }),
          mu("10.0.0.9", "mc-3", false, "done", { startedAt: "2026-12-04T09:33:00Z", endedAt: "2026-12-04T09:34:00Z" }),
        ],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    const text = table.textContent ?? "";
    const at = (s: string) => text.indexOf(s);
    expect(text).not.toContain("Control planes, one at a time");
    expect(at("alpha-w-1")).toBeGreaterThan(at("First worker, alone"));
    expect(at("alpha-w-2")).toBeGreaterThan(at("alpha-w-1"));
    expect(at("alpha-cp-1")).toBeGreaterThan(at("Last: the machine the agent runs on"));
    expect(at("Last: the machine the agent runs on")).toBeGreaterThan(at("alpha-w-2"));
    expect(within(table).getByRole("columnheader", { name: "Took" })).toBeTruthy();
  });

  it("Kubernetes running: a control plane whose kube-proxy field is done while the next one is at work waits for its kubelet, and the line names the one at work", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "running",
        startedAt: now,
        drain: false,
        machines: [
          mu("10.0.0.7", "mc-1", true, "settingKubeProxy", { startedAt: now, fromVersion: "v1.36.3" }),
          mu("10.0.0.8", "mc-2", true, "upgradingControllerManager", { startedAt: now, fromVersion: "v1.36.3" }),
          mu("10.0.0.9", "mc-3", false, "pending", { fromVersion: "v1.36.3" }),
        ],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    expect(screen.getByText("alpha-w-1: controller manager tried, waiting for it. 0 of 3 machines done; kubelets go after the last control plane.")).toBeTruthy();
    expect(within(table).getByRole("columnheader", { name: "Control planes, one at a time · round 2 of 3: controller manager, scheduler, kube-proxy · then kubelets" })).toBeTruthy();
    expect(within(table).getByRole("columnheader", { name: "Kubelet" })).toBeTruthy();
    expect(within(table).getByRole("columnheader", { name: "Span" })).toBeTruthy();
    const waits = within(table).getByText("alpha-cp-1").closest("tr") as HTMLElement;
    expect(waits.className).not.toBe("now");
    expect(waits.textContent).toContain("waits for kubelet");
    expect(waits.querySelector(".sw .spin")).toBeNull();
    expect(waits.querySelector(".c.now")).toBeNull();
    expect(waits.querySelector(".tm")?.textContent).toBe("–");
    expect(Array.from(waits.querySelectorAll(".c.done")).map((c) => c.textContent?.replace(/,.*$/, "").replace("✓", ""))).toEqual(["pull", "apiserver", "controller-manager", "scheduler", "kube-proxy field"]);
    const on = within(table).getByText("alpha-w-1").closest("tr") as HTMLElement;
    expect(on.className).toBe("now");
    expect(on.querySelector(".c.now")?.textContent).toContain("controller-manager");
    const w = within(table).getByText("alpha-w-2").closest("tr") as HTMLElement;
    expect(Array.from(w.querySelectorAll(".c")).map((c) => c.textContent)).toEqual(["pull", "kubelet"]);
  });

  it("where kube-proxy is off and its image is named, the step is its version and a line says that nothing starts", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "running",
        startedAt: now,
        machines: [
          mu("10.0.0.7", "mc-1", true, "settingKubeProxy", { startedAt: now, fromVersion: "v1.36.3", kubeProxyOff: "versionOnly" }),
          mu("10.0.0.8", "mc-2", true, "upgradingControllerManager", { startedAt: now, fromVersion: "v1.36.3", kubeProxyOff: "versionOnly" }),
        ],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    expect(within(table).getByRole("columnheader", { name: "Control planes, one at a time · round 2 of 3: controller manager, scheduler, kube-proxy version · then kubelets" })).toBeTruthy();
    expect(table.textContent).not.toContain("kube-proxy field");
    expect(screen.getByText("kube-proxy is off on this cluster: only its version in the configuration changes, nothing starts.")).toBeTruthy();
  });

  it("paused after the first worker: Continue sends a resume, Cancel stays, no Run the rest; a viewer gets no button", async () => {
    requests = [up({ state: "paused", pauseAfterFirstWorker: true, machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "done"), mu("10.0.0.9", "mc-3", false, "pending")] })];
    answer = () => json(409, { title: "Conflict", status: 409, conflict: "notPaused" });
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText(/Paused after the first worker/);
    expect(screen.queryByRole("button", { name: "Run the rest without pauses" })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Pause/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
    next("Continue");
    await screen.findByText("It is not paused, or a stop was asked: nothing to resume.");
    expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/resume`);
    cleanup();
    me = viewer;
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText(/Paused after the first worker/);
    expect(screen.queryByRole("button", { name: /Continue/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Stop|Cancel/ })).toBeNull();
  });

  it("running without pauses: Pause after this machine sends a pause and the request goes to step mode; an agent that cannot step is said", async () => {
    requests = [up({ state: "running", startedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "installing", { startedAt: now }), mu("10.0.0.8", "mc-2", false, "pending")] })];
    answer = (s) => {
      if (s.path.endsWith("/pause")) {
        requests = [{ ...requests[0], pauseAfterEachStep: true }];
        return json(200, requests[0]);
      }
      return json(500, {});
    };
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("alpha-cp-1: pulling and installing, no reboot yet. 0 of 2 machines done.");
    expect(screen.queryByRole("button", { name: "Run the rest without pauses" })).toBeNull();
    next("Pause after this machine");
    await waitFor(() => expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/pause`));
    await screen.findByText("alpha-cp-1: pulling and installing, no reboot yet. 0 of 2 machines done. It pauses after this step.");
    expect(screen.queryByRole("button", { name: "Pause after this machine" })).toBeNull();
    expect(screen.getByRole("button", { name: "Run the rest without pauses" })).toBeTruthy();
    expect(screen.getByRole("region", { name: "Details" }).textContent).toContain("after every step");
    cleanup();
    sent = [];
    requests = [up({ state: "running", startedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "installing", { startedAt: now })] })];
    answer = () => json(409, { title: "Conflict", status: 409, conflict: "agentCannotStep" });
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("alpha-cp-1: pulling and installing, no reboot yet. 0 of 1 machine done.");
    next("Pause after this machine");
    await screen.findByText("The agent does not run upgrades step by step: update the agent first.");
  });

  it("paused in step mode: says the cluster is whole and what Continue runs; Continue names the step and resumes, Run the rest runs without pauses", async () => {
    const paused = up({
      kind: "kubernetes",
      toVersion: "v1.37.2",
      state: "paused",
      startedAt: now,
      pauseAfterEachStep: true,
      nextStep: { machine: "10.0.0.7", machineId: "mc-1", part: "kubelet" },
      machines: [mu("10.0.0.7", "mc-1", true, "pending", { fromVersion: "v1.36.3" }), mu("10.0.0.8", "mc-2", false, "pending", { fromVersion: "v1.36.3" })],
    });
    requests = [paused];
    answer = (s) => {
      if (s.path.endsWith("/run-without-pauses")) {
        requests = [{ ...paused, state: "running", pauseAfterEachStep: false, runsWithoutPauses: true, nextStep: undefined }];
        return json(200, requests[0]);
      }
      return json(409, { title: "Conflict", status: 409, conflict: "cancelRequested" });
    };
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText(
      "Paused between steps: no node is cordoned, no change is being tried, nothing times out. Continue runs the kubelet of alpha-cp-1, then it pauses again.",
    );
    expect(screen.getByRole("table", { name: /Machines/ }).textContent).toContain("next: the kubelet of alpha-cp-1");
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
    next("Continue: the kubelet of alpha-cp-1");
    await screen.findByText("A stop was asked already: the request is ending.");
    expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/resume`);
    next("Run the rest without pauses");
    await waitFor(() => expect(sent[1]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/run-without-pauses`));
    await screen.findByText("0 of 2 machines done; kubelets go after the last control plane.");
    expect(screen.queryByRole("button", { name: /Continue/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "Run the rest without pauses" })).toBeNull();
    expect(screen.getByRole("button", { name: "Pause after this step" })).toBeTruthy();
    expect(screen.getByRole("region", { name: "Details" }).textContent).toContain("none, run without pauses");
  });

  it("paused on a disruption budget: names the held pods under the machine, and deletes only the picked ones after a confirmation", async () => {
    const hold = { namespace: "istio-system", pod: "istiod-79d674fb96-b6jkk", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["istiod"], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, always: false, controllerKind: "Deployment", controllerName: "istiod" };
    const paused = up({
      state: "paused",
      startedAt: now,
      pausedFor: "drainHeld",
      nextStep: { machine: "10.0.0.8", machineId: "mc-2", part: "machine" },
      machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "pending", { reason: "drainHeld", holds: [hold] })],
    });
    requests = [paused];
    answer = () => json(200, { ...paused, state: "running", pausedFor: undefined });
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Paused at alpha-w-1: a disruption budget held its drain; its node is uncordoned.");
    const held = screen.getByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" });
    expect(held.textContent).toContain("istio-system/istiod-79d674fb96-b6jkk");
    expect(held.textContent).toContain("Deployment istiod");
    expect(screen.getByRole("table", { name: /Machines/ }).textContent).toContain("a disruption budget held the drain");
    expect(held.parentElement?.textContent).toContain("istiod keeps 1 healthy and has 1: it lets a pod go once 2 are healthy. Once they are, Continue.");
    expect(document.body.textContent).not.toContain("second replica");
    const del = screen.getByRole("button", { name: "Delete picked pods and continue" }) as HTMLButtonElement;
    expect(del.disabled).toBe(true);
    // Continue alone tries the machine again and deletes nothing.
    expect(screen.queryByRole("button", { name: "Continue: try this machine again" })).toBeNull();
    next("Continue: try alpha-w-1 again");
    await waitFor(() => expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/resume`));
    expect(sent[0]?.body ?? {}).toEqual({});
    cleanup();
    sent = [];
    requests = [paused];
    show("/clusters/cl-a/upgrades/ur-1");
    fireEvent.click(await screen.findByRole("checkbox", { name: "Delete istio-system/istiod-79d674fb96-b6jkk" }));
    next("Delete 1 pod and continue");
    const dialog = await screen.findByRole("alertdialog", { name: "Delete 1 pod past its budget?" });
    expect(dialog.textContent).toContain("When its machine is tried again:");
    expect(dialog.textContent).toContain("istio-system/istiod-79d674fb96-b6jkk on alpha-w-1");
    expect(sent).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete 1 pod and continue" }));
    await waitFor(() => expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/resume`));
    expect(sent[0]?.body).toEqual({ deletePods: [{ namespace: "istio-system", pod: "istiod-79d674fb96-b6jkk", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01" }] });
  });

  it("waiting for a disruption budget in the drain: the held pods under the machine without boxes, when it pauses, and what the budget asks", async () => {
    const hold = { namespace: "db", pod: "pg-1", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["pg-primary"], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, always: true, controllerKind: "Cluster", controllerName: "pg" };
    const until = new Date(Date.now() + 432_500).toISOString();
    requests = [
      up({
        state: "running",
        startedAt: now,
        machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "draining", { reason: "cordonedByRun", startedAt: now, holds: [hold], heldUntil: until })],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const held = await screen.findByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" });
    expect(held.textContent).toContain("db/pg-1");
    expect(held.textContent).toContain("Cluster pg");
    expect(within(held).queryByRole("checkbox")).toBeNull();
    expect(screen.queryByRole("button", { name: /Delete picked pods/ })).toBeNull();
    const row = held.parentElement?.textContent ?? "";
    expect(row).toMatch(/The agent asks again until \d\d:\d\d UTC by its clock \(in 7 min 1[0-2] s\)\. If a budget still holds then, it gives the node back, stops this machine and the upgrade pauses on it, unless another machine of its batch failed\./);
    expect(row).toContain("pg-primary allows no disruption while its one pod runs (1 kept healthy of 1): no replica count changes that. Cluster pg made pg-1: move it the operator's way, as a switchover, and the drain goes on; or pick pg-1 at the pause.");
    expect(row).not.toContain("second replica");
    expect(screen.getByRole("table", { name: /Machines/ }).textContent).toContain("a disruption budget holds the drain");
  });

  it("waiting for a disruption budget with an agent that takes picks: deletes only the picked pod now, without a resume; then says who deleted it", async () => {
    const hold = (pod: string, uid: string) => ({ namespace: "cert-manager", pod, podUid: uid, budgets: [pod], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 2, always: false });
    const a = hold("cm-0", "11111111-1111-4111-8111-111111111111");
    const b = hold("ca-0", "22222222-2222-4222-8222-222222222222");
    const until = new Date(Date.now() + 200_000).toISOString();
    const w = (over: Partial<MachineUpgradeProgress>) => mu("10.0.0.8", "mc-2", false, "draining", { reason: "cordonedByRun", startedAt: now, holds: [a, b], heldUntil: until, takesPicks: true, ...over });
    const waits = (over: Partial<MachineUpgradeProgress>, more: Partial<UpgradeRequest> = {}) => up({ state: "running", startedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "done"), w(over)], ...more });
    const del = { namespace: "cert-manager", pod: "cm-0", podUid: a.podUid, machine: "10.0.0.8", at: "2026-12-04T14:07:00Z", by: { kind: "user" as const, id: "us-1", name: "operator@example.test" } };
    requests = [waits({})];
    answer = () => {
      requests = [waits({}, { podDeletions: [{ ...del, waits: true }] })];
      return json(200, requests[0]);
    };
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const held = await screen.findByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" });
    expect((screen.getByRole("button", { name: "Delete picked pods now" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(held).getByRole("checkbox", { name: "Delete cert-manager/cm-0" }));
    next("Delete 1 pod now");
    const dialog = await screen.findByRole("alertdialog", { name: "Delete 1 pod past its budget now?" });
    expect(dialog.textContent).toContain("At the agent's next try:cert-manager/cm-0 on alpha-w-1");
    expect(dialog.textContent).toContain("only while this drain waits");
    expect(dialog.textContent).not.toContain("installed");
    expect(sent).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete 1 pod now" }));
    await waitFor(() => expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/delete-held-pods`));
    expect(sent[0]?.body).toEqual({ pods: [{ namespace: "cert-manager", pod: "cm-0", podUid: a.podUid }] });
    // Asked: its row says who, and it cannot be picked twice; the other still can.
    await screen.findByText(/^Picked 14:07 UTC by/);
    expect(screen.queryByRole("checkbox", { name: "Delete cert-manager/cm-0" })).toBeNull();
    expect((screen.getByRole("checkbox", { name: "Delete cert-manager/ca-0" }) as HTMLInputElement).checked).toBe(false);
    cleanup();
    // Deleted: the row stays with who and when beside the pod still held.
    requests = [waits({ holds: [b] }, { podDeletions: [{ ...del, deletedAt: "2026-12-04T14:08:00Z" }] })];
    show("/clusters/cl-a/upgrades/ur-1");
    const after = await screen.findByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" });
    expect(after.textContent).toMatch(/cert-manager\/cm-0Deleted 14:08 UTC, picked by .*operator@example\.test/);
    cleanup();
    // Before the install the deletion comes after it: the dialog says so.
    requests = [waits({ state: "pending", reason: "drainHeld" })];
    show("/clusters/cl-a/upgrades/ur-1");
    fireEvent.click(await screen.findByRole("checkbox", { name: "Delete cert-manager/ca-0" }));
    next("Delete 1 pod now");
    expect((await screen.findByRole("alertdialog")).textContent).toContain("On alpha-w-1 the new version is installed and the node cordoned first: some minutes.");
  });

  it("waiting for a disruption budget, the pods no longer waited for are refused in words", async () => {
    const h = { namespace: "db", pod: "pg-1", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["pg"], always: false };
    requests = [up({ state: "running", startedAt: now, machines: [mu("10.0.0.8", "mc-2", false, "draining", { reason: "cordonedByRun", startedAt: now, holds: [h], heldUntil: new Date(Date.now() + 200_000).toISOString(), takesPicks: true })] })];
    answer = () => json(409, { title: "Conflict", status: 409, conflict: "podNotHeld" });
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    fireEvent.click(await screen.findByRole("checkbox", { name: "Delete db/pg-1" }));
    next("Delete 1 pod now");
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete 1 pod now" }));
    await screen.findByText("The request no longer waits for a picked pod: read the list again.");
  });

  it("waiting for a disruption budget before the cordon: the node untouched, a budget short of healthy lets go by itself", async () => {
    const hold = { namespace: "web", pod: "front-0", podUid: "11111111-1111-4111-8111-111111111111", budgets: ["front"], disruptionsAllowed: 0, currentHealthy: 2, desiredHealthy: 2, expectedPods: 3, always: false };
    requests = [
      up({
        state: "running",
        startedAt: now,
        machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "pending", { reason: "drainHeld", holds: [hold], heldUntil: new Date(Date.now() - 1000).toISOString() })],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const held = await screen.findByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" });
    const row = held.parentElement?.textContent ?? "";
    expect(row).toContain("The agent's wait is over. If a budget still holds then, it stops this machine and the upgrade pauses on it, unless another machine of its batch failed.");
    expect(row).not.toContain("gives the node back");
    expect(row).toContain("front keeps 2 healthy and has 2: it lets a pod go once 3 are healthy. If pods of it wait elsewhere, the drain goes on by itself.");
  });

  it("paused on a disruption budget after the drain evicted a pod whose volume is on that node: names it and says Continue repeats it", async () => {
    const hold = { namespace: "kv", pod: "kv-1", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["kv"], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 2, expectedPods: 3, always: false, controllerKind: "StatefulSet", controllerName: "kv" };
    const waiting = { namespace: "kv", pod: "kv-0", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03", claim: "data-kv-0", controllerKind: "StatefulSet", controllerName: "kv" };
    const paused = up({
      state: "paused",
      startedAt: now,
      pausedFor: "drainHeld",
      nextStep: { machine: "10.0.0.8", machineId: "mc-2", part: "machine" },
      machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "pending", { reason: "drainHeld", holds: [hold], waiting: [waiting] })],
    });
    requests = [paused];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Paused at alpha-w-1: a disruption budget held its drain; its node is uncordoned.");
    expect(screen.getByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" }).textContent).toContain("kv/kv-1");
    const w = screen.getByRole("table", { name: "Evicted by this drain, waiting for this node" });
    expect(w.textContent).toContain("kv/kv-0");
    expect(w.textContent).toContain("data-kv-0");
    expect(w.textContent).toContain("StatefulSet kv");
    expect(w.parentElement?.textContent).toContain("Continue repeats this: the node is cordoned again and kv-0 is evicted again, with a volume only this node mounts.");
    expect(w.parentElement?.textContent).toContain("Pick the held pods to delete, or stop, then upgrade this machine without a drain.");
    expect(screen.queryByRole("checkbox", { name: "Delete kv/kv-0" })).toBeNull();
  });

  it("two machines of a batch held: one pause names both and since when, and one resume deletes the picks of both", async () => {
    const hold = (ns: string, pod: string, uid: string) => ({ namespace: ns, pod, podUid: uid, budgets: [pod], disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, always: false });
    const a = hold("web", "front-0", "11111111-1111-4111-8111-111111111111");
    const b = hold("db", "pg-0", "22222222-2222-4222-8222-222222222222");
    const paused = up({
      state: "paused",
      startedAt: now,
      pausedFor: "drainHeld",
      pausedAt: "2026-12-04T09:27:00Z",
      nextStep: { machine: "10.0.0.8", machineId: "mc-2", part: "machine" },
      machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "pending", { reason: "drainHeld", holds: [a] }), mu("10.0.0.9", "mc-3", false, "pending", { reason: "drainHeld", holds: [b] })],
    });
    requests = [paused];
    answer = () => json(200, { ...paused, state: "running", pausedFor: undefined });
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText(/^Paused at alpha-w-1, alpha-w-2: a disruption budget held their drains; their nodes are uncordoned\. Paused for \d+\S*( \d+\S+)?, since 09:27:00 UTC\.$/);
    expect(screen.getByRole("table", { name: "Pods a disruption budget holds on alpha-w-1" })).toBeTruthy();
    expect(screen.getByRole("table", { name: "Pods a disruption budget holds on alpha-w-2" })).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: "Delete web/front-0" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Delete db/pg-0" }));
    expect(document.querySelector(".heldbar")?.textContent).toContain("2 pods picked on alpha-w-1, alpha-w-2");
    next("Delete 2 pods and continue");
    const dialog = await screen.findByRole("alertdialog", { name: "Delete 2 pods past their budgets?" });
    expect(dialog.textContent).toContain("When their machines are tried again:");
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete 2 pods and continue" }));
    await waitFor(() => expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/upgrade-requests/ur-1/resume`));
    expect(sent[0]?.body).toEqual({
      deletePods: [
        { namespace: "web", pod: "front-0", podUid: "11111111-1111-4111-8111-111111111111" },
        { namespace: "db", pod: "pg-0", podUid: "22222222-2222-4222-8222-222222222222" },
      ],
    });
  });

  it("paused in step mode by an agent that names no step: Continue runs the next step", async () => {
    requests = [up({ state: "paused", pauseAfterEachStep: true, machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "pending")] })];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText(/no machine is being changed, nothing times out\. Continue runs the next step, then it pauses again\./);
    expect(screen.getByRole("button", { name: "Continue" })).toBeTruthy();
  });

  it("a Kubernetes request done by an agent that synced the manifests leaves nothing to finish", async () => {
    requests = [up({ kind: "kubernetes", toVersion: "v1.37.2", state: "done", endedAt: now, manifests: { state: "done", machine: "10.0.0.7" }, machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })] })];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Components and kubelets run the version.");
    expect(screen.queryByRole("region", { name: "To finish" })).toBeNull();
    expect(document.body.textContent).not.toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s");
  });

  it("the manifests step is the last row of the machines: its state, why, and the control plane it read", async () => {
    requests = [up({ kind: "kubernetes", toVersion: "v1.37.2", state: "running", manifests: { state: "syncingManifests", machine: "10.0.0.7", machineId: "mc-1" }, machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })] })];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    await waitFor(() => expect(table.textContent).toContain("Bootstrap manifests, after every machine"));
    const row = within(table).getByText("syncing").closest("tr");
    expect(row?.textContent).toContain("read from this control plane");
    expect(row?.className).toBe("now");
    expect(screen.queryByRole("region", { name: "To finish" })).toBeNull();
  });

  it("a failed sync of the manifests says why on its row and how to finish", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "failed",
        reason: "manifestsSyncFailed",
        endedAt: now,
        manifests: { state: "failed", reason: "manifestsDiffer", machine: "10.0.0.7" },
        machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    await waitFor(() => expect(table.textContent).toContain("the control planes render different bootstrap manifests"));
    expect(within(table).getByText("failed").closest("tr")?.className).toBe("bad");
    const card = screen.getByRole("region", { name: "To finish" });
    expect(card.textContent).toContain("the bootstrap manifests did not sync (the control planes render different bootstrap manifests)");
    expect(within(card).getByRole("list", { name: "The command that syncs the manifests" }).textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s --to v1.37.2");
  });

  it("a request the hub stopped following while it synced says the sync did not finish, never syncing, and how to finish", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "failed",
        reason: "agentLost",
        endedAt: now,
        manifests: { state: "syncingManifests", machine: "10.0.0.7", machineId: "mc-1" },
        machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    await waitFor(() => expect(table.textContent).toContain("Bootstrap manifests, after every machine"));
    expect(table.textContent).not.toContain("syncing");
    expect(within(table).getByText("not finished").closest("tr")?.className).not.toBe("now");
    const card = screen.getByRole("region", { name: "To finish" });
    expect(card.textContent).toContain("is not known to have finished");
    expect(within(card).getByRole("list", { name: "The command that syncs the manifests" }).textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s --to v1.37.2");
  });

  it("a sync skipped on a final request names no control plane to come; a control plane that could not be read is not one read from", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "canceled",
        endedAt: now,
        manifests: { state: "skipped", reason: "canceled" },
        machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    let table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    await waitFor(() => expect(table.textContent).toContain("Bootstrap manifests, after every machine"));
    expect(table.textContent).not.toContain("no control plane read yet");
    expect(screen.getByRole("region", { name: "To finish" }).textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s --to v1.37.2");
    cleanup();
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "failed",
        reason: "manifestsSyncFailed",
        endedAt: now,
        manifests: { state: "failed", reason: "manifestsUnread", machine: "10.0.0.7", machineId: "mc-1" },
        machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })],
      }),
    ];
    show("/clusters/cl-a/upgrades/ur-1");
    table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    await waitFor(() => expect(table.textContent).toContain("Bootstrap manifests, after every machine"));
    const row = within(table).getByText("failed").closest("tr");
    expect(row?.textContent).not.toContain("read from this control plane");
    expect(row?.textContent).toContain("the last control plane the sync was tried from");
    expect(row?.textContent).toContain("a control plane, its manifests or the inventory could not be read");
  });

  it("an object kept for want of an inventory annotation: the card gives the command that deletes it and the one that keeps it", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.2",
        state: "failed",
        reason: "manifestsSyncFailed",
        endedAt: now,
        manifests: { state: "failed", reason: "manifestsNotOwned", machine: "10.0.0.7", machineId: "mc-1" },
        machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const card = await screen.findByRole("region", { name: "To finish" });
    expect(card.textContent).toContain("carries no inventory annotation, so it was kept");
    expect(card.textContent).toContain("The first command below deletes it");
    expect(within(card).getByRole("list", { name: "The command that syncs the manifests" }).textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s --to v1.37.2");
    expect(within(card).getByRole("list", { name: "The command that syncs the manifests and deletes nothing" }).textContent).toContain("--manifests-no-prune");
  });

  it("the commands to finish name the cluster's files and contexts typed in this browser, never the current context", async () => {
    localStorage.setItem("minosd.talosconfig.cl-a", "~/clusters/alpha/talosconfig");
    localStorage.setItem("minosd.talosContext.cl-a", "alpha");
    localStorage.setItem("minosd.kubeconfig.cl-a", "~/clusters/alpha/kubeconfig");
    localStorage.setItem("minosd.kubeContext.cl-a", "admin@alpha");
    try {
      requests = [up({ state: "failed", endedAt: now, machines: [mu("10.0.0.9", "mc-3", false, "installedNotRebooted", { reason: "rebootNotSeen" })] })];
      hub();
      show("/clusters/cl-a/upgrades/ur-1");
      const left = await screen.findByRole("region", { name: "Left to finish" });
      expect(left.textContent).toContain("talosctl --talosconfig ~/clusters/alpha/talosconfig --context alpha -n 10.0.0.9 reboot");
      expect(left.textContent).toContain("kubectl --kubeconfig ~/clusters/alpha/kubeconfig --context admin@alpha uncordon alpha-w-2");
      cleanup();
      requests = [up({ kind: "kubernetes", toVersion: "v1.37.2", state: "done", endedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })] })];
      show("/clusters/cl-a/upgrades/ur-1");
      const card = await screen.findByRole("region", { name: "To finish" });
      expect(card.textContent).toContain("talosctl --talosconfig ~/clusters/alpha/talosconfig --context alpha upgrade-k8s --to v1.37.2");
    } finally {
      localStorage.clear();
    }
  });

  it("a Kubernetes request done by an older agent says the manifests are left, with the command to copy", async () => {
    requests = [up({ kind: "kubernetes", toVersion: "v1.37.2", state: "done", endedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "done", { fromVersion: "v1.36.3" })] })];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Components and kubelets run the version.");
    const card = screen.getByRole("region", { name: "To finish" });
    expect(card.textContent).toContain("The bootstrap manifests are not synced");
    expect(within(card).getByRole("list", { name: "The command that syncs the manifests" }).textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s --to v1.37.2");
    cleanup();
    requests = [up({ kind: "kubernetes", toVersion: "v1.37.2; rm -rf /", state: "done", endedAt: now })];
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Components and kubelets run the version.");
    expect(screen.getByRole("region", { name: "To finish" }).textContent).not.toContain("talosctl");
    cleanup();
    requests = [up({ state: "done", endedAt: now })];
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Every machine runs the version.");
    expect(screen.queryByRole("region", { name: "To finish" })).toBeNull();
  });

  it("a node the agent cannot say is its own may be left cordoned: check it, then uncordon it", async () => {
    requests = [up({ state: "done", endedAt: now, machines: [mu("10.0.0.8", "mc-2", false, "done", { reason: "cordonKept" }), mu("10.0.0.9", "mc-3", false, "alreadyAt", { reason: "cordonKept" })] })];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    const left = await screen.findByRole("region", { name: "Left to finish" });
    expect(left.textContent).toContain("A node may be left cordoned: check it with kubectl get node, and uncordon it if it is.");
    expect(left.textContent).toContain("kubectl --kubeconfig KUBECONFIG_FILE --context KUBE_CONTEXT get node alpha-w-1");
    expect(left.textContent).toContain("kubectl --kubeconfig KUBECONFIG_FILE --context KUBE_CONTEXT uncordon alpha-w-2");
  });

  describe("a Kubernetes request that left the control plane mixed", () => {
    const later = "2026-12-04T09:31:00Z";
    const comp = (kind: string, name: string, versions: string[]) => ({ name, kind, source: "talos", versions, images: [], moreImages: false, ready: 3, desired: 3, state: "healthy" });
    // controlplane-1's API server and controller manager moved, its scheduler taken back.
    const mixed = (observedAt: string) => ({
      ...noComponents,
      observedAt,
      components: [
        comp("staticPod", "kube-apiserver", ["v1.37.4", "v1.36.3"]),
        comp("staticPod", "kube-controller-manager", ["v1.36.3", "v1.37.4"]),
        comp("staticPod", "kube-scheduler", ["v1.36.3"]),
        comp("service", "kubelet", ["v1.36.3"]),
        comp("service", "etcd", ["3.6.5"]),
      ],
    });
    const failed = () =>
      up({ kind: "kubernetes", toVersion: "v1.37.4", state: "failed", reason: "gateFailed", endedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "failed", { reason: "tryRolledBack", fromVersion: "v1.36.3" })] });

    it("names the components on two versions and the command that finishes them", async () => {
      requests = [failed()];
      components = mixed(later);
      hub();
      show("/clusters/cl-a/upgrades/ur-1");
      const card = await screen.findByRole("region", { name: "The control plane is mixed" });
      expect(card.textContent).toContain("API serverv1.36.3, v1.37.4 · mixed");
      expect(card.textContent).toContain("Controller managerv1.36.3, v1.37.4 · mixed");
      expect(card.textContent).toContain("Schedulerv1.36.3");
      expect(card.textContent).not.toContain("Schedulerv1.36.3 · mixed");
      expect(card.textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT upgrade-k8s --to v1.37.4");
    });

    it("is not said from a read made before the request ended, nor for a request that is done", async () => {
      requests = [failed()];
      components = mixed("2026-12-04T09:29:00Z");
      hub();
      show("/clusters/cl-a/upgrades/ur-1");
      await screen.findByRole("table", { name: /Machines/ });
      expect(screen.queryByRole("region", { name: "The control plane is mixed" })).toBeNull();
      cleanup();
      requests = [up({ kind: "kubernetes", toVersion: "v1.37.4", state: "done", endedAt: now, manifests: { state: "done" }, machines: [mu("10.0.0.7", "mc-1", true, "done")] })];
      components = mixed(later);
      show("/clusters/cl-a/upgrades/ur-1");
      await screen.findByRole("table", { name: /Machines/ });
      expect(screen.queryByRole("region", { name: "The control plane is mixed" })).toBeNull();
    });
  });

  it("ended: rolled back by Talos and installed, not rebooted, each with its talosctl commands", async () => {
    requests = [
      up({
        state: "failed",
        reason: "rolledBackByTalos",
        endedAt: now,
        machines: [
          mu("10.0.0.7", "mc-1", true, "rolledBackByTalos", { reason: "rolledBackByTalos" }),
          mu("10.0.0.8", "mc-2", false, "installedNotRebooted", { reason: "canceled" }),
          mu("10.0.0.9", "mc-3", false, "skipped", { reason: "halted" }),
        ],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Talos booted a machine's previous version again: the rollout stopped there.");
    const left = screen.getByRole("region", { name: "Left to finish" });
    expect(left.textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT -n 10.0.0.7 dmesg");
    expect(left.textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT -n 10.0.0.8 reboot");
    expect(left.textContent).toContain("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT -n 10.0.0.8 rollback");
    expect(left.textContent).not.toContain("10.0.0.9");
    expect(screen.getByRole("table", { name: /Machines/ }).textContent).toContain("rolled back by Talos");
    expect(screen.queryByRole("button", { name: /Stop/ })).toBeNull();
  });

  it("done on chosen machines: says so of those, not of every machine", async () => {
    requests = [
      up({ state: "done", endedAt: now, machineIds: ["mc-2"], machines: [mu("10.0.0.8", "mc-2", false, "done"), mu("10.0.0.7", "mc-1", true, "notChosen")] }),
      up({ id: "ur-2", kind: "kubernetes", toVersion: "v1.37.2", state: "done", endedAt: now, machineIds: ["mc-1"], machines: [mu("10.0.0.7", "mc-1", true, "done"), mu("10.0.0.8", "mc-2", false, "notChosen")] }),
    ];
    hub();
    const first = show("/clusters/cl-a/upgrades/ur-1");
    expect(await screen.findByText("Every chosen machine runs the version.")).toBeTruthy();
    first.unmount();
    show("/clusters/cl-a/upgrades/ur-2");
    expect(await screen.findByText("Components and the chosen machines' kubelets run the version.")).toBeTruthy();
  });

  it("a Kubernetes request is titled by its kind, and a kubelet that did not stay leaves its node cordoned with the command", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.3",
        drain: true,
        state: "failed",
        reason: "gateFailed",
        endedAt: now,
        machines: [
          mu("10.0.0.7", "mc-1", true, "failed", { reason: "halted" }),
          mu("10.0.0.8", "mc-2", false, "failed", { reason: "tryRolledBack" }),
        ],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByRole("heading", { name: "Upgrade Kubernetes to v1.37.3" });
    const left = screen.getByRole("region", { name: "Left to finish" });
    expect(left.textContent).toContain("kubectl --kubeconfig KUBECONFIG_FILE --context KUBE_CONTEXT uncordon");
    expect(left.textContent).not.toContain("10.0.0.7");
  });

  it("a control plane that failed on its API server is not said to stay cordoned", async () => {
    requests = [
      up({
        kind: "kubernetes",
        toVersion: "v1.37.3",
        drain: true,
        state: "failed",
        reason: "gateFailed",
        endedAt: now,
        machines: [mu("10.0.0.7", "mc-1", true, "failed", { reason: "tryRolledBack" }), mu("10.0.0.8", "mc-2", false, "pending")],
      }),
    ];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByRole("heading", { name: "Upgrade Kubernetes to v1.37.3" });
    const left = screen.getByRole("region", { name: "Left to finish" });
    expect(left.textContent).not.toContain("so its node stays cordoned");
    expect(left.textContent).toContain("If it was the kubelet");
    expect(left.textContent).toContain("kubectl --kubeconfig KUBECONFIG_FILE --context KUBE_CONTEXT get node");
  });

  it("pending: Cancel; before any report the machines are said to come", async () => {
    requests = [up({})];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Listed once the agent takes the request.");
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
  });

  it("says the schematic it names, and nothing of one it does not", async () => {
    const id = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515";
    requests = [up({ schematic: id, schematicOverride: true })];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    expect(await screen.findByText(id)).toBeTruthy();
    expect(screen.getByText(/change confirmed/)).toBeTruthy();
    cleanup();
    requests = [up({})];
    hub();
    show("/clusters/cl-a/upgrades/ur-1");
    await screen.findByText("Details");
    expect(screen.queryByText("Schematic")).toBeNull();
  });

  it("an id the hub does not have", async () => {
    hub();
    show("/clusters/cl-a/upgrades/ur-404");
    await screen.findByText(/no upgrade with this id/);
  });
});

describe("the list", () => {
  it("filters on the server with the filter in the address, and a row opens its request", async () => {
    requests = [up({ state: "done", endedAt: now, machines: [mu("10.0.0.7", "mc-1", true, "done")] }), up({ id: "ur-2", state: "failed", reason: "drainBlocked" })];
    hub();
    show("/clusters/cl-a/upgrades");
    const table = await screen.findByRole("table", { name: "Upgrades, newest first" });
    expect(table.textContent).toContain("1 of 1 done");
    expect(table.textContent).toContain("A machine could not be drained in time");
    fireEvent.click(screen.getByRole("button", { name: "Failed" }));
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades?state=failed"));
    await waitFor(() => expect(listed.at(-1)?.getAll("state")).toEqual(["failed"]));
    expect(screen.getByRole("link", { name: "Upgrade…" }).getAttribute("href")).toBe("/clusters/cl-a/upgrades/new");
    expect(table.textContent).toContain("Talos v1.14.7");
    fireEvent.click(await screen.findByText("A machine could not be drained in time: a disruption budget, for one."));
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/upgrades/ur-2"));
  });
});
