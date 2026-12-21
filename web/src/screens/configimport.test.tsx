// Import the whole configuration: Read the machines makes an import, the
// page follows it until ready, shows the proposal's parts and what stays on
// the machines, and Save sends the intent version it replaces; Cancel drops
// the import; a forbidden or older agent is said and nothing is made; a
// failed import offers to read again.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterConfigImport from "./ClusterConfigImport";

const api = "/api/v1alpha1";
const now = "2026-12-14T10:00:00Z";

function clusterWith(configImport?: string) {
  return {
    id: "cl-a", name: "alpha", labels: {}, etag: "1", createdAt: now, updatedAt: now,
    attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now, ...(configImport ? { configImport } : {}) },
    observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 2, controlPlane: 1, worker: 1, ready: 2 } },
  };
}
const machines = [
  { id: "mc-1", clusterId: "cl-a", hostname: "alpha-cp-1", addresses: [], role: "controlplane", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } },
  { id: "mc-2", clusterId: "cl-a", hostname: "alpha-w-1", addresses: [], role: "worker", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } },
];
const admin = { kind: "user", userId: "us-1", grants: [{ role: "admin", scope: "fleet", clusterIds: [] }], expiresAt: now };

const base = "version: v1alpha1\nmachine:\n  token: !kept\n  type: !kept\n";
const proposal = {
  importId: "ci-1", clusterId: "cl-a", readAt: now, replacesVersion: 3,
  parts: [
    { patches: base, paths: 4, machines: 2 },
    { target: { kind: "role", role: "controlplane" }, patches: "cluster:\n  apiServer:\n    certSANs: [a]\n", paths: 1, machines: 1 },
    { target: { kind: "machine", machineId: "mc-2" }, patches: "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\n", paths: 0, machines: 1 },
  ],
  refusedParts: [],
  kept: [
    { document: "v1alpha1", path: "machine.token", reason: "secret", machines: 2 },
    { document: "v1alpha1", path: "machine.type", reason: "identity", machines: 2 },
    { document: "KubeletConfig", path: "image", reason: "ownedByUpgrades", machines: 2 },
  ],
  machineIds: ["mc-1"],
  check: { unchanged: 1, changing: [], notChecked: [] },
};

/** The proposal in the settings form: by default an agent before settings sent none for mc-1. */
let inSettings: object = { ...proposal, form: "whole", settings: { state: "settingsMissing", without: [{ machineId: "mc-1" }] }, parts: [] };
/** The form of each proposal asked for. */
let forms: string[] = [];
let cluster = clusterWith("allowed");
let states: string[] = [];
let failureWord = "";
/** A create that names a contract fails while this holds. */
let createFails = false;
let sent: { method: string; path: string; body: unknown; key: string | null }[] = [];

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function importAt(state: string) {
  return {
    id: "ci-1", clusterId: "cl-a", state, createdAt: now, requestedBy: { kind: "user", id: "us-1" },
    machines: state === "ready" ? [{ machineId: "mc-1", read: true }, { machineId: "mc-2", read: false, reason: "privateKey" }] : [],
    ...(state === "failed" ? { failure: failureWord } : {}),
  };
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const path = u.pathname;
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        sent.push({ method, path, body: init?.body ? JSON.parse(String(init.body)) : undefined, key: new Headers(init?.headers).get("Idempotency-Key") });
        if (method === "DELETE") return new Response(null, { status: 204 });
        if (path.endsWith("/save")) return json(201, { patches: base, version: 4 });
        if ((sent.at(-1)?.body as { contract?: string } | undefined)?.contract) {
          if (createFails) return json(503, { type: "about:blank", title: "Service Unavailable", status: 503, detail: "the hub is busy" });
          return json(201, { ...importAt("pending"), id: "ci-2" });
        }
        return json(201, importAt("pending"));
      }
      if (path === `${api}/clusters/cl-a`) return json(200, cluster);
      if (path === `${api}/me`) return json(200, admin);
      if (path === `${api}/machines`) return json(200, { items: machines });
      if (/\/config-imports\/ci-[12]$/.test(path)) return json(200, importAt(states.length > 1 ? (states.shift() ?? "ready") : (states[0] ?? "ready")));
      if (/\/config-imports\/ci-[12]\/proposal$/.test(path)) {
        const form = u.searchParams.get("form") ?? "whole";
        forms.push(form);
        return json(200, form === "settings" ? inSettings : { ...proposal, form: "whole" });
      }
      return json(200, { items: [] });
    }),
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/clusters/cl-a/intent/config-import"]}>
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
  cluster = clusterWith("allowed");
  states = [];
  failureWord = "";
  createFails = false;
  sent = [];
  forms = [];
  inSettings = { ...proposal, form: "whole", settings: { state: "settingsMissing", without: [{ machineId: "mc-1" }] }, parts: [] };
});

describe("import the whole configuration", () => {
  it("makes an import, follows it to ready, and saves the version it replaces", async () => {
    states = ["reading", "ready"];
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    const next = await screen.findByRole("button", { name: "Next: check and save" }, { timeout: 6000 });
    expect(screen.getByRole("list", { name: "Steps of the import" }).querySelector("[aria-current=step]")?.textContent).toBe("Review what is common, what differs");
    expect(sent[0]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/config-imports`, body: {} });
    expect(sent[0]?.key).toBeTruthy();
    // The base's text, the parts, what stays on the machines, the machine not read.
    // A value the machine keeps reads as its badge, never as the bare word.
    const shown = screen.getByRole("group", { name: "Common" }).textContent;
    expect(shown).toContain("token: 🔒 kept on the machine");
    expect(shown).not.toContain("!kept");
    expect(screen.getByText("Talos's secrets: 1 path")).toBeTruthy();
    expect(screen.getByText("Images owned by upgrades: 1 path")).toBeTruthy();
    expect(screen.getByText(/alpha-w-1: holds a private key/)).toBeTruthy();
    // The parts come first, the chosen part's text after them (left, then right).
    const layers = screen.getByText("Parts proposed");
    expect(layers.compareDocumentPosition(screen.getByRole("group", { name: "Common" })) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Control planes" }));
    expect(screen.getByRole("group", { name: "Control planes" }).textContent).toContain("certSANs");
    // The third step: the hub's check, then the save.
    fireEvent.click(next);
    expect(screen.getByText("The check passed")).toBeTruthy();
    expect(screen.getByText("Applying this configuration would change nothing on 1 of 1 machine.")).toBeTruthy();
    expect(screen.getByText(/replaces version 3/)).toBeTruthy();
    expect(sent).toHaveLength(1);
    const save = screen.getByRole("button", { name: "Save the configuration" });
    fireEvent.click(save);
    await screen.findByText("the intent");
    expect(sent[1]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/config-imports/ci-1/save`, body: { intentVersion: 3 } });
    expect(sent[1]?.key).toBeTruthy();
    // Settings were asked for first, and said why there were none.
    expect(forms[0]).toBe("settings");
    expect(forms).toContain("whole");
  });

  it("proposes the machines' differences from Talos's defaults, says of which version, and saves them in the settings form", async () => {
    states = ["ready"];
    inSettings = {
      ...proposal,
      form: "settings",
      contract: "1.14",
      settings: { state: "ready" },
      parts: [
        { patches: "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n", paths: 1, machines: 2 },
        { target: { kind: "role", role: "controlplane" }, patches: "cluster:\n  apiServer:\n    certSANs: [a]\n", paths: 1, machines: 1 },
      ],
    };
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    const next = await screen.findByRole("button", { name: "Next: check and save" }, { timeout: 6000 });
    expect(screen.getByText(/2 settings differ from Talos 1\.14's defaults\. Everything else on the machines is Talos's default/)).toBeTruthy();
    expect(screen.getByRole("group", { name: "Common" }).textContent).toContain("somaxconn");
    expect(screen.queryByText(/whole configuration/)).toBeNull();
    fireEvent.click(next);
    fireEvent.click(screen.getByRole("button", { name: "Save the configuration" }));
    await screen.findByText("the intent");
    expect(sent[1]).toMatchObject({ method: "POST", path: `${api}/clusters/cl-a/config-imports/ci-1/save`, body: { intentVersion: 3, form: "settings" } });
    // The whole form was never asked for.
    expect(forms).toEqual(["settings"]);
  });

  it("lists the versions the agent measured and reads again against the one chosen, never one whose settings would carry a secret", async () => {
    states = ["ready"];
    inSettings = {
      ...proposal,
      form: "settings",
      contract: "1.14",
      settings: { state: "ready" },
      contracts: [
        { contract: "1.12", lines: 236, refused: true },
        { contract: "1.13", lines: 233, refused: false },
        { contract: "1.14", lines: 24, refused: false },
      ],
      parts: [{ patches: "machine:\n  sysctls:\n    a: \"1\"\n", paths: 1, machines: 2 }],
    };
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    const which = await screen.findByRole("group", { name: "Talos's defaults of which version" }, { timeout: 6000 });
    expect(which.textContent).toContain("1.14 · 24 lines this proposal");
    expect(which.textContent).toContain("1.12 · 236 lines would carry a secret");
    expect(screen.queryByRole("button", { name: "Read against 1.12" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Read against 1.14" })).toBeNull();
    const creates = () => sent.filter((x) => x.method === "POST" && x.path === `${api}/clusters/cl-a/config-imports` && (x.body as { contract?: string }).contract === "1.13");
    const drops = () => sent.filter((x) => x.method === "DELETE" && x.path === `${api}/clusters/cl-a/config-imports/ci-1`);
    // A new read that cannot be made leaves the one shown, and says so where the choice is.
    createFails = true;
    fireEvent.click(screen.getByRole("button", { name: "Read against 1.13" }));
    expect((await screen.findByRole("alert")).textContent).toMatch(/^The proposal below stays: the hub answered/);
    expect(creates()).toHaveLength(1);
    expect(drops()).toHaveLength(0);
    expect((screen.getByRole("button", { name: "Next: check and save" }) as HTMLButtonElement).disabled).toBe(false);
    // Tried again, the same create goes with the same key; the read shown is dropped only after it was made.
    createFails = false;
    fireEvent.click(screen.getByRole("button", { name: "Read against 1.13" }));
    await waitFor(() => expect(drops()).toHaveLength(1));
    expect(creates()).toHaveLength(2);
    expect(creates()[1]?.key).toBe(creates()[0]?.key);
    expect(sent.findIndex((x) => x === creates()[1])).toBeLessThan(sent.findIndex((x) => x === drops()[0]));
    expect(creates()[0]?.key).not.toBe(sent[0]?.key);
  });

  it("says why the import proposes the whole configuration when the machines give no settings", async () => {
    states = ["ready"];
    for (const [settings, words] of [
      [{ state: "settingsMissing", without: [{ machineId: "mc-1" }] }, /No settings for alpha-cp-1: the cluster's agent is older than this import\. The proposal is the machines' whole configuration\./],
      [{ state: "settingsMissing", without: [{ machineId: "mc-1", reason: "notFixpoint" }, { machineId: "mc-2", reason: "tooLarge" }] }, /No settings for alpha-cp-1 and 1 more machine: Talos's defaults with its settings do not give back what it runs\./],
      [{ state: "mixedContracts", contracts: ["1.13", "1.14"] }, /Talos's defaults of different versions \(1\.13, 1\.14\)/],
    ] as const) {
      inSettings = { ...proposal, form: "whole", settings, parts: [] };
      hub();
      const { unmount } = show();
      fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
      await screen.findByRole("button", { name: "Next: check and save" }, { timeout: 6000 });
      expect(screen.getByText(words)).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Next: check and save" }));
      fireEvent.click(screen.getByRole("button", { name: "Save the configuration" }));
      await screen.findByText("the intent");
      // The whole form is saved without naming a form.
      expect((sent.at(-1)?.body as Record<string, unknown>).form).toBeUndefined();
      unmount();
      sent = [];
    }
  });

  it("says that a part of a document's header alone keeps documents only", async () => {
    states = ["ready"];
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    await screen.findByRole("button", { name: "Next: check and save" }, { timeout: 6000 });
    const part = screen.getByRole("button", { name: "Machine alpha-w-1" });
    expect(part.closest("tr")?.textContent).toContain("documents");
    fireEvent.click(part);
    expect(await screen.findByText("1 machine · documents only")).toBeTruthy();
  });

  it("drops the import on Cancel", async () => {
    states = ["ready"];
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }, { timeout: 3000 }));
    await screen.findByText("the intent");
    expect(sent[1]).toMatchObject({ method: "DELETE", path: `${api}/clusters/cl-a/config-imports/ci-1` });
  });

  it("says a forbidden or older agent and makes nothing", async () => {
    for (const setting of ["forbidden", undefined]) {
      cluster = clusterWith(setting);
      hub();
      const { unmount } = show();
      const read = await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 });
      expect((read as HTMLButtonElement).disabled).toBe(true);
      expect(screen.getByText(setting ? /forbade imports/ : /older than this hub/)).toBeTruthy();
      unmount();
      vi.unstubAllGlobals();
    }
    expect(sent).toEqual([]);
  });

  it("says why an import failed and offers to read again", async () => {
    states = ["failed"];
    failureWord = "agentLost";
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Read the machines" }, { timeout: 3000 }));
    expect(await screen.findByText(/stopped answering/, {}, { timeout: 3000 })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Read again" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Read the machines" })).toBeTruthy());
  });
});
