// The Settings tab: what is shown of a value by its kind, "differs on N",
// the update hint for an older agent, nothing to change on an observe
// cluster, and the draft: edits become one patch, saved into the cluster's
// text through the intent's own API (appended, with its etag).

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { draftPatch, editable, rowName, steps } from "../lib/settings";
import ClusterSettings from "./ClusterSettings";

const api = "/api/v1alpha1";
const now = "2026-11-29T10:00:00Z";
const observe = {
  id: "cl-a", name: "alpha", labels: {}, etag: "1", createdAt: now, updatedAt: now, apply: "onRequest",
  attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 } },
};
const manage = { ...observe, attachment: { ...observe.attachment, mode: "manage" } };

const setting = (path: string, kind: string, value: string | undefined, machines = 3, differs = 0) => ({
  document: "v1alpha1", path, kind, machines, differs, moreVariants: false,
  variants: differs ? [{ value, machines: machines - differs, machineIds: [] }, { machines: differs, machineIds: ["mc-2"] }] : [{ value, machines, machineIds: [] }],
});
const reported = {
  clusterId: "cl-a", observedAt: now, read: "reported", machines: 3, notRead: [], tooMany: false,
  sections: [
    { name: "v1alpha1 machine.kubelet", settings: [setting("machine.kubelet.extraArgs{=max-pods}", "text", undefined, 3, 1)] },
    { name: "v1alpha1 machine.nodeLabels", settings: [setting("machine.nodeLabels{=team}", "label", "payments")] },
    { name: "v1alpha1 machine.registries", settings: [setting("machine.registries.config{=r.example}.auth.password", "secret", undefined)] },
  ],
};

let shown: object = reported;
let hasIntent = true;
/** The read of the settings fails (503) while set. */
let settingsFail = false;
let cluster: object = manage;
const writes: { method: string; path: string; body: string; ifMatch: string | null }[] = [];

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const path = new URL(String(url), location.origin).pathname;
      const method = init?.method ?? "GET";
      const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
      if (method !== "GET") {
        writes.push({ method, path, body: String(init?.body ?? ""), ifMatch: new Headers(init?.headers).get("If-Match") });
        return json(200, { id: "in-1", clusterId: "cl-a", version: 5, etag: "e5", patches: "x" });
      }
      if (path === `${api}/clusters/cl-a`) return json(200, cluster);
      if (path === `${api}/clusters/cl-a/settings`) return settingsFail ? json(503, { title: "Service Unavailable", status: 503 }) : json(200, shown);
      if (path === `${api}/clusters/cl-a/intent` && !hasIntent) return json(404, { title: "Not Found", status: 404 });
      if (path === `${api}/clusters/cl-a/intent`) return json(200, { id: "in-1", clusterId: "cl-a", version: 4, etag: "e4", patches: "machine:\n  time:\n    disabled: false\n" });
      if (path === `${api}/clusters/cl-a/machines`) return json(200, { items: [{ id: "mc-2", hostname: "alpha-w-002" }] });
      return json(200, { items: [] });
    }),
  );
}

let client: QueryClient;
function show() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/clusters/cl-a/settings"]}>
        <Routes>
          <Route path="/clusters/:id/settings" element={<ClusterSettings />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  shown = reported;
  cluster = manage;
  writes.length = 0;
  hasIntent = true;
  settingsFail = false;
});

describe("the settings tab", () => {
  it("shows a safe value, hides free text and secrets, and counts the machines that differ", async () => {
    hub();
    show();
    expect(await screen.findByText("payments")).toBeTruthy();
    expect(screen.getAllByText("set · not shown")).toHaveLength(1);
    expect(screen.getByText("a secret · not compared")).toBeTruthy();
    expect(screen.getByText(/differs on 1/)).toBeTruthy();
    // A secret Talos keeps is never edited here.
    expect(screen.getAllByRole("button", { name: /^(Edit|Replace)$/ })).toHaveLength(2);
  });

  it("keeps the draft and the value being typed when a later read fails, and says so", async () => {
    hub();
    show();
    await screen.findByText("payments");
    fireEvent.click(screen.getByRole("button", { name: "Replace" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "250" } });
    fireEvent.click(screen.getByRole("button", { name: "Keep" }));
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "billing" } });
    const read = () => act(async () => void (await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${api}/clusters`) })));
    settingsFail = true;
    await read();
    expect(await screen.findByText(/^The hub did not answer the last read .*: what is shown may be out of date\.$/)).toBeTruthy();
    expect((screen.getByLabelText("New value") as HTMLInputElement).value).toBe("billing");
    settingsFail = false;
    await read();
    await waitFor(() => expect(screen.queryByText(/did not answer the last read/)).toBeNull());
    expect((screen.getByLabelText("New value") as HTMLInputElement).value).toBe("billing");
    expect(screen.getByRole("button", { name: "Review 1 changes" })).toBeTruthy();
  });

  it("says the agent must be updated when it sends none", async () => {
    shown = { ...reported, read: "notReported", machines: 0, sections: [] };
    hub();
    show();
    expect(await screen.findByText(/update it/)).toBeTruthy();
  });

  it("offers nothing to change on an observe cluster", async () => {
    cluster = observe;
    hub();
    show();
    await screen.findByText("payments");
    expect(screen.queryByRole("button", { name: /edit|replace|review/i })).toBeNull();
  });

  it("gathers edits in a draft and saves them as the hub's structured edits of the cluster's text", async () => {
    hub();
    show();
    await screen.findByText("payments");
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "billing" } });
    fireEvent.click(screen.getByRole("button", { name: "Keep" }));
    fireEvent.click(screen.getByRole("button", { name: "Replace" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "250" } });
    fireEvent.click(screen.getByRole("button", { name: "Keep" }));
    fireEvent.click(screen.getByRole("button", { name: "Review 2 changes" }));
    const patch = 'machine:\n  kubelet:\n    extraArgs:\n      "max-pods": "250"\n  nodeLabels:\n    team: "billing"\n';
    expect(screen.getByText((_, el) => el?.tagName === "PRE" && el.textContent === patch)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.method).toBe("POST");
    expect(writes[0]?.path).toBe(`${api}/clusters/cl-a/intent/edits`);
    expect(writes[0]?.ifMatch).toBe('"e4"');
    expect(JSON.parse(writes[0]?.body ?? "{}")).toEqual({
      edits: [
        { document: "v1alpha1", path: "machine.nodeLabels{=team}", value: "billing", type: "string" },
        { document: "v1alpha1", path: "machine.kubelet.extraArgs{=max-pods}", value: "250", type: "string" },
      ],
    });
    await waitFor(() => expect(screen.getByRole("button", { name: "Review 0 changes" })).toBeTruthy());
  });
});

describe("a cluster without an intent", () => {
  it("declares one with no text, then edits it with the etag it was given", async () => {
    hasIntent = false;
    hub();
    show();
    await screen.findByText("payments");
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "billing" } });
    fireEvent.click(screen.getByRole("button", { name: "Keep" }));
    fireEvent.click(screen.getByRole("button", { name: "Review 1 changes" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(writes).toHaveLength(2));
    expect([writes[0]?.method, writes[0]?.path, writes[0]?.body]).toEqual(["POST", `${api}/clusters/cl-a/intent`, "{}"]);
    expect([writes[1]?.path, writes[1]?.ifMatch]).toEqual([`${api}/clusters/cl-a/intent/edits`, '"e5"']);
  });
});

describe("the draft's patch", () => {
  it("reads the hub's paths and writes Talos's documents", () => {
    expect(steps("machine.registries.config{=r.io:5000}.auth.username")).toEqual([
      { field: "machine" }, { field: "registries" }, { field: "config" }, { key: "r.io:5000" }, { field: "auth" }, { field: "username" },
    ]);
    expect(steps("machine.x[0]")).toBeNull();
    expect(rowName("v1alpha1 machine.kubelet", "machine.kubelet.extraArgs{=max-pods}")).toBe("extraArgs max-pods");
    const d = new Map([
      ["a", { document: "KubeNodeConfig", path: "labels{=zone}", kind: "label" as const, value: "a" }],
      ["b", { document: "v1alpha1", path: "machine.features.kubePrism.enabled", kind: "bool" as const, value: "false" }],
      ["c", { document: "v1alpha1", path: "machine.features.kubePrism.port", kind: "number" as const, value: "7445" }],
    ]);
    expect(draftPatch(d)).toBe('apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  zone: "a"\n---\nmachine:\n  features:\n    kubePrism:\n      enabled: false\n      port: 7445\n');
    const s = (path: string, kind: "text" | "list" | "secret") => ({ document: "v1alpha1", path, kind, machines: 1, differs: 0, moreVariants: false, variants: [] });
    expect(editable(s("machine.sysctls{#0123456789abcdef0123456789abcdef}", "text"))).toBe(false);
    expect(editable(s("machine.time.servers", "list"))).toBe(false);
    expect(editable(s("machine.sysctls{=a.b}", "text"))).toBe(true);
    // What the intent refuses whatever it holds is shown, never offered.
    for (const p of ["machine.registries.config{=r.io}.auth.username", "machine.registries.config{=r.io}.tls.insecureSkipVerify", "machine.kubelet.extraConfig", "machine.kubelet.credentialProviderConfig"]) {
      expect(editable(s(p, "text")), p).toBe(false);
    }
  });
});
