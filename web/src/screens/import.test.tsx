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
  layersNotProposed: 0,
  leftOut: [{ document: "v1alpha1", path: "machine.kubelet.image", reason: "image", machines: 2 }],
  unreadDocuments: [{ kind: "RegistryMirrorConfig", machines: 2 }],
  documentsRead: 2,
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
/** The newest kept version of the cluster's intent: 0 for none. */
let newest = 0;
/** Answers a save: the base and each layer created, unless a test says otherwise. */
let saveAnswer = (path: string): Response => (path.endsWith("/layers") ? json(201, { id: `ly-${sent.length}` }) : json(201, { id: "in-1" }));
/** Whether the cluster has an intent: the proposal then answers 409, as the hub does. */
let declared = false;
/** The read of the versions fails (500), 60 ms late, while set. */
let versionsFail = false;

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
        const res = saveAnswer(path);
        if (res.status === 201) {
          declared = true;
        }
        return res;
      }
      if (path === `${api}/clusters/cl-a`) return json(200, cluster);
      if (path === `${api}/me`) return json(200, me);
      if (path === `${api}/machines`) return json(200, { items: machines });
      if (path === `${api}/clusters/cl-a/intent/import-proposal`) {
        return declared ? json(409, { title: "Conflict", status: 409, detail: "the cluster has an intent; the import makes the first version only", conflict: "hasIntent" }) : importAnswer();
      }
      if (path === `${api}/clusters/cl-a/intent/versions`) {
        if (versionsFail) {
          await new Promise((r) => setTimeout(r, 60));
          return json(500, { title: "Internal Server Error", status: 500 });
        }
        return json(200, { items: newest ? [{ version: newest }] : [] });
      }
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
          <Route path="/clusters/:id/intent/requests" element={<p>requests</p>} />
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
  newest = 0;
  saveAnswer = (path) => (path.endsWith("/layers") ? json(201, { id: `ly-${sent.length}` }) : json(201, { id: "in-1" }));
  declared = false;
  versionsFail = false;
});

describe("import from the cluster", () => {
  it("ticks the base and the role layers, not one machine's patch, and saves them in order", async () => {
    hub();
    show("/clusters/cl-a/intent/import");
    const own = await screen.findByRole("checkbox", { name: /One machine: alpha-w-1/ }, { timeout: 3000 });
    const baseBox = screen.getByRole("checkbox", { name: /Common/ });
    const role = screen.getByRole("checkbox", { name: /Role: control planes/ });
    expect([baseBox, role, own].map((b) => (b as HTMLInputElement).checked)).toEqual([true, true, false]);
    expect(screen.getByText(/machine\.kubelet\.image/)).toBeTruthy();
    // A document the import does not read is named by its kind, with its machines.
    expect(screen.getByText("RegistryMirrorConfig").closest("li")?.textContent).toBe("RegistryMirrorConfig on 2 machines: a document import does not read");
    fireEvent.click(screen.getByRole("button", { name: "Save as versions 1–2" }));
    await waitFor(() => expect(sent.length).toBe(2));
    expect(sent[0]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/intent`, body: { patches: base } });
    expect(sent[1]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/intent/layers`, body: { target: cpLayer } });
    expect(sent.every((s) => s.key)).toBe(true);
  });

  it("saves one machine's patch when it is ticked, and nothing unticked", async () => {
    hub();
    show("/clusters/cl-a/intent/import");
    fireEvent.click(await screen.findByRole("checkbox", { name: /Common/ }, { timeout: 3000 }));
    fireEvent.click(screen.getByRole("checkbox", { name: /Role: control planes/ }));
    fireEvent.click(screen.getByRole("checkbox", { name: /One machine/ }));
    fireEvent.click(screen.getByRole("button", { name: "Save as version 1" }));
    await waitFor(() => expect(sent.length).toBe(1));
    expect(sent[0]).toMatchObject({ path: `${api}/clusters/cl-a/intent/layers`, body: { target: own } });
  });

  it("keeps the proposal and what was saved after a save that fails part way, and a retry sends the same requests", async () => {
    let refuse = true;
    saveAnswer = (path) => {
      if (path.endsWith("/layers") && refuse) {
        return json(422, { title: "Unprocessable Entity", status: 422, detail: "the layer was refused" });
      }
      return path.endsWith("/layers") ? json(201, { id: "ly-1" }) : json(201, { id: "in-1" });
    };
    hub();
    show("/clusters/cl-a/intent/import");
    fireEvent.click(await screen.findByRole("button", { name: "Save as versions 1–2" }, { timeout: 3000 }));
    expect((await screen.findByRole("alert", {}, { timeout: 3000 })).textContent).toContain("1 of 2 saved");
    // The intent's reads were read again (the proposal now answers 409): the page stays as it was.
    await new Promise((r) => setTimeout(r, 100));
    expect(screen.getByRole("alert").textContent).toContain("1 of 2 saved");
    expect(screen.getByRole("checkbox", { name: /Role: control planes/ })).toBeTruthy();
    const first = sent.map((s) => s.key);
    refuse = false;
    fireEvent.click(screen.getByRole("button", { name: "Save as versions 1–2" }));
    await waitFor(() => expect(sent.length).toBe(4));
    expect(sent.slice(2).map((s) => s.key)).toEqual(first);
    expect(await screen.findByText("No configuration yet", {}, { timeout: 3000 })).toBeTruthy();
  });

  it("keeps the message, the ticks and the keys of a part-way save when the versions could not be read", async () => {
    versionsFail = true;
    let refuse = true;
    saveAnswer = (path) => (path.endsWith("/layers") && refuse ? json(503, { title: "Service Unavailable", status: 503, detail: "the store is busy" }) : json(201, { id: "x" }));
    hub();
    show("/clusters/cl-a/intent/import");
    // The versions are unknown: the button names no version.
    fireEvent.click(await screen.findByRole("button", { name: "Save 2 parts" }, { timeout: 3000 }));
    expect((await screen.findByRole("alert", {}, { timeout: 3000 })).textContent).toContain("1 of 2 saved; Role: control planes: the store is busy. Save again to go on.");
    // The failing read of the versions is read again after the save, late: the page stays.
    await new Promise((r) => setTimeout(r, 300));
    expect(screen.queryByRole("alert")?.textContent ?? "no alert").toContain("1 of 2 saved");
    expect((screen.getByRole("checkbox", { name: /One machine/ }) as HTMLInputElement).checked).toBe(false);
    const first = sent.map((s) => s.key);
    refuse = false;
    fireEvent.click(screen.getByRole("button", { name: "Save 2 parts" }));
    await waitFor(() => expect(sent.length).toBe(4));
    expect(sent.slice(2).map((s) => s.key)).toEqual(first);
  });

  it("says what the hub refused, and offers no retry for it", async () => {
    saveAnswer = (path) =>
      path.endsWith("/layers")
        ? json(422, { title: "Unprocessable Entity", status: 422, detail: "the intent's text was refused", refused: [{ line: 3, path: "machine.nodeLabels.zone", reason: "keyMaterial" }] })
        : json(201, { id: "in-1" });
    hub();
    show("/clusters/cl-a/intent/import");
    fireEvent.click(await screen.findByRole("button", { name: "Save as versions 1–2" }, { timeout: 3000 }));
    const alert = (await screen.findByRole("alert", {}, { timeout: 3000 })).textContent ?? "";
    expect(alert).toContain("Role: control planes: the intent's text was refused (machine.nodeLabels.zone)");
    expect(alert).not.toContain("Save again");
  });

  it("after a whole save, the page opened again reads the proposal afresh and offers no save", async () => {
    hub();
    show("/clusters/cl-a/intent/import");
    fireEvent.click(await screen.findByRole("button", { name: "Save as versions 1–2" }, { timeout: 3000 }));
    await waitFor(() => expect(sent.length).toBe(2));
    fireEvent.click(await screen.findByRole("link", { name: "Import from the cluster" }, { timeout: 3000 }));
    expect(await screen.findByText(/the import makes the first version only/, {}, { timeout: 3000 })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Save/ })).toBeNull();
    expect(sent.length).toBe(2);
  });

  it("names the versions the save takes after those the cluster had", async () => {
    newest = 7;
    hub();
    show("/clusters/cl-a/intent/import");
    expect(await screen.findByRole("button", { name: "Save as versions 8–9" }, { timeout: 3000 })).toBeTruthy();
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
    // A viewer sees the action greyed, with the reason, and no import.
    expect(((await screen.findByRole("button", { name: /Declare patches/ }, { timeout: 3000 })) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Your role views only: an operator of the cluster declares patches.")).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Declare patches/ })).toBeNull();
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
