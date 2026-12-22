// One cluster can need attention twice for its intent: a node that cannot
// take it and a machine that is not in it. Both alerts are shown, and both
// leave the page when the hub no longer reports them.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterSummary from "./ClusterSummary";
import Overview from "./Overview";

const api = "/api/v1alpha1";
const now = new Date().toISOString();

function cluster(id: string, seen: object) {
  return {
    id, name: `name-${id}`, labels: {}, etag: "1", createdAt: now, updatedAt: now,
    attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
    observed: { observedAt: now, talosVersions: ["v1.14.7"], kubernetesVersion: "v1.37.1", health: "healthy", machines: { total: 2, controlPlane: 1, worker: 1, ready: 2 }, ...seen },
  };
}

const intent = { version: 4, matches: 0, differs: 0, absent: 0, invalid: 1, notCompared: 0, notImported: 1 };
const twice = cluster("cl-a", { intent });
const worse = cluster("cl-a", { intent, health: "unhealthy" });
const well = cluster("cl-a", {});
const other = cluster("cl-b", { health: "degraded" });

let current: object = twice;
const client = () => new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });

function show(path: string, c: QueryClient) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const p = new URL(String(url), location.origin).pathname.slice(api.length);
      const body: Record<string, unknown> = {
        "/clusters": { items: [current, other] },
        "/clusters/cl-a": current,
        "/clusters/cl-a/health": { clusterId: "cl-a", status: "healthy", conditions: [], etcdMembers: [] },
        "/clusters/cl-a/components": { clusterId: "cl-a", talosNotRead: [], components: [] },
      };
      return new Response(JSON.stringify(body[p] ?? { items: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  render(
    <QueryClientProvider client={c}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/" element={<Overview />} />
          <Route path="/clusters/:id" element={<ClusterSummary />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe("two alerts of one cluster about its intent", () => {
  it.each([
    ["the cluster's page", "/clusters/cl-a"],
    ["the fleet's overview", "/"],
  ])("are both on %s, and leave it once the cluster is well again", async (_, path) => {
    const c = client();
    const reads = async (next: object) => {
      current = next;
      await act(async () => void (await c.invalidateQueries()));
    };
    current = twice;
    show(path, c);
    expect(await screen.findByText("Configuration invalid")).toBeTruthy();
    expect(screen.getByText("Not in the configuration")).toBeTruthy();
    // A third alert before them moves both.
    await reads(worse);
    await screen.findByText("Cluster unhealthy");
    await reads(well);
    await waitFor(() => expect(screen.queryByText("Cluster unhealthy")).toBeNull());
    expect(screen.queryAllByText("Configuration invalid")).toEqual([]);
    expect(screen.queryAllByText("Not in the configuration")).toEqual([]);
  });
});
