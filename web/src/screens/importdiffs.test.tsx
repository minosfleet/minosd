// An import against an intent of the whole form: the page compares the
// read with the current version, a row per difference with the hub's and
// the cluster's values; "Cluster → text" is taken into the resolution, the
// change is shown before the save, and the save sends what was chosen. A
// machine not in the configuration is imported with ?add, its own layer
// shown before the save. "Import the whole cluster again" goes to the
// proposal.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
const intent = { clusterId: "cl-a", version: 7, form: "whole", machineIds: ["mc-1", "mc-2"], patches: "version: v1alpha1\n", savedAt: now, savedBy: { kind: "user", id: "us-1" }, digest: "d", etag: "7" };

const differences = {
  importId: "ci-1", intentVersion: 7, readAt: now, leftOut: 0,
  differences: [
    { document: "TimeSyncConfig", path: "ntp.servers", state: "differs", machines: [{ machineId: "mc-2", since: "2026-12-14T09:40:00Z" }], hub: "- ntp1.example.net\n", cluster: "- ntp1.example.net\n- 10.0.0.1\n" },
    { document: "KubeletConfig", path: "extraArgs.max-pods", state: "differs", machines: [{ machineId: "mc-1" }, { machineId: "mc-2" }], hub: "\"110\"\n", cluster: "\"250\"\n" },
  ],
  notCovered: ["mc-3"],
  notRead: [],
  notCompared: [],
};
const plan = { intentVersion: 7, parts: [{ text: "version: v1alpha1\nkubelet: {}\n" }] };
const addPlan = { intentVersion: 7, parts: [{ machineId: "mc-3", text: "apiVersion: v1alpha1\nkind: TimeSyncConfig\n" }] };

/** The cluster's intent. */
let declared: object = intent;
/** What the read of the differences answers: a test changes it as the agents compare. */
let compared: object = differences;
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
        if (path.endsWith("/resolution-plan")) return json(200, body?.addMachines ? addPlan : plan);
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
      if (path === `${api}/clusters/cl-a/config-imports/ci-1/differences`) return json(200, compared);
      if (path === `${api}/clusters/cl-a/config-imports/ci-1/proposal`) {
        return json(200, { importId: "ci-1", clusterId: "cl-a", readAt: now, replacesVersion: 7, parts: [{ patches: "version: v1alpha1\n", paths: 1, machines: 3 }], refusedParts: [], kept: [], machineIds: ["mc-1", "mc-2", "mc-3"], check: { unchanged: 2, changing: [{ machineId: "mc-3", paths: 2 }], notChecked: [] } });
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

afterEach(() => {
  vi.unstubAllGlobals();
  sent = [];
  compared = differences;
  declared = intent;
  importStatus = 200;
});

describe("an import against the whole form", () => {
  it("lists the differences, takes the chosen ones, shows the change, then saves it", async () => {
    hub();
    show();
    expect(await screen.findByRole("heading", { name: "Compare with the cluster" }, { timeout: 3000 })).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }));
    const table = await screen.findByRole("table", { name: "Differences" }, { timeout: 6000 });
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(2);
    // One machine by name; every covered machine as "all 2"; both values shown.
    expect(rows[0]?.textContent).toContain("w-1");
    expect(rows[0]?.textContent).toContain("10.0.0.1");
    expect(rows[1]?.textContent).toContain("all 2");
    // Keeping the hub's value everywhere has nothing to save.
    expect((screen.getByRole("button", { name: "Show the change" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(screen.getByRole("radiogroup", { name: "Keep for KubeletConfig extraArgs.max-pods" })).getByLabelText("Cluster → text"));
    fireEvent.click(screen.getByRole("button", { name: "Show the change" }));
    const save = await screen.findByRole("button", { name: "Save as version 8" });
    expect(sent[1]).toMatchObject({ path: `${api}/clusters/cl-a/config-imports/ci-1/resolution-plan`, body: { intentVersion: 7, take: [{ document: "KubeletConfig", path: "extraArgs.max-pods", machineIds: ["mc-1", "mc-2"] }] } });
    expect(screen.getByRole("group", { name: "Common" }).textContent).toContain("kubelet: {}");
    fireEvent.click(save);
    expect(await screen.findByText("the intent")).toBeTruthy();
    expect(sent[2]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/config-imports/ci-1/resolution`, body: sent[1]?.body });
    expect(sent[2]?.key).toBeTruthy();
  });

  it("changing a choice after the change was shown asks to show it again", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    await screen.findByRole("table", { name: "Differences" }, { timeout: 6000 });
    fireEvent.click(within(screen.getByRole("radiogroup", { name: "Keep for KubeletConfig extraArgs.max-pods" })).getByLabelText("Cluster → text"));
    fireEvent.click(screen.getByRole("button", { name: "Show the change" }));
    await screen.findByRole("button", { name: "Save as version 8" });
    fireEvent.click(within(screen.getByRole("radiogroup", { name: "Keep for TimeSyncConfig ntp.servers" })).getByLabelText("Cluster → text"));
    expect(screen.queryByRole("button", { name: "Save as version 8" })).toBeNull();
    expect(screen.getByRole("button", { name: "Show the change" })).toBeTruthy();
  });

  it("keeps a choice with its path when a machine compared meanwhile puts its difference first", async () => {
    // cp-1 is waited for: its difference comes later, and the hub lists it first.
    const [time, pods] = differences.differences;
    compared = { ...differences, differences: [time], notCompared: ["mc-1"] };
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    const chosen = { name: "Keep for TimeSyncConfig ntp.servers" };
    fireEvent.click(within(await screen.findByRole("radiogroup", chosen, { timeout: 6000 })).getByLabelText("Cluster → text"));
    compared = { ...differences, differences: [{ ...pods, machines: [{ machineId: "mc-1" }] }, time] };
    await changed();
    const other = await screen.findByRole("radiogroup", { name: "Keep for KubeletConfig extraArgs.max-pods" });
    expect((within(other).getByLabelText("Hub") as HTMLInputElement).checked).toBe(true);
    expect((within(screen.getByRole("radiogroup", chosen)).getByLabelText("Cluster → text") as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Show the change" }));
    await screen.findByRole("button", { name: "Save as version 8" });
    expect(sent.at(-1)?.body).toEqual({ intentVersion: 7, take: [{ document: "TimeSyncConfig", path: "ntp.servers", machineIds: ["mc-2"] }] });
  }, 15_000);

  it("a choice whose difference is of other machines by now is asked again, and is not counted as taken", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    const chosen = { name: "Keep for TimeSyncConfig ntp.servers" };
    fireEvent.click(within(await screen.findByRole("radiogroup", chosen, { timeout: 6000 })).getByLabelText("Cluster → text"));
    expect(screen.getByText("1 taken")).toBeTruthy();
    const [time, pods] = differences.differences;
    compared = { ...differences, differences: [{ ...time, machines: [{ machineId: "mc-1" }, { machineId: "mc-2" }] }, pods] };
    await changed();
    await waitFor(() => expect(screen.getByText("0 taken")).toBeTruthy());
    expect((within(screen.getByRole("radiogroup", chosen)).getByLabelText("Hub") as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("button", { name: "Show the change" }) as HTMLButtonElement).disabled).toBe(true);
  }, 15_000);

  it("keeps the choices when a later read of the import fails, and says so", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    const chosen = { name: "Keep for TimeSyncConfig ntp.servers" };
    fireEvent.click(within(await screen.findByRole("radiogroup", chosen, { timeout: 6000 })).getByLabelText("Cluster → text"));
    importStatus = 503;
    await changed();
    expect(await screen.findByText(/^The hub did not answer the last read .*: what is shown may be out of date\.$/)).toBeTruthy();
    expect((within(screen.getByRole("radiogroup", chosen)).getByLabelText("Cluster → text") as HTMLInputElement).checked).toBe(true);
    importStatus = 200;
    await changed();
    await waitFor(() => expect(screen.queryByText(/did not answer the last read/)).toBeNull());
    expect((within(screen.getByRole("radiogroup", chosen)).getByLabelText("Cluster → text") as HTMLInputElement).checked).toBe(true);
    // An import the hub no longer has cannot be saved from: its values are gone, and nothing is offered.
    importStatus = 404;
    await changed();
    expect(await screen.findByText("The import cannot be read")).toBeTruthy();
    expect(screen.queryByRole("radiogroup", chosen)).toBeNull();
  }, 20_000);

  it("imports a machine not in the configuration with its own layer", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    fireEvent.click(await screen.findByRole("button", { name: "Import w-3…" }, { timeout: 6000 }));
    const save = await screen.findByRole("button", { name: "Save as version 8" });
    expect(screen.getByRole("group", { name: "A new layer · w-3" }).textContent).toContain("TimeSyncConfig");
    expect(sent.find((x) => x.path.endsWith("/resolution-plan"))?.body).toEqual({ intentVersion: 7, addMachines: ["mc-3"] });
    fireEvent.click(save);
    expect(await screen.findByText("the intent")).toBeTruthy();
    expect(sent.at(-1)).toMatchObject({ path: `${api}/clusters/cl-a/config-imports/ci-1/resolution`, body: { intentVersion: 7, addMachines: ["mc-3"] } });
  });

  it("takes a machine that joined later into settings, without asking for the differences", async () => {
    declared = { ...intent, form: "settings", contract: "1.14" };
    hub();
    show("/clusters/cl-a/intent/config-import?add=mc-3");
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }));
    const save = await screen.findByRole("button", { name: "Save as version 8" }, { timeout: 6000 });
    expect(screen.getByText(/What w-3 holds stays as it is: .*Talos's defaults/)).toBeTruthy();
    expect(sent[1]).toMatchObject({ path: `${api}/clusters/cl-a/config-imports/ci-1/resolution-plan`, body: { intentVersion: 7, addMachines: ["mc-3"] } });
    expect(vi.mocked(fetch).mock.calls.some(([u]) => String(u).includes("/differences"))).toBe(false);
    fireEvent.click(save);
    expect(await screen.findByText("the intent")).toBeTruthy();
    expect(sent[2]).toMatchObject({ path: `${api}/clusters/cl-a/config-imports/ci-1/resolution`, body: sent[1]?.body });
  });

  it("takes every machine the settings do not cover in one version", async () => {
    declared = { ...intent, form: "settings", contract: "1.14", machineIds: ["mc-2"] };
    hub();
    show("/clusters/cl-a/intent/config-import?add=all");
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }));
    await screen.findByRole("button", { name: "Save as version 8" }, { timeout: 6000 });
    expect(screen.getByText(/^What the machines hold stays as it is/)).toBeTruthy();
    expect(sent[1]?.body).toEqual({ intentVersion: 7, addMachines: ["mc-1", "mc-3"] });
  });

  it("opens on the proposal, with no comparison first, when the configuration page asked to convert", async () => {
    hub();
    show("/clusters/cl-a/intent/config-import?convert=1");
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    expect(await screen.findByRole("button", { name: "Next: check and save" }, { timeout: 6000 })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Import the whole cluster again…" })).toBeNull();
  });

  it("goes to the proposal on Import the whole cluster again", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    fireEvent.click(await screen.findByRole("button", { name: "Import the whole cluster again…" }, { timeout: 6000 }));
    fireEvent.click(await screen.findByRole("button", { name: "Next: check and save" }));
    expect(await screen.findByText("Saving replaces version 7: its text and every part.")).toBeTruthy();
    // A machine the proposal would change is named, and the save stays allowed.
    expect(screen.getByText("1 machine would change")).toBeTruthy();
    expect(screen.getByText(/: 2 paths$/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save the configuration" }) as HTMLButtonElement).disabled).toBe(false);
  });
});
