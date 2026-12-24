// What the agent reported is shown in its colours only while its cluster is
// connected. When the cluster is stale or disconnected, health, readiness,
// stages and versions stay on the screen as the hub keeps them, grey and
// marked "last known" with how old they are, never green. Each screen that
// shows them is rendered against a stand-in for the hub with one cluster in
// each of the three states.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { agentTone, isLive, lastKnown } from "../lib/attention";
import { parseClusterFilter } from "../lib/query";
import ClusterMachines from "./ClusterMachines";
import ClusterSummary from "./ClusterSummary";
import Changes from "./Changes";
import Clusters from "./Clusters";
import ScopeList from "../shell/scope";
import MachineDetail from "./MachineDetail";
import Machines from "./Machines";
import { unasked } from "../test/answers";

const api = "/api/v1alpha1";
const states = ["connected", "stale", "disconnected"] as const;
type State = (typeof states)[number];
const names: Record<State, string> = { connected: "alpha", stale: "beta", disconnected: "gamma" };

let seen = "";

function cluster(state: State) {
  return {
    id: `cl-${state}`,
    name: names[state],
    labels: {},
    etag: "1",
    createdAt: seen,
    leadBy: "hub", attachment: { state, mode: "observe", attachedAt: seen, lastSeenAt: seen },
    observed: {
      observedAt: seen,
      talosVersions: ["v1.14.5"],
      kubernetesVersion: "v1.35.1",
      health: "healthy",
      machines: { total: 1, controlPlane: 1, worker: 0, ready: 1 },
    },
  };
}

function machine(state: State) {
  return {
    id: `mc-${state}`,
    clusterId: `cl-${state}`,
    hostname: `${names[state]}-cp-1`,
    role: "controlplane",
    stage: "running",
    ready: true,
    versions: { talos: "v1.14.5", kubelet: "v1.35.1", kernel: "6.18.2-talos", extensions: [] },
    addresses: ["10.0.0.1"],
    lastSeenAt: seen,
  };
}

function json(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
}

const problem = (status: number) => new Response(JSON.stringify({ title: "Service Unavailable", status }), { status, headers: { "Content-Type": "application/problem+json" } });

function hub() {
  const clusters = states.map(cluster);
  const machines = states.map(machine);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const u = new URL(String(url), location.origin);
      const p = u.pathname;
      if (p === `${api}/clusters`) {
        const want = u.searchParams.getAll("attachmentState");
        return json({ items: clusters.filter((c) => !want.length || want.includes(c.attachment.state)) });
      }
      if (p === `${api}/machines`) return json({ items: machines });
      let m = /^\/api\/v1alpha1\/clusters\/([^/]+)$/.exec(p);
      if (m) return json(clusters.find((c) => c.id === m?.[1]));
      m = /^\/api\/v1alpha1\/clusters\/([^/]+)\/health$/.exec(p);
      if (m) {
        return json({
          clusterId: m[1],
          status: "healthy",
          observedAt: seen,
          conditions: [{ source: "talos", type: "etcd", status: "true" }],
          etcdMembers: [{ memberId: "1", name: "cp-1", learner: false, peerUrls: ["10.0.0.1:2380"], healthy: true }],
        });
      }
      m = /^\/api\/v1alpha1\/clusters\/([^/]+)\/components$/.exec(p);
      if (m) {
        return json({
          clusterId: m[1],
          kubernetes: "read",
          talosNotRead: [],
          observedAt: seen,
          components: [
            { name: "etcd", kind: "service", source: "talos", versions: ["3.6.5"], images: [], moreImages: false, ready: 1, desired: 1, state: "healthy" },
            { name: "coredns", kind: "deployment", source: "kubernetes", versions: ["v1.12.4"], images: [], moreImages: false, ready: 2, desired: 2, state: "healthy" },
          ],
        });
      }
      m = /^\/api\/v1alpha1\/clusters\/([^/]+)\/machines$/.exec(p);
      if (m) return json({ items: machines.filter((x) => x.clusterId === m?.[1]) });
      m = /^\/api\/v1alpha1\/machines\/([^/]+)\/intent-report$/.exec(p);
      if (m) return json({ machineId: m[1], clusterId: "", hostname: "", comparison: "none", paths: [] });
      m = /^\/api\/v1alpha1\/machines\/([^/]+)$/.exec(p);
      if (m) return json(machines.find((x) => x.id === m?.[1]));
      return unasked(p);
    }),
  );
}

function show(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/scope" element={<ScopeList onPick={() => undefined} />} />
          <Route path="/changes" element={<Changes />} />
          <Route path="/clusters" element={<Clusters />} />
          <Route path="/clusters/:id" element={<ClusterSummary />} />
          <Route path="/clusters/:id/machines" element={<ClusterMachines />} />
          <Route path="/machines" element={<Machines />} />
          <Route path="/machines/:id" element={<MachineDetail />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  // Four minutes ago: past the stale time, as a hub would show it.
  seen = new Date(Date.now() - 4 * 60_000 - 5_000).toISOString();
  hub();
  // jsdom has no layout: the lists' scrollers get a size, so that their
  // virtual rows are drawn.
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

/** The row of a list that holds text. */
async function rowWith(table: string, text: string): Promise<HTMLElement> {
  return waitFor(() => {
    const row = [...screen.getByRole("table", { name: table }).querySelectorAll<HTMLElement>("tbody tr[data-index]")].find((r) => r.textContent?.includes(text));
    expect(row).toBeTruthy();
    return row as HTMLElement;
  });
}

/** Grey and marked as last known, with how old it is: never green. */
function expectLastKnown(el: Element | null) {
  expect(el).toBeTruthy();
  expect(el?.classList.contains("ok")).toBe(false);
  expect(el?.hasAttribute("data-last-known")).toBe(true);
  expect(el?.getAttribute("title")).toBe("last updated 4m ago");
}

/** In its own colour, and not marked. */
function expectCurrent(el: Element | null) {
  expect(el).toBeTruthy();
  expect(el?.hasAttribute("data-last-known")).toBe(false);
  expect(el?.closest("[data-last-known]")).toBeNull();
}

describe("what the agent reported, by the state of its cluster", () => {
  it("the cluster's header counts its machines in the right number", async () => {
    const counted = { ...cluster("connected"), observed: { ...cluster("connected").observed, machines: { total: 4, controlPlane: 3, worker: 1, ready: 4 } } };
    const inner = globalThis.fetch;
    vi.stubGlobal("fetch", async (url: string | URL | Request, init?: RequestInit) =>
      new URL(String(url), location.origin).pathname === `${api}/clusters/cl-connected` ? json(counted) : inner(url, init),
    );
    show("/clusters/cl-connected");
    expect((await screen.findByTitle("3 control planes, 1 worker")).textContent).toBe("· 3 + 1");
  });

  it("a detached cluster's header says detached beside the last known health, never green", async () => {
    const detached = { ...cluster("connected"), attachment: { ...cluster("connected").attachment, state: "detached" } };
    const inner = globalThis.fetch;
    vi.stubGlobal("fetch", async (url: string | URL | Request, init?: RequestInit) =>
      new URL(String(url), location.origin).pathname === `${api}/clusters/cl-connected` ? json(detached) : inner(url, init),
    );
    show("/clusters/cl-connected");
    const h1 = await screen.findByRole("heading", { level: 1, name: "alpha" });
    const head = h1.parentElement as HTMLElement;
    await waitFor(() => expect(within(head).getByText("Detached")).toBeTruthy());
    expect(head.querySelector(".s.ok")).toBeNull();
    expectLastKnown(head.querySelector(".sub .s"));
    expect(await screen.findByText("Detached. Showing the last known data.")).toBeTruthy();
    expect(screen.queryByText("No issues")).toBeNull();
  });

  it("the menu of the clusters shows a health in its colour only while the agent is connected", async () => {
    show("/scope");
    const badge = async (name: string) => (await screen.findByRole("link", { name: new RegExp(`^${name}`) })).querySelector(".s") as HTMLElement;
    expect((await badge("alpha")).className).toContain("ok");
    for (const name of ["beta", "gamma"]) {
      expectLastKnown(await badge(name));
      expect((await badge(name)).textContent).toContain("Healthy");
    }
  });

  it("machines that were not read are said so, not as loading", async () => {
    const inner = globalThis.fetch;
    vi.stubGlobal("fetch", async (url: string | URL | Request, init?: RequestInit) =>
      new URL(String(url), location.origin).pathname === `${api}/clusters/cl-connected/machines` ? problem(503) : inner(url, init),
    );
    show("/clusters/cl-connected");
    const machines = await screen.findByRole("table", { name: "Machines of alpha, not ready first" });
    expect(machines.textContent).toContain("Couldn't load machines.");
    expect(screen.getByRole("table", { name: "Versions" }).textContent).toContain("Couldn't load versions.");
    expect(screen.queryByText("Loading…")).toBeNull();
  });

  it("a cluster the changes are filtered by that cannot be looked up is said so, not as being looked up", async () => {
    vi.stubGlobal("fetch", async () => problem(503));
    show("/changes?q=cluster:alpha");
    await waitFor(() => expect(screen.getAllByText("Couldn't load the cluster").length).toBeGreaterThan(0));
    expect(screen.queryByText("Loading…")).toBeNull();
  });

  it("the browser tab names the cluster's page and the cluster", async () => {
    show("/clusters/cl-connected/machines");
    await waitFor(() => expect(document.title).toBe("Machines · alpha · minosd"));
  });

  it("a silent agent is an alert, not a green line", async () => {
    show("/clusters/cl-stale");
    expect(await screen.findByRole("heading", { level: 3, name: "Agent not responding" })).toBeTruthy();
    expect(screen.queryByText("No issues")).toBeNull();
  });

  it("the conditions say since when, the hub first saw each in its state", async () => {
    const since = new Date(Date.now() - 12 * 60_000).toISOString();
    const inner = globalThis.fetch;
    vi.stubGlobal("fetch", async (url: string | URL | Request, init?: RequestInit) =>
      new URL(String(url), location.origin).pathname === `${api}/clusters/cl-connected/health`
        ? json({ clusterId: "cl-connected", status: "healthy", observedAt: seen, conditions: [{ source: "talos", type: "etcd", status: "true", since }, { source: "talos", type: "time", status: "true" }], etcdMembers: [] })
        : inner(url, init),
    );
    show("/clusters/cl-connected");
    const conds = await screen.findByRole("table", { name: "Health conditions" });
    const rows = await waitFor(() => {
      const r = [...conds.querySelectorAll("tbody tr")];
      expect(r).toHaveLength(2);
      return r;
    });
    const cell = rows[0]?.querySelectorAll("td")[4];
    expect(cell?.textContent).toBe("12m");
    expect(cell?.querySelector("span")?.getAttribute("title")).toBe(`${since.slice(0, 10)} ${since.slice(11, 16)} UTC`);
    expect(rows[1]?.querySelectorAll("td")[4]?.textContent).toBe("—");
  });

  it("is current only while connected, and says how old it is otherwise", () => {
    const at = new Date(Date.now() - 7 * 60_000).toISOString();
    expect(isLive("connected")).toBe(true);
    expect(lastKnown("connected", at, Date.now())).toBeUndefined();
    for (const s of ["stale", "disconnected", "detached", "pending", "a state not known yet"]) {
      expect(isLive(s)).toBe(false);
      expect(lastKnown(s, at, Date.now())).toBe("last updated 7m ago");
    }
    expect(lastKnown("stale", undefined, Date.now())).toBe("out of date");
    expect(agentTone("connected")).toBe("ok");
    expect(agentTone("stale")).toBe("warn");
    expect(agentTone("disconnected")).toBe("crit");
    expect(parseClusterFilter("agent:stale")).toEqual({ params: { attachmentState: ["stale"] } });
  });

  it("the clusters list: health, versions and machines grey unless connected", async () => {
    show("/clusters");
    for (const s of states) {
      const row = await rowWith("Clusters", names[s]);
      const cells = row.querySelectorAll("td");
      // Connected, the state is the health; otherwise it is the agent's, with the last known health beneath.
      const health = (s === "connected" ? cells[1]?.querySelector(".s") : cells[1]?.querySelector("small .s")) ?? null;
      const versions = [...row.querySelectorAll(".mono")].filter((e) => e.textContent?.startsWith("v1."));
      expect(versions.length).toBe(2);
      if (s === "connected") {
        expect(health?.classList.contains("ok")).toBe(true);
        expectCurrent(health);
        versions.forEach(expectCurrent);
      } else {
        expectLastKnown(health);
        expect(health?.classList.contains("off")).toBe(true);
        // Said in words a reader sees, not only in a title.
        expect(health?.querySelector(".lk")?.textContent).toBe("last updated 4m ago");
        for (const v of versions) {
          expect(v.classList.contains("dim")).toBe(true);
          expect(v.getAttribute("title")).toContain("last updated 4m ago");
        }
        expect(row.textContent).toContain((({ stale: "Agent not responding", disconnected: "Agent disconnected" }) as Record<string, string>)[s] ?? s);
      }
    }
    // A quick filter finds clusters whose agent is stale or disconnected.
    expect(screen.getByRole("link", { name: "Agent not connected" })).toBeTruthy();
  });

  it.each(states)("a cluster's frame and summary, %s", async (s) => {
    show(`/clusters/cl-${s}`);
    const h1 = await screen.findByRole("heading", { level: 1, name: names[s] });
    const head = h1.parentElement as HTMLElement;
    // Connected, the header's state is the health beside the agent's state;
    // otherwise it is the agent's, as in the clusters list, beside the last known health.
    const agentWord = ({ connected: "Agent connected", stale: "Agent not responding", disconnected: "Agent disconnected" } as Record<State, string>)[s];
    await waitFor(() => expect(within(head).getByText(agentWord)).toBeTruthy());
    const health = s === "connected" ? head.querySelector(".s") : head.querySelector(".sub .s");
    expect(health?.textContent).toContain("Healthy");
    const conds = await screen.findByRole("table", { name: "Health conditions" });
    const held = await waitFor(() => {
      const x = within(conds).getByText("Holds").closest(".s");
      expect(x).toBeTruthy();
      return x;
    });
    const etcd = within(screen.getByRole("table", { name: "etcd members" })).getByText("Healthy").closest(".s");
    const comps = screen.getByRole("table", { name: "Components" });
    const coredns = within(comps).getByText("coredns").closest("tr") as HTMLElement;
    const component = within(coredns).getByText("Healthy").closest(".s");
    if (s === "connected") {
      expect(component?.classList.contains("ok")).toBe(true);
      expect(within(coredns).getByText("v1.12.4").closest("[data-last-known]")).toBeNull();
    } else {
      expectLastKnown(component);
      expect(within(coredns).getByText("v1.12.4").closest("[data-last-known]")).toBeTruthy();
    }
    if (s === "connected") {
      expect(health?.classList.contains("ok")).toBe(true);
      expect(head.textContent).not.toContain("last known");
      for (const x of [health, held, etcd]) {
        expectCurrent(x);
      }
      expect(document.body.textContent).not.toContain("last known");
    } else {
      // The state line says it in full; the tables in a title and to a screen reader.
      expect(within(head).getByText("last updated 4m ago")).toBeTruthy();
      for (const x of [health, held, etcd]) {
        expectLastKnown(x);
      }
      expect(document.querySelectorAll(".facts [data-last-known]").length).toBe(3);
    }
  });

  it.each(states)("a cluster's machines, %s", async (s) => {
    show(`/clusters/cl-${s}/machines`);
    const row = await rowWith(`Machines of ${names[s]}`, `${names[s]}-cp-1`);
    const ready = within(row).getByText("Ready").closest(".s");
    if (s === "connected") {
      expect(ready?.classList.contains("ok")).toBe(true);
      expectCurrent(ready);
    } else {
      expectLastKnown(ready);
    }
  });

  it("the fleet's machines, by the state of each machine's cluster", async () => {
    show("/machines");
    for (const s of states) {
      const row = await rowWith("Machines", `${names[s]}-cp-1`);
      // The state of the cluster comes with the first page of clusters.
      const ready = await waitFor(() => {
        const r = within(row).getByText("Ready").closest(".s");
        if (s === "connected") {
          expect(r?.classList.contains("ok")).toBe(true);
        }
        return r;
      });
      if (s === "connected") {
        expectCurrent(ready);
      } else {
        expectLastKnown(ready);
      }
    }
  });

  it.each(states)("a machine, %s", async (s) => {
    show(`/machines/mc-${s}`);
    const h1 = await screen.findByRole("heading", { level: 1, name: `${names[s]}-cp-1` });
    const head = h1.parentElement as HTMLElement;
    await waitFor(() => expect(within(head).getByText(names[s])).toBeTruthy());
    const ready = head.querySelector(".s");
    if (s === "connected") {
      expect(ready?.classList.contains("ok")).toBe(true);
      expectCurrent(ready);
    } else {
      expectLastKnown(ready);
    }
  });
});
