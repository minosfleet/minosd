// Targeted layers of a cluster's intent in the console: the order they take
// effect in, the Intent tab's list, a machine's Patches tab, the panel of a
// layer (observe: save only; manage: save and apply to that machine alone),
// and the hub's validation asked as the text is typed, a moment after the
// last key, with the call before it called off.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, act, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { marksOf, textOf, typeText } from "../test/editor";

import { checked, inOrder, marksByLine, matchedWords, parseLabels, partStates, rankOf, reaches, targetLine, targetWords } from "../lib/layers";
import { machinePartState } from "../lib/machinepart";
import { Problems, useValidation } from "../ui/validation";
import ClusterIntent from "./ClusterIntent";
import ClusterIntentLayer from "./ClusterIntentLayer";
import MachineDetail from "./MachineDetail";
import MachinePatches from "./MachinePatches";

const api = "/api/v1alpha1";
const now = "2026-11-29T10:00:00Z";

const observe = {
  id: "cl-a",
  name: "alpha",
  labels: {},
  etag: "1",
  createdAt: now,
  updatedAt: now,
  apply: "onRequest",
  attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 } },
};
const manage = { ...observe, attachment: { ...observe.attachment, mode: "manage" } };
let cluster: object = observe;
const machine = { id: "mc-2", clusterId: "cl-a", hostname: "alpha-w-001", addresses: [], role: "worker", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } };

let version = 4;
const intent = () => ({
  id: "in-1",
  clusterId: "cl-a",
  patches: "machine:\n  time:\n    servers: [time.example]\n",
  version,
  digest: `sha256:${"0".repeat(64)}`,
  savedBy: { kind: "user", id: "us-1" },
  savedAt: now,
  createdAt: now,
  etag: `e-${version}`,
});
const layer = (id: string, target: object, position = 0, patches = `# ${id}\nmachine: {}\n`) => ({
  id,
  clusterId: "cl-a",
  target,
  patches,
  position,
  savedBy: { kind: "user", id: "us-1" },
  savedAt: now,
  etag: `le-${id}`,
});
// Given out of order: the screens put them in the order they take effect.
const allLayers = [
  layer("ly-m", { kind: "machine", machineId: "mc-2" }),
  layer("ly-other", { kind: "machine", machineId: "mc-9" }),
  layer("ly-lab", { kind: "labels", labels: { pool: "gpu" } }),
  layer("ly-w2", { kind: "role", role: "worker" }, 2),
  layer("ly-cp", { kind: "role", role: "controlplane" }),
  layer("ly-w1", { kind: "role", role: "worker" }, 1),
];
let layers = allLayers;
/** The intent holds only layers: no text, so no paths of a text. */
let layersOnly = false;
/** The form of the served intent. */
let form: "patches" | "whole" | "settings" = "patches";
/** A test's path summaries and reports, with the layer each path is of; null for the plain ones. */
let byLayer: { paths: object[]; reports: object[]; mine: object } | null = null;
/** The cluster's machines as the machines list gives them. */
let listed: object[] = [];
/** The status a read answers with instead of its body, by its path after the API's prefix. */
let failing: Record<string, number> = {};
let client: QueryClient;
/** The live stream says a machine changed: what is read of machines is read again. */
const machinesChanged = () => act(async () => void (await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${api}/machines`) })));

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
  signal?: AbortSignal | null;
}
let sent: Sent[] = [];
// A delete of a layer is refused with 412 when set.
let staleDelete = false;
let validations: Sent[] = [];
let validation: object = { lines: [{ line: "1.14", validated: true, problems: [] }] };
const me = { kind: "user", grants: [{ role: "operator", scope: "fleet", clusterIds: [] }] };

function json(status: number, body: unknown): Response {
  return new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        const s = { method, path: u.pathname, headers: new Headers(init?.headers), body: init?.body ? JSON.parse(String(init.body)) : undefined, signal: init?.signal };
        if (u.pathname.endsWith("/intent/validation")) {
          validations.push(s);
          // A value kept on the machine is refused in patches, as the hub does it.
          if (String(init?.body).includes("!kept") && (s.body as { form?: string }).form !== "settings") return json(422, { title: "Unprocessable Entity", status: 422, refused: [{ line: 2, reason: "notYaml" }] });
          return json(200, validation);
        }
        sent.push(s);
        if (s.path === `${api}/clusters/cl-a/intent/layers` && method === "POST") {
          version++;
          return json(201, { ...layer("ly-new", (s.body as { target: object }).target), patches: (s.body as { patches: string }).patches });
        }
        if (s.path.startsWith(`${api}/clusters/cl-a/intent/layers/`) && method === "DELETE" && staleDelete) {
          return json(412, { title: "Precondition Failed", status: 412 });
        }
        if (s.path.startsWith(`${api}/clusters/cl-a/intent/layers/`) && method === "PUT") {
          version++;
          return json(200, { ...layer(s.path.split("/").pop() ?? "", (s.body as { target: object }).target), patches: (s.body as { patches: string }).patches });
        }
        if (s.path === `${api}/clusters/cl-a/apply-requests`) {
          return json(201, { id: "ar-1", clusterId: "cl-a", intentVersion: (s.body as { intentVersion: number }).intentVersion, state: "pending", machines: [], askedBy: { kind: "user", id: "us-1" }, askedAt: now });
        }
        return json(204, null);
      }
      const fails = failing[u.pathname.slice(api.length)];
      if (fails) return json(fails, { title: "Failed", status: fails });
      switch (u.pathname) {
        case `${api}/me`:
          return json(200, me);
        case `${api}/clusters/cl-a`:
          return json(200, cluster);
        case `${api}/clusters/cl-a/intent`:
          return json(200, layersOnly ? { ...intent(), patches: undefined, form } : { ...intent(), form });
        case `${api}/clusters/cl-a/intent/reports`:
          return json(200, { items: byLayer?.reports ?? [] });
        case `${api}/clusters/cl-a/intent/paths`:
          if (byLayer) {
            return json(200, { items: byLayer.paths });
          }
          return json(200, { items: layersOnly ? [] : [{ position: 1, document: "v1alpha1", path: "machine.time.servers", matches: 3, differs: 0, absent: 0, invalid: 0, notCompared: 0 }] });
        case `${api}/clusters/cl-a/intent/layers`:
          return json(200, { items: layers });
        case `${api}/machines`:
          return json(200, { items: listed });
        case `${api}/machines/mc-2`:
          return json(200, machine);
        case `${api}/machines/mc-2/intent-report`:
          if (byLayer) {
            return json(200, byLayer.mine);
          }
          return json(200, { machineId: "mc-2", clusterId: "cl-a", hostname: "alpha-w-001", comparison: "current", intentVersion: version, talosVersion: "v1.14.5", reportedAt: now, paths: [{ document: "v1alpha1", path: "machine.time.servers", state: "differs" }] });
      }
      if (u.pathname.startsWith(`${api}/clusters/cl-a/intent/layers/`)) {
        const l = layers.find((x) => x.id === u.pathname.split("/").pop());
        return l ? json(200, l) : json(404, { title: "Not Found", status: 404 });
      }
      // A cluster keeps no description unless a test gives one.
      if (u.pathname.endsWith("/description")) return json(404, { title: "Not Found", status: 404, detail: "the cluster keeps no description" });
      return json(200, { items: [] });
    }),
  );
}

function Where() {
  const l = useLocation();
  return <p data-testid="where">{l.pathname + l.search}</p>;
}

function show(path: string) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/clusters/:id/intent" element={<ClusterIntent />} />
          <Route path="/clusters/:id/intent/layers/:layerId" element={<ClusterIntentLayer />} />
          <Route path="/clusters/:id/intent/requests/:rid" element={<Where />} />
          <Route path="/machines/:id" element={<MachineDetail />} />
          <Route path="/machines/:id/patches" element={<MachinePatches />} />
        </Routes>
        <Where />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  sent = [];
  staleDelete = false;
  validations = [];
  validation = { lines: [{ line: "1.14", validated: true, problems: [] }] };
  layers = allLayers;
  layersOnly = false;
  form = "patches";
  byLayer = null;
  listed = [];
  failing = {};
  cluster = observe;
  version = 4;
});

const area = () => screen.findByRole("textbox", { name: "Patches, YAML" });

describe("the order of layers", () => {
  it("is by rank (roles, labels, a machine), then position, then id", () => {
    expect(inOrder(allLayers as never as Parameters<typeof inOrder>[0]).map((l) => l.id)).toEqual(["ly-cp", "ly-w1", "ly-w2", "ly-lab", "ly-m", "ly-other"]);
  });

  it("says which layers reach a machine, and that labels are the agent's to match", () => {
    const m = { id: "mc-2", role: "worker" };
    expect(allLayers.map((l) => [l.id, reaches(l.target as never, m)])).toEqual([
      ["ly-m", "yes"],
      ["ly-other", "no"],
      ["ly-lab", "labels"],
      ["ly-w2", "yes"],
      ["ly-cp", "no"],
      ["ly-w1", "yes"],
    ]);
    expect(parseLabels("pool=gpu, zone = a")).toEqual({ pool: "gpu", zone: "a" });
    expect(parseLabels("pool")).toBeNull();
  });

  it("ranks a machine named by its keys as one machine, and reaches only the machine the agent matched", () => {
    const t = { kind: "match", match: { hostname: "w-1", serial: "SN2" } };
    expect(rankOf(t)).toBe(3);
    expect(targetWords(t)).toBe("Machine by hostname=w-1, serial=SN2");
    expect(targetLine(t)).toBe("machine by hostname=w-1,serial=SN2");
    const m = { id: "mc-2", role: "worker" };
    expect(reaches(t, m)).toBe("no");
    expect(reaches(t, m, { state: "matched", machineIds: ["mc-2"] })).toBe("yes");
    expect(reaches(t, m, { state: "matched", machineIds: ["mc-3"] })).toBe("no");
    expect(reaches(t, m, { state: "several", machineIds: ["mc-2", "mc-3"] })).toBe("no");
    expect(matchedWords({ state: "several", machineIds: ["mc-2", "mc-3"] })).toBe("2 machines have these keys: mc-2, mc-3");
    expect(matchedWords({ state: "several", machineIds: ["mc-2", "mc-3"] }, undefined, undefined, { serial: "SN2" })).toBe("2 machines have these keys: mc-2, mc-3");
    expect(matchedWords({ state: "several", machineIds: ["mc-2", "mc-3"] }, undefined, undefined, { hostname: "node1" })).toBe(
      "2 machines have these keys: mc-2, mc-3; a host name matches the short or the full name: give the full one, or another key",
    );
    expect(matchedWords({ state: "none", machineIds: [] }, undefined, undefined, { hostname: "node1" })).toBe("no machine has these keys");
    expect(matchedWords({ state: "none", machineIds: [] })).toBe("no machine has these keys");
    expect(matchedWords({ state: "later", machineIds: [] } as never)).toBe("not matched by the agent yet");
    expect(matchedWords(undefined)).toBe("not matched by the agent yet");
    expect(matchedWords({ state: "otherRole", machineIds: ["mc-1"] }, (id) => (id === "mc-1" ? "n1" : id), "worker")).toBe(
      "n1 is described as a worker and is a control plane: the layer reaches no machine",
    );
    expect(matchedWords({ state: "otherRole", machineIds: ["mc-2"] }, undefined, "controlplane")).toBe(
      "mc-2 is described as a control plane and is a worker: the layer reaches no machine",
    );
    expect(matchedWords({ state: "agentOutdated", machineIds: [] }, undefined, "worker")).toBe(
      "the agent is older than the hub and cannot hold this layer to its role: the layer reaches no machine until the agent is updated",
    );
    expect(reaches(t, m, { state: "agentOutdated", machineIds: [] })).toBe("no");
  });

  it("puts the hub's problems at their lines, the worst severity on each", () => {
    const c = checked({
      lines: [
        { line: "1.13", validated: true, problems: [{ line: 3, severity: "warning", kind: "deprecated", message: "w" }] },
        { line: "1.14", validated: true, problems: [{ line: 3, severity: "error", kind: "unknownField", message: "e" }, { severity: "error", kind: "conflict", message: "x" }] },
        { line: "1.12", validated: false, problems: [] },
      ],
    });
    expect([c.errors, c.warnings, c.notValidated]).toEqual([2, 1, ["1.12"]]);
    expect(c.problems.at(-1)?.message).toBe("x");
    expect([...marksByLine(c.problems)]).toEqual([[3, "error"]]);
  });
});

describe("the editor's line", () => {
  it("says an apply's warnings are of the machines it changes, not of an unchanged text", () => {
    const v = { state: "done", result: { ...checked({ lines: [{ line: "1.14", validated: true, problems: [], apply: { warnings: ["restartsKubelet"], paths: [] } }] } as never) } };
    render(<Problems v={v as never} onLine={() => undefined} />);
    expect(screen.getByRole("status").textContent).toBe("Valid for Talos 1.14. Where it changes a machine, applying it warns: restartsKubelet.");
  });
});

/** A path summary of the intent, of a layer or of the text. */
const sum = (position: number, path: string, counts: Partial<Record<"matches" | "differs" | "absent" | "invalid" | "notCompared", number>>, layerId?: string) => ({
  position, document: "v1alpha1", path, matches: 0, differs: 0, absent: 0, invalid: 0, notCompared: 0, ...counts, ...(layerId ? { layerId } : {}),
});
/** A machine's current report, its paths as [path, state, layer]. */
const rep = (machineId: string, paths: [string, string, string?][], comparison = "current") => ({
  machineId, clusterId: "cl-a", hostname: machineId, comparison, intentVersion: 4, talosVersion: "v1.14.5", reportedAt: now,
  paths: paths.map(([path, state, layerId]) => ({ document: "v1alpha1", path, state, ...(layerId ? { layerId } : {}) })),
});
// Three machines: mc-1 a control plane, mc-2 and mc-3 workers, mc-4 not compared yet. The workers'
// first layer sets two paths; the second overrides one of them on mc-3 only.
const cases = {
  paths: [
    sum(1, "machine.time.servers", { matches: 3, notCompared: 1 }),
    sum(2, "machine.kubelet.image", { matches: 1, differs: 1, notCompared: 1 }, "ly-w1"),
    sum(3, "machine.kubelet.nodeIP", { matches: 1, notCompared: 1 }, "ly-w1"),
    sum(4, "machine.kubelet.nodeIP", { invalid: 1, notCompared: 1 }, "ly-w2"),
  ],
  reports: [
    rep("mc-1", [["machine.time.servers", "matches"]]),
    rep("mc-2", [["machine.time.servers", "matches"], ["machine.kubelet.image", "differs", "ly-w1"], ["machine.kubelet.nodeIP", "matches", "ly-w1"]]),
    rep("mc-3", [["machine.time.servers", "matches"], ["machine.kubelet.image", "matches", "ly-w1"], ["machine.kubelet.nodeIP", "invalid", "ly-w2"]]),
    rep("mc-4", [], "outdated"),
  ],
};

describe("how each part of the intent stands", () => {
  it("counts a machine once per part, by the worst of that part's paths its report names", () => {
    const s = partStates(cases.paths as never, cases.reports as never);
    expect(s.get("")).toEqual({ nodes: { matches: 3 }, notCompared: 1 });
    expect(s.get("ly-w1")).toEqual({ nodes: { differs: 1, matches: 1 }, notCompared: 1, first: { document: "v1alpha1", path: "machine.kubelet.image", state: "differs" } });
    expect(s.get("ly-w2")).toEqual({ nodes: { invalid: 1 }, notCompared: 1, first: { document: "v1alpha1", path: "machine.kubelet.nodeIP", state: "invalid" } });
    expect(s.get("ly-cp")).toBeUndefined();
  });

  it("on one machine: the part's own paths, none of them, or no current report", () => {
    const r = cases.reports[2] as never;
    expect(machinePartState(r, "")).toEqual({ state: "matches", bad: 0 });
    expect(machinePartState(r, "ly-w2")).toEqual({ state: "invalid", bad: 1, first: { document: "v1alpha1", path: "machine.kubelet.nodeIP", state: "invalid" } });
    expect(machinePartState(r, "ly-lab")).toEqual({ state: "none", bad: 0 });
    expect(machinePartState(cases.reports[3] as never, "")).toEqual({ state: "notCompared", bad: 0 });
    expect(machinePartState(undefined, "")).toEqual({ state: "notCompared", bad: 0 });
  });

  it("of a form whose reports name only what does not match: a part they do not name matches where it reaches", () => {
    const paths = [sum(1, "machine.time.servers", { matches: 2 }), sum(2, "machine.kubelet.image", { matches: 1 }, "ly-w1")];
    const reports = [rep("mc-1", []), rep("mc-2", [["machine.time.servers", "differs"]]), rep("mc-4", [], "outdated")];
    const s = partStates(paths as never, reports as never, (key, id) => key === "" || id === "mc-2");
    expect(s.get("")?.nodes).toEqual({ matches: 1, differs: 1 });
    expect(s.get("ly-w1")?.nodes).toEqual({ matches: 1 });
    expect(partStates(paths as never, reports as never).get("ly-w1")?.nodes).toEqual({});
    expect(machinePartState(reports[0] as never, "", true)).toEqual({ state: "matches", bad: 0 });
    expect(machinePartState(reports[2] as never, "", true)).toEqual({ state: "notCompared", bad: 0 });
  });
});

describe("the Intent tab", () => {
  it("says per part how its paths stand on the machines, with the first path not matched", async () => {
    byLayer = { ...cases, mine: cases.reports[1] as object };
    hub();
    const { container } = show("/clusters/cl-a/intent?view=settings");
    await waitFor(() => expect(container.querySelectorAll(".parts .lst")).toHaveLength(7));
    const lines = Object.fromEntries([...container.querySelectorAll(".parts tbody tr")].map((tr) => [tr.querySelector(".pn")?.textContent, tr.querySelector(".lst")?.textContent]));
    const ordered = [...container.querySelectorAll(".parts tbody tr .lst")].map((x) => x.textContent);
    expect(lines.Common).toBe("matches on 31 not compared");
    expect(ordered).toEqual([
      "matches on 31 not compared",
      "not compared",
      "differs on 1matches on 11 not comparedfirst differs: machine.kubelet.image",
      "invalid on 11 not comparedfirst invalid: machine.kubelet.nodeIP",
      "not compared",
      "not compared",
      "not compared",
    ]);
    expect(container.querySelector(".parts tbody tr:nth-child(3) .lst .s")?.className).toBe("s warn");
  });

  it("counts each machine's paths from the intent, and says nothing is declared for a machine no part reaches", async () => {
    layersOnly = true;
    layers = [layer("ly-w1", { kind: "role", role: "worker" })];
    listed = [
      { ...machine, id: "mc-1", hostname: "alpha-cp-1", role: "controlplane" },
      { ...machine, id: "mc-2", hostname: "alpha-w-1" },
      { ...machine, id: "mc-3", hostname: "alpha-w-2" },
    ];
    const none = (id: string) => ({ machineId: id, clusterId: "cl-a", hostname: id, comparison: "none", paths: [] });
    byLayer = {
      paths: [sum(1, "machine.kubelet.image", { notCompared: 2 }, "ly-w1"), sum(2, "machine.kubelet.nodeIP", { notCompared: 2 }, "ly-w1")],
      reports: [none("mc-1"), none("mc-2"), none("mc-3")],
      mine: none("mc-2"),
    };
    hub();
    show("/clusters/cl-a/intent?view=differences");
    const table = await screen.findByRole("table", { name: "What reaches each machine" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(4));
    const rows = within(table)
      .getAllByRole("row")
      .slice(1)
      .map((tr) => [...tr.querySelectorAll("td")].map((td) => td.textContent));
    expect(rows.map((r) => [r[0], r[3], r[4]])).toEqual([
      ["alpha-cp-1", "0", "nothing declared for it"],
      ["alpha-w-1", "2", "not compared"],
      ["alpha-w-2", "2", "not compared"],
    ]);
    const band = screen.getByText(/^Not compared with version \d+ yet\.$/).closest("[role]") ?? document.body;
    expect(band.textContent).toContain("1 with nothing in the configuration");
    expect(band.textContent).toContain("2 machines to compare");
  });

  it("lists the cluster's text, then each layer in the order it takes effect, with its target", async () => {
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findByText("Machines with pool=gpu");
    const rows = [...container.querySelectorAll(".parts .pn")].map((b) => b.textContent);
    expect(rows).toEqual(["Common", "Control planes", "Workers", "Workers", "Machines with pool=gpu", "Machine mc-2", "Machine mc-9"]);
  });

  it("says that the patches were not read, and does not show the common part as all there is", async () => {
    failing = { "/clusters/cl-a/intent/layers": 503 };
    hub();
    const { container } = show("/clusters/cl-a/intent");
    expect(await screen.findByText("The patches were not read")).toBeTruthy();
    expect([...container.querySelectorAll(".parts .pn")].map((b) => b.textContent)).toEqual(["Common"]);
    cleanup();
    failing = {};
    show("/clusters/cl-a/intent");
    await screen.findByText("Machines with pool=gpu");
    expect(screen.queryByText("The patches were not read")).toBeNull();
  });

  it("lists a layer that names its machine by keys with its keys and what the agent matched", async () => {
    layers = [...allLayers, { ...layer("ly-k", { kind: "match", match: { serial: "SN2" } }), matched: { state: "several", machineIds: ["mc-2", "mc-9"], at: now } }] as typeof allLayers;
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findByText("Machine by serial=SN2");
    const rows = [...container.querySelectorAll(".parts .pn")].map((b) => b.textContent);
    expect(rows.slice(-3)).toEqual(["Machine by serial=SN2", "Machine mc-2", "Machine mc-9"]);
    expect(container.querySelector(".parts")?.textContent).toContain("2 machines have these keys");
  });

  it("shows an intent that holds only layers as declared, with its layers", async () => {
    layersOnly = true;
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findByText("Machines with pool=gpu");
    expect(screen.queryByText("No configuration yet")).toBeNull();
    expect(container.querySelector(".parts tbody tr .sub")?.textContent).toBe("no text: the parts carry the configuration");
  });

  it("names a whole-form configuration's layers parts", async () => {
    form = "whole";
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await screen.findByRole("button", { name: "Add a part…" }));
    await screen.findByRole("heading", { level: 1, name: "Add a part" });
    expect(screen.queryByRole("button", { name: "Add a patch…" })).toBeNull();
  });

  it("does not count the machines of a role before they are read, nor when they are not", async () => {
    failing = { "/machines": 503 };
    hub();
    show("/clusters/cl-a/intent/layers/new");
    const role = await screen.findByRole("radio", { name: /^Workers/ });
    await waitFor(() => expect(role.textContent).toBe("Workersmachines not read"));
    expect(screen.queryByText("0 machines")).toBeNull();
  });

  it("adds a layer for a role from its panel, and replaces one with its etag", async () => {
    // No layer for the workers yet: a new patch starts on them.
    layers = allLayers.filter((l) => (l.target as { role?: string }).role !== "worker");
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await screen.findByRole("button", { name: "Add a patch…" }));
    await screen.findByRole("heading", { level: 1, name: "Add a patch" });
    const dialog = document.querySelector("section.lpc") as HTMLElement;
    expect(screen.getAllByTestId("where")[0]?.textContent).toBe("/clusters/cl-a/intent/layers/new");
    // Four cards; Workers is chosen first, Control planes by a click.
    expect(within(dialog).getByRole("radio", { name: /^Workers/ }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(within(dialog).getByRole("radio", { name: /^Control planes/ }));
    expect(within(dialog).getByRole("radio", { name: /^Control planes/ }).getAttribute("aria-checked")).toBe("true");
    expect(within(dialog).getAllByRole("radio")).toHaveLength(4);
    typeText(await area(), "cluster:\n  apiServer: {}\n");
    fireEvent.click(within(dialog).getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({ target: { kind: "role", role: "controlplane" }, patches: "cluster:\n  apiServer: {}\n", position: 0 });
    expect(sent[0]?.headers.get("Idempotency-Key")).toBeTruthy();
    // The observed cluster: nothing of applying in the panel.
    expect(dialog.textContent).not.toMatch(/[Aa]ppl/);
  });

  it("shows what the hub says before a quick save: the first press shows it, the next saves", async () => {
    validation = {
      lines: [{ line: "1.14", validated: true, problems: [{ line: 2, document: "v1alpha1", path: "cluster.apiServer", severity: "warning", kind: "conflict", message: "kube-apiserver config is already set in v1alpha1 config (.cluster.apiServer) (only on a machine first configured on Talos 1.14)" }] }],
    };
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await screen.findByRole("button", { name: "Add a patch…" }));
    await screen.findByRole("heading", { level: 1, name: "Add a patch" });
    const dialog = document.querySelector("section.lpc") as HTMLElement;
    fireEvent.click(within(dialog).getByRole("radio", { name: /^Workers/ }));
    typeText(await area(), "cluster:\n  apiServer: {}\n");
    // Pressed before the hub's answer is on the screen.
    fireEvent.click(within(dialog).getByRole("button", { name: /^Save/ }));
    await within(dialog).findByText(/Not saved yet\./);
    expect(within(dialog).getByText(/already set in v1alpha1 config/)).toBeTruthy();
    expect(sent).toHaveLength(0);
    fireEvent.click(within(dialog).getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(sent).toHaveLength(1));
  });

  it("starts a new patch on a role without a layer, and asks before Cancel drops typed text", async () => {
    // Both roles have a layer: a new patch starts on one machine, to be chosen.
    hub();
    show("/clusters/cl-a/intent/layers/new");
    await screen.findByRole("heading", { level: 1, name: "Add a patch" });
    const dialog = document.querySelector("section.lpc") as HTMLElement;
    await waitFor(() => expect(within(dialog).getByRole("radio", { name: /^One machine/ }).getAttribute("aria-checked")).toBe("true"));
    typeText(await area(), "machine:\n  install: {}\n");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.getAllByTestId("where")[0]?.textContent).toBe("/clusters/cl-a/intent/layers/new");
    expect(within(dialog).getByRole("alert").textContent).toBe("Your text is not saved.");
    expect(textOf(await area())).toBe("machine:\n  install: {}\n");
    fireEvent.click(within(dialog).getByRole("button", { name: "Drop the text" }));
    await waitFor(() => expect(screen.getAllByTestId("where")[0]?.textContent).toBe("/clusters/cl-a/intent"));
  });

  it("deletes the layer it read with If-Match, and says nothing was deleted on 412", async () => {
    hub();
    show("/clusters/cl-a/intent/layers/ly-w1");
    await screen.findByRole("heading", { level: 1, name: "Edit a patch" });
    const dialog = document.querySelector("section.lpc") as HTMLElement;
    await waitFor(async () => expect(textOf(await area())).toBe("# ly-w1\nmachine: {}\n"));
    staleDelete = true;
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete…" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete the patch" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect([sent[0]?.method, sent[0]?.path, sent[0]?.headers.get("If-Match")]).toEqual(["DELETE", `${api}/clusters/cl-a/intent/layers/ly-w1`, '"le-ly-w1"']);
    await waitFor(() => expect(within(dialog).getByText(/Not deleted\./)).toBeTruthy());
    expect(screen.queryByRole("button", { name: "Delete the patch" })).toBeNull();
  });

  it("replaces a layer with If-Match", async () => {
    hub();
    show("/clusters/cl-a/intent/layers/ly-w1");
    await screen.findByRole("heading", { level: 1, name: "Edit a patch" });
    const dialog = document.querySelector("section.lpc") as HTMLElement;
    const a = await area();
    await waitFor(() => expect(textOf(a)).toBe("# ly-w1\nmachine: {}\n"));
    typeText(a, "machine:\n  install: {}\n");
    fireEvent.click(within(dialog).getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect([sent[0]?.method, sent[0]?.path, sent[0]?.headers.get("If-Match")]).toEqual(["PUT", `${api}/clusters/cl-a/intent/layers/ly-w1`, '"le-ly-w1"']);
  });
});

describe("a machine's Patches tab", () => {
  it("lists the parts that reach the machine in order, and the machine's state against the intent", async () => {
    hub();
    const { container } = show("/machines/mc-2/patches");
    await screen.findByText("This machine");
    const rows = [...container.querySelectorAll(".layers > li .lh")].map((b) => b.querySelector("b")?.textContent);
    expect(rows).toEqual(["All machines", "Workers", "Workers", "Machines with pool=gpu", "This machine"]);
    expect(container.querySelector(".layers")?.textContent).toContain("if its node has pool=gpu");
    expect(screen.getByText("Differs on 1 path")).toBeTruthy();
  });

  it("says per part how its paths stand on this machine", async () => {
    byLayer = { ...cases, mine: cases.reports[2] as object };
    hub();
    const { container } = show("/machines/mc-2/patches");
    await waitFor(() => expect(container.querySelectorAll(".layers .lst")).toHaveLength(5));
    expect([...container.querySelectorAll(".layers > li .lst")].map((x) => x.textContent)).toEqual([
      "matches",
      "matches",
      "invalid on 1 pathfirst invalid: machine.kubelet.nodeIP",
      "none of its paths here",
      "none of its paths here",
    ]);
  });

  it("says not compared for every part while the machine's report is of an older version", async () => {
    byLayer = { ...cases, mine: cases.reports[3] as object };
    hub();
    const { container } = show("/machines/mc-2/patches");
    await waitFor(() => expect(container.querySelectorAll(".layers .lst")).toHaveLength(5));
    expect(new Set([...container.querySelectorAll(".layers > li .lst")].map((x) => x.textContent))).toEqual(new Set(["not compared"]));
  });
});

describe("a machine's patches, when a read fails or the report counts fields it does not name", () => {
  const mine = (over: object) => ({ machineId: "mc-2", clusterId: "cl-a", hostname: "alpha-w-001", comparison: "current", intentVersion: 4, talosVersion: "v1.14.5", reportedAt: now, paths: [], ...over });
  const text = { position: 1, document: "v1alpha1", path: "machine.time.servers", matches: 1, differs: 0, absent: 0, invalid: 0, notCompared: 0 };

  it("says the comparison was not read, not that the agent has made none", async () => {
    failing = { "/machines/mc-2/intent-report": 503 };
    hub();
    show("/machines/mc-2/patches");
    expect(await screen.findByText("The comparison was not read: the hub answered 503.")).toBeTruthy();
    expect(screen.getByText("Comparison not read")).toBeTruthy();
    expect(screen.queryByText(/not compared this machine yet|Not compared yet/)).toBeNull();
  });

  it("shows a state it does not know by the agent's word, never as a match", async () => {
    byLayer = { ...cases, mine: mine({ paths: [{ document: "v1alpha1", path: "machine.time.servers", state: "withheld" }] }) };
    hub();
    show("/machines/mc-2/patches");
    expect((await screen.findAllByText("withheld on 1 path")).map((x) => x.tagName)).toContain("B");
    expect(screen.queryByText("Matches the intent")).toBeNull();
  });

  it("says the patches were not read, not that none reaches the machine", async () => {
    layersOnly = true;
    failing = { "/clusters/cl-a/intent/layers": 503 };
    hub();
    show("/machines/mc-2/patches");
    expect(await screen.findByText(/^The patches were not read: /)).toBeTruthy();
    expect(screen.queryByText(/No patch of the cluster's intent reaches/)).toBeNull();
  });

  it("says on the machine's page that the layers were not read, not that there are none", async () => {
    failing = { "/clusters/cl-a/intent/layers": 503 };
    hub();
    show("/machines/mc-2");
    const table = await screen.findByRole("table", { name: "Patches that reach this machine" });
    await waitFor(() => expect(table.textContent).toContain("The hub did not answer."));
    expect(table.textContent).not.toContain("No layer for the role");
  });

  it("counts the paths only the machine has as that, never as absent, with those counted and not named", async () => {
    byLayer = { paths: [text], reports: [], mine: mine({ paths: [{ document: "v1alpha1", path: "machine.sysctls", state: "extra" }], unnamedExtra: 3 }) };
    hub();
    const { container } = show("/machines/mc-2/patches");
    await waitFor(() => expect(container.querySelector(".mp-s b")?.textContent).toBe("Set only on the machine: 4 paths"));
  });

  it("counts them in the machine's band on the configuration page", async () => {
    cluster = manage;
    byLayer = { paths: [text], reports: [mine({ unnamedExtra: 3 })], mine: mine({}) };
    hub();
    show("/clusters/cl-a/intent");
    const band = (await screen.findByRole("button", { name: "Apply to alpha-w-001 alone…" })).closest(".alert");
    expect(band?.textContent).toContain("3 paths");
  });

  it("says that the machine's cluster was not read, not that it loads for ever", async () => {
    failing = { "/clusters/cl-a": 403 };
    hub();
    show("/machines/mc-2/patches");
    expect(await screen.findByText(/^The hub did not answer for this machine's cluster: /)).toBeTruthy();
    expect(screen.queryByText("Loading…")).toBeNull();
  });

  it("says of a machine that holds the whole configuration that nothing differs, and counts fields not named", async () => {
    form = "settings";
    byLayer = { paths: [text], reports: [], mine: mine({}) };
    hub();
    const first = show("/machines/mc-2");
    await waitFor(() => expect(screen.getByRole("table", { name: "Paths on this machine" }).textContent).toBe("Nothing on it differs."));
    first.unmount();
    byLayer = { paths: [text], reports: [], mine: mine({ unnamedExtra: 3 }) };
    const second = show("/machines/mc-2");
    await waitFor(() => expect(screen.getByRole("table", { name: "Paths on this machine" }).textContent).toBe("3 fields only this machine has; its agent does not name them."));
    second.unmount();
    form = "patches";
    byLayer = { paths: [text], reports: [], mine: mine({}) };
    show("/machines/mc-2");
    await waitFor(() => expect(screen.getByRole("table", { name: "Paths on this machine" }).textContent).toBe("No path of the declared configuration reaches it."));
  });

  it("keeps the patch being typed when a later read of the machine fails, and says so", async () => {
    hub();
    show("/machines/mc-2/patches?patch");
    const box = await area();
    typeText(box, "machine:\n  sysctls:\n    a: b\n");
    failing = { "/machines/mc-2": 503 };
    await machinesChanged();
    expect(await screen.findByText(/^The hub did not answer the last read .*: what is shown may be out of date\.$/)).toBeTruthy();
    expect(textOf(await area())).toBe("machine:\n  sysctls:\n    a: b\n");
    failing = { "/machines/mc-2": 404 };
    await machinesChanged();
    expect(await screen.findByText(/^The hub no longer has this machine: /)).toBeTruthy();
    expect(textOf(await area())).toBe("machine:\n  sysctls:\n    a: b\n");
  });
});

describe("Patch this machine", () => {
  it("opens with p on the machine's own layer; on an observed cluster it saves only", async () => {
    hub();
    show("/machines/mc-2");
    await screen.findByRole("button", { name: /Patch this machine/ });
    fireEvent.keyDown(document.body, { key: "p" });
    const dialog = await screen.findByRole("dialog", { name: "Patch alpha-w-001" });
    expect(screen.getAllByTestId("where").at(-1)?.textContent).toBe("/machines/mc-2/patches?patch");
    const a = await area();
    await waitFor(() => expect(textOf(a)).toBe("# ly-m\nmachine: {}\n"));
    expect(dialog.textContent).not.toMatch(/[Aa]ppl/);
    typeText(a, "machine:\n  install: {}\n");
    fireEvent.click(within(dialog).getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect([sent[0]?.method, sent[0]?.path, sent[0]?.headers.get("If-Match")]).toEqual(["PUT", `${api}/clusters/cl-a/intent/layers/ly-m`, '"le-ly-m"']);
    expect(sent[0]?.body).toEqual({ target: { kind: "machine", machineId: "mc-2" }, patches: "machine:\n  install: {}\n", position: 0 });
  });

  it("on a manage cluster saves a new machine layer and applies the version it made to that machine alone", async () => {
    cluster = manage;
    layers = allLayers.filter((l) => l.id !== "ly-m");
    hub();
    show("/machines/mc-2/patches?patch");
    const dialog = await screen.findByRole("dialog", { name: "Patch alpha-w-001" });
    typeText(await area(), "machine:\n  install: {}\n");
    const go = within(dialog).getByRole("button", { name: "Save and apply to alpha-w-001" });
    await waitFor(() => expect((go as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(go);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect([sent[0]?.method, sent[0]?.path]).toEqual(["POST", `${api}/clusters/cl-a/intent/layers`]);
    expect(sent[0]?.body).toEqual({ target: { kind: "machine", machineId: "mc-2" }, patches: "machine:\n  install: {}\n", position: 0 });
    expect(sent[1]?.path).toBe(`${api}/clusters/cl-a/apply-requests`);
    expect(sent[1]?.body).toEqual({ intentVersion: 5, machineIds: ["mc-2"] });
    await waitFor(() => expect(screen.getAllByTestId("where")[0]?.textContent).toBe("/clusters/cl-a/intent/requests/ar-1"));
  });

  it("saves and applies a machine's settings that hold a value kept on the machine: it is checked as settings", async () => {
    cluster = manage;
    form = "settings";
    hub();
    show("/machines/mc-2/patches?patch");
    const dialog = await screen.findByRole("dialog", { name: "Patch alpha-w-001" });
    const text = "machine:\n  registries: {config: {r.example: {auth: {password: !kept}}}}\n";
    typeText(await area(), text);
    // Past the delay after which a text is sent to the check.
    await act(() => new Promise((r) => setTimeout(r, 700)));
    const go = within(dialog).getByRole("button", { name: "Save and apply to alpha-w-001" }) as HTMLButtonElement;
    expect(go.disabled).toBe(false);
    expect(dialog.textContent).not.toMatch(/The hub finds|would be refused/);
    fireEvent.click(go);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect((sent[0]?.body as { patches: string }).patches).toBe(text);
    expect(sent[1]?.body).toEqual({ intentVersion: 5, machineIds: ["mc-2"] });
    expect(validations.map((v) => v.body)).toEqual(Array(validations.length).fill({ patches: text, target: { kind: "machine", machineId: "mc-2" }, form: "settings" }));
    expect(validations.length).toBeGreaterThan(0);
  });

  it("shows the hub's problems at their lines, keeps Save and holds the apply while there are errors", async () => {
    cluster = manage;
    validation = { lines: [{ line: "1.14", validated: true, problems: [{ line: 2, document: "v1alpha1", path: "machine.kubelet.nodeIp", severity: "error", kind: "unknownField", message: "unknown field nodeIp", hint: "nodeIP" }] }] };
    hub();
    show("/machines/mc-2/patches?patch");
    const dialog = await screen.findByRole("dialog", { name: "Patch alpha-w-001" });
    typeText(await area(), "machine:\n  kubelet: {nodeIp: x}\n");
    await within(dialog).findByText("unknown field nodeIp");
    expect(within(dialog).getByRole("button", { name: "Go to line 2" })).toBeTruthy();
    expect(within(dialog).getByText("nodeIP")).toBeTruthy();
    expect(marksOf(await area())).toEqual(["2:crit"]);
    expect((within(dialog).getByRole("button", { name: "Save and apply to alpha-w-001" }) as HTMLButtonElement).disabled).toBe(true);
    expect(within(dialog).getByText(/The hub finds 1 error/)).toBeTruthy();
    const save = within(dialog).getByRole("button", { name: /^Save only/ }) as HTMLButtonElement;
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.method).toBe("PUT");
  });
});

describe("the validation while typing", () => {
  it("asks once a moment after the last key, and calls off the call for a text that changed", async () => {
    vi.useFakeTimers();
    hub();
    const client = new QueryClient();
    const wrap = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { rerender, result } = renderHook(({ text }: { text: string }) => useValidation("cl-a", text), { wrapper: wrap, initialProps: { text: "a: 1\n" } });
    rerender({ text: "a: 12\n" });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    rerender({ text: "a: 123\n" });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(499);
    });
    expect(validations).toHaveLength(0);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(validations.map((v) => (v.body as { patches: string }).patches)).toEqual(["a: 123\n"]);
    // A new text while that call is out calls it off.
    rerender({ text: "a: 1234\n" });
    expect(validations[0]?.signal?.aborted).toBe(true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    expect(validations).toHaveLength(2);
    expect(result.current.v.state).toBe("done");
  });
});
