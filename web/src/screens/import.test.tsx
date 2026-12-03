// Import from the cluster: the proposal's parts as ready text, the base and
// the role layers ticked and one machine's patch not; Save creates the
// intent with the ticked base, then each ticked layer, in order; a cluster
// with an intent says why there is no proposal; a viewer is not offered one.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterIntent from "./ClusterIntent";
import ClusterIntentImport from "./ClusterIntentImport";

const api = "/api/v1alpha1";
const now = "2026-12-04T10:00:00Z";

const cluster = {
  id: "cl-a", name: "alpha", labels: {}, etag: "1", createdAt: now, updatedAt: now,
  attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 2, controlPlane: 1, worker: 1, ready: 2 } },
};
const machines = [
  { id: "mc-1", clusterId: "cl-a", hostname: "alpha-cp-1", addresses: [], role: "controlplane", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } },
  { id: "mc-2", clusterId: "cl-a", hostname: "alpha-w-1", addresses: [], role: "worker", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } },
];
const base = "machine:\n  features:\n    hostDNS:\n      enabled: true\n";
const cpLayer = { kind: "role", role: "controlplane" };
const own = { kind: "machine", machineId: "mc-2" };
const proposal = {
  clusterId: "cl-a", observedAt: now, machines: 2, controlPlanes: 1, workers: 1,
  parts: [
    { patches: base, paths: 1, machines: 2 },
    { target: cpLayer, patches: "machine:\n  nodeLabels:\n    zone: a\n", paths: 1, machines: 1 },
    { target: own, patches: "machine:\n  nodeLabels:\n    disk: nvme\n", paths: 1, machines: 1 },
  ],
  refusedParts: [],
  leftOut: [{ document: "v1alpha1", path: "machine.kubelet.image", reason: "image", machines: 2 }],
};
const admin = { kind: "user", userId: "us-1", grants: [{ role: "admin", scope: "fleet", clusterIds: [] }], expiresAt: now };
const viewer = { kind: "user", userId: "us-2", grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }], expiresAt: now };

interface Sent {
  method: string;
  path: string;
  body: unknown;
  key: string | null;
}
let sent: Sent[] = [];
let me: object = admin;
let importAnswer = () => json(200, proposal);

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const path = new URL(String(url), location.origin).pathname;
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        sent.push({ method, path, body: JSON.parse(String(init?.body)), key: new Headers(init?.headers).get("Idempotency-Key") });
        return path.endsWith("/layers") ? json(201, { id: `ly-${sent.length}` }) : json(201, { id: "in-1" });
      }
      if (path === `${api}/clusters/cl-a`) return json(200, cluster);
      if (path === `${api}/me`) return json(200, me);
      if (path === `${api}/machines`) return json(200, { items: machines });
      if (path === `${api}/clusters/cl-a/intent/import-proposal`) return importAnswer();
      if (path === `${api}/clusters/cl-a/intent`) return json(404, { title: "Not Found", status: 404, detail: "the cluster has no intent" });
      return json(200, { items: [] });
    }),
  );
}

function show(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/clusters/:id/intent" element={<ClusterIntent />} />
          <Route path="/clusters/:id/intent/import" element={<ClusterIntentImport />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  sent = [];
  me = admin;
  importAnswer = () => json(200, proposal);
});

describe("import from the cluster", () => {
  it("ticks the base and the role layers, not one machine's patch, and saves them in order", async () => {
    hub();
    show("/clusters/cl-a/intent/import");
    const own = await screen.findByRole("checkbox", { name: /One machine: alpha-w-1/ }, { timeout: 3000 });
    const baseBox = screen.getByRole("checkbox", { name: /Base/ });
    const role = screen.getByRole("checkbox", { name: /Role: control planes/ });
    expect([baseBox, role, own].map((b) => (b as HTMLInputElement).checked)).toEqual([true, true, false]);
    expect(screen.getByText(/machine\.kubelet\.image/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save as versions 1–2" }));
    await waitFor(() => expect(sent.length).toBe(2));
    expect(sent[0]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/intent`, body: { patches: base } });
    expect(sent[1]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/intent/layers`, body: { target: cpLayer } });
    expect(sent.every((s) => s.key)).toBe(true);
  });

  it("saves one machine's patch when it is ticked, and nothing unticked", async () => {
    hub();
    show("/clusters/cl-a/intent/import");
    fireEvent.click(await screen.findByRole("checkbox", { name: /Base/ }, { timeout: 3000 }));
    fireEvent.click(screen.getByRole("checkbox", { name: /Role: control planes/ }));
    fireEvent.click(screen.getByRole("checkbox", { name: /One machine/ }));
    fireEvent.click(screen.getByRole("button", { name: "Save as version 1" }));
    await waitFor(() => expect(sent.length).toBe(1));
    expect(sent[0]).toMatchObject({ path: `${api}/clusters/cl-a/intent/layers`, body: { target: own } });
  });

  it("says why there is no proposal for a cluster with an intent", async () => {
    importAnswer = () => json(409, { title: "Conflict", status: 409, detail: "the cluster has an intent; the import makes the first version only" });
    hub();
    show("/clusters/cl-a/intent/import");
    expect(await screen.findByText(/the import makes the first version only/, {}, { timeout: 3000 })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Save/ })).toBeNull();
  });

  it("is offered on an empty intent tab to operators, not to viewers", async () => {
    hub();
    const first = show("/clusters/cl-a/intent");
    expect(await screen.findByRole("link", { name: "Import from the cluster" }, { timeout: 3000 })).toBeTruthy();
    first.unmount();
    me = viewer;
    show("/clusters/cl-a/intent");
    await screen.findByRole("link", { name: /Declare patches/ }, { timeout: 3000 });
    expect(screen.queryByRole("link", { name: "Import from the cluster" })).toBeNull();
  });

  it("asks a viewer nothing of the hub", async () => {
    me = viewer;
    hub();
    show("/clusters/cl-a/intent/import");
    expect(await screen.findByText("Only operators import", {}, { timeout: 3000 })).toBeTruthy();
    expect((fetch as unknown as { mock: { calls: unknown[][] } }).mock.calls.some((c) => String(c[0]).includes("import-proposal"))).toBe(false);
  });
});
