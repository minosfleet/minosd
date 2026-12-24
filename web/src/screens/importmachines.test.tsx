// ?add on the import's page: one machine not in the configuration, or every
// one, is taken into its current version with a layer of its own, shown
// before the save. Over a configuration of an old form the same page
// proposes settings in its place.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterConfigImport from "./ClusterConfigImport";

const api = "/api/v1alpha1";
const now = "2026-12-14T10:00:00Z";

const cluster = {
  id: "cl-a", name: "alpha", labels: {}, etag: "1", createdAt: now, updatedAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now, configImport: "allowed" },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 } },
};
const machine = (id: string, hostname: string, role: string) => ({ id, clusterId: "cl-a", hostname, addresses: [], role, stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } });
const machines = [machine("mc-1", "cp-1", "controlplane"), machine("mc-2", "w-1", "worker"), machine("mc-3", "w-3", "worker")];
const admin = { kind: "user", userId: "us-1", grants: [{ role: "admin", scope: "fleet", clusterIds: [] }], expiresAt: now };
const intent = { clusterId: "cl-a", version: 7, contract: "1.14", machineIds: ["mc-1", "mc-2"], patches: "version: v1alpha1\n", savedAt: now, savedBy: { kind: "user", id: "us-1" }, digest: "d", etag: "7" };

const addPlan = { intentVersion: 7, parts: [{ machineId: "mc-3", text: "apiVersion: v1alpha1\nkind: TimeSyncConfig\n" }] };

/** The cluster's intent. */
let declared: object = intent;
/** The status the read of the import answers with; 200: the import, ready. */
let importStatus = 200;
let client: QueryClient;
/** The live stream says the cluster changed: everything read of it is read again. */
const changed = () => act(async () => void (await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${api}/clusters`) })));

let sent: { method: string; path: string; body: unknown; key: string | null }[] = [];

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
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        sent.push({ method, path, body, key: new Headers(init?.headers).get("Idempotency-Key") });
        if (path.endsWith("/resolution-plan")) return json(200, addPlan);
        if (path.endsWith("/resolution")) return json(201, { ...intent, version: 8 });
        return json(201, { id: "ci-1", clusterId: "cl-a", state: "pending", createdAt: now, requestedBy: { kind: "user", id: "us-1" }, machines: [] });
      }
      if (path === `${api}/clusters/cl-a`) return json(200, cluster);
      if (path === `${api}/me`) return json(200, admin);
      if (path === `${api}/machines`) return json(200, { items: machines });
      if (path === `${api}/clusters/cl-a/intent/paths`) return json(200, { items: [{ position: 1, document: "v1alpha1", path: "version", matches: 2, differs: 0, absent: 0, invalid: 0, notCompared: 0 }] });
      if (path === `${api}/clusters/cl-a/intent`) return json(200, declared);
      if (path === `${api}/clusters/cl-a/config-imports/ci-1`) {
        if (importStatus !== 200) return json(importStatus, { title: "Service Unavailable", status: importStatus });
        return json(200, { id: "ci-1", clusterId: "cl-a", state: "ready", createdAt: now, readAt: now, requestedBy: { kind: "user", id: "us-1" }, machines: machines.map((m) => ({ machineId: m.id, read: true })) });
      }
      if (path === `${api}/clusters/cl-a/config-imports/ci-1/proposal`) {
        return json(200, { importId: "ci-1", clusterId: "cl-a", readAt: now, replacesVersion: 7, contract: "1.14", settings: { state: "ready" }, parts: [{ patches: "version: v1alpha1\n", paths: 1, machines: 3 }], refusedParts: [], kept: [], machineIds: ["mc-1", "mc-2", "mc-3"], check: { unchanged: 2, changing: [{ machineId: "mc-3", paths: 2 }], notChecked: [] } });
      }
      return json(200, { items: [] });
    }),
  );
}

function show(at = "/clusters/cl-a/intent/config-import") {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Routes>
          <Route path="/clusters/:id/intent/config-import" element={<ClusterConfigImport />} />
          <Route path="/clusters/:id/intent" element={<p>the intent</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** Presses the button once the configuration, which says whom to read, is known. */
async function readMachines() {
  const read = await screen.findByRole("button", { name: "Read machines" });
  await waitFor(() => expect((read as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(read);
}

afterEach(() => {
  vi.unstubAllGlobals();
  sent = [];
  declared = intent;
  importStatus = 200;
});

describe("machines not in the configuration", () => {
  it("takes a machine that joined later into the configuration", async () => {
    hub();
    show("/clusters/cl-a/intent/config-import?add=mc-3");
    await readMachines();
    const save = await screen.findByRole("button", { name: "Save as version 8" }, { timeout: 6000 });
    expect(screen.getByText(/Talos defaults are saved in a patch for w-3/)).toBeTruthy();
    expect(screen.getByRole("group", { name: "New patch · w-3" }).textContent).toContain("TimeSyncConfig");
    // The machine that joined is read, and a control plane for Talos's defaults; not the rest.
    expect(sent[0]).toMatchObject({ path: `${api}/clusters/cl-a/config-imports`, body: { machineIds: ["mc-3", "mc-1"] } });
    expect(sent[1]).toMatchObject({ path: `${api}/clusters/cl-a/config-imports/ci-1/resolution-plan`, body: { intentVersion: 7, addMachines: ["mc-3"] } });
    fireEvent.click(save);
    expect(await screen.findByText("the intent")).toBeTruthy();
    expect(sent[2]).toMatchObject({ path: `${api}/clusters/cl-a/config-imports/ci-1/resolution`, body: sent[1]?.body });
  });

  it("takes every machine the settings do not cover in one version", async () => {
    declared = { ...intent, machineIds: ["mc-2"] };
    hub();
    show("/clusters/cl-a/intent/config-import?add=all");
    await readMachines();
    await screen.findByRole("button", { name: "Save as version 8" }, { timeout: 6000 });
    expect(screen.getByText(/saved in a patch for each machine/)).toBeTruthy();
    expect(sent[0]?.body).toEqual({ machineIds: ["mc-1", "mc-3"] });
    expect(sent[1]?.body).toEqual({ intentVersion: 7, addMachines: ["mc-1", "mc-3"] });
  });
});

describe("the whole cluster", () => {
  it("replaces a configuration of an old form with the proposal, the machine that would change named", async () => {
    declared = { ...intent, contract: undefined, machineIds: undefined, oldForm: true };
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read machines" }, { timeout: 3000 }));
    fireEvent.click(await screen.findByRole("button", { name: "Next" }, { timeout: 6000 }));
    expect(await screen.findByText("Replaces version 7, including all its patches.")).toBeTruthy();
    // A machine the proposal would change is named, and the save stays allowed.
    expect(screen.getByText("Applying would change 1 machine")).toBeTruthy();
    expect(screen.getByText(/: 2 fields$/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save as version 8" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("keeps the proposal when a later read of the import fails, and says so; one the hub dropped is not saved from", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read machines" }, { timeout: 3000 }));
    const next = { name: "Next" };
    await screen.findByRole("button", next, { timeout: 6000 });
    importStatus = 503;
    await changed();
    expect(await screen.findByText("Couldn't refresh. Data may be out of date.")).toBeTruthy();
    expect(screen.getByRole("button", next)).toBeTruthy();
    importStatus = 404;
    await changed();
    expect(await screen.findByText("Couldn't load the import")).toBeTruthy();
    expect(screen.queryByRole("button", next)).toBeNull();
  }, 20_000);
});
