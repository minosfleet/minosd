// A cluster's intent in the console: the tab's rows and folds, the edit
// mode's save with If-Match, what a refused save shows (the refused parts by
// line, path and reason, and nothing else), a save over a newer version, the
// item in the summary's "Needs attention", and the block on a machine's page.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { marksOf, selectedLine, textOf, typeText } from "../test/editor";

import ClusterIntent from "./ClusterIntent";
import ClusterIntentEdit from "./ClusterIntentEdit";
import ClusterMachines from "./ClusterMachines";
import ClusterSummary from "./ClusterSummary";
import MachineDetail from "./MachineDetail";
import { choose, offered } from "../test/choice";
import { json, unasked } from "../test/answers";
import { anotherHub } from "../test/contract";

const api = "/api/v1alpha1";
const now = "2026-11-25T10:00:00Z";

const cluster = {
  id: "cl-a",
  name: "alpha",
  labels: {},
  etag: "1",
  createdAt: now,
  leadBy: "hub", attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
  observed: {
    observedAt: now,
    talosVersions: ["v1.14.5"],
    kubernetesVersion: "v1.35.1",
    health: "healthy",
    machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 },
    // As the hub counts the reports below: alpha-w-001 has an invalid path.
    intent: { matches: 2, differs: 0, absent: 0, invalid: 1, notCompared: 0, cannotCompare: 0, changedOnMachine: 0, notImported: 0, version: 4, comparedAt: now },
  },
};
const machine = { id: "mc-2", clusterId: "cl-a", hostname: "alpha-w-001", addresses: [], role: "worker", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } };

const intent = {
  id: "in-1",
  clusterId: "cl-a",
  patches: "machine:\n  time:\n    servers: [time.example]\n",
  version: 4,
  digest: `sha256:${"0".repeat(64)}`,
  savedBy: { kind: "user", id: "us-1" },
  savedAt: now,
  createdAt: now,
  etag: "e-4",
};
const sum = (position: number, path: string, c: Partial<Record<"matches" | "differs" | "absent" | "invalid" | "notCompared", number>>, document = "v1alpha1") => ({
  position, document, path, matches: 0, differs: 0, absent: 0, invalid: 0, notCompared: 0, ...c,
});
const paths = [
  sum(1, "machine.time.servers", { matches: 3 }),
  sum(2, "machine.network.nameservers", { matches: 2, differs: 1 }),
  sum(3, "extraArgs.rotate-server-certificates", { matches: 2, invalid: 1 }, "KubeletConfig"),
];
const report = (id: string, host: string, states: string[], comparison = "current") => ({
  machineId: id,
  clusterId: "cl-a",
  hostname: host,
  comparison,
  intentVersion: 4,
  intentDigest: intent.digest,
  talosVersion: "v1.14.5",
  reportedAt: now,
  paths: paths.map((p, i) => ({ document: p.document, path: p.path, state: states[i], ...(states[i] === "invalid" ? { message: "KubeletConfig: extraArgs is also set in machine.kubelet.extraArgs" } : {}) })),
});
const baseReports = [
  report("mc-1", "alpha-cp-1", ["matches", "matches", "matches"]),
  report("mc-2", "alpha-w-001", ["matches", "differs", "invalid"]),
  report("mc-3", "alpha-w-002", ["matches", "matches", "matches"]),
];
let reports = baseReports;
/** The machine ids of each read of the reports; empty: every machine. */
let reportsAsked: string[][] = [];
/** The machines of the cluster's list. */
const listed = [
  { ...machine, id: "mc-1", hostname: "alpha-cp-1", role: "controlplane" },
  machine,
  { ...machine, id: "mc-3", hostname: "alpha-w-002" },
  { ...machine, id: "mc-4", hostname: "alpha-w-003" },
];

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}
let sent: Sent[] = [];
let declared: object | null = intent;
/** A save the hub takes: a first one is created. */
const taken = (s: Sent) => json(s.method === "POST" && s.path.endsWith("/intent") ? 201 : 200, intent);
let answer: (s: Sent) => Response = taken;
/** The paths the stand-in lists, paged by pageSize and a cursor that is the index of the next one. */
let allPaths: ReturnType<typeof sum>[] = paths;
/** Reads of the intent and of its paths fail (500) while set. */
let readsFail = false;
/** The status a read answers with instead of its body, by its path after the API's prefix. */
let failing: Record<string, number> = {};
const noProblems = { lines: [{ line: "1.14", validated: true, problems: [] as unknown[] }] };
/** What the stand-in's validation answers. */
let validated: unknown = noProblems;
/** How many times the editor asked the hub to validate a text. */
/** The texts sent to the check, as they were asked. */
interface AskedText {
  patches: string;
}
let asked: AskedText[] = [];
/** What the stand-in renders for mc-2; a number: that status. */
let rendered: unknown = { machineId: "mc-2", version: 4, text: "", fields: [], labelLayerIds: [] };
// The rendering of the whole configuration from an import, and the imports listed.
let renderedAll: unknown = 409;
let renderedFrom: string[] = [];
let imports: object[] = [];
/** The cluster's apply requests, newest first. */
let applies: object[] = [];
/** Who the stand-in says the caller is; undefined: a caller with no grant. */
let me: unknown;
/** The cluster's attachment as the stand-in returns it; undefined: connected. */
let attachment: unknown;


function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        // The editor's validation is advice beside the text: it is not one of the writes the tests count.
        if (u.pathname === `${api}/clusters/cl-a/intent/validation`) {
          asked.push(JSON.parse(String(init?.body)) as AskedText);
          return json(200, validated);
        }
        const s = { method, path: u.pathname, headers: new Headers(init?.headers), body: init?.body ? JSON.parse(String(init.body)) : undefined };
        sent.push(s);
        return answer(s);
      }
      const fails = failing[u.pathname.slice(api.length)];
      if (fails) return json(fails, { title: "Failed", status: fails });
      switch (u.pathname) {
        case `${api}/clusters/cl-a`:
          {
            const c = declared ? cluster : { ...cluster, observed: { ...cluster.observed, intent: undefined } };
            return json(200, attachment ? { ...c, attachment } : c);
          }
        case `${api}/clusters/cl-a/intent`:
          if (readsFail) return json(500, { title: "Internal Server Error", status: 500 });
          return declared ? json(200, declared) : json(404, { title: "Not Found", status: 404, detail: "the cluster has no configuration" });
        case `${api}/clusters/cl-a/intent/paths`: {
          if (readsFail) return json(500, { title: "Internal Server Error", status: 500 });
          const want = u.searchParams.getAll("state");
          const items = declared ? allPaths.filter((p) => !want.length || want.some((s) => (p as Record<string, unknown>)[s] !== 0)) : [];
          const from = Number(u.searchParams.get("cursor") ?? 0);
          const size = Number(u.searchParams.get("pageSize") ?? 50);
          const next = from + size < items.length ? String(from + size) : undefined;
          return json(200, { items: items.slice(from, from + size), ...(next ? { nextCursor: next } : {}) });
        }
        case `${api}/clusters/cl-a/intent/reports`: {
          const ids = u.searchParams.getAll("machineId");
          reportsAsked.push(ids);
          return json(200, { items: declared ? reports.filter((r) => !ids.length || ids.includes(r.machineId)) : [] });
        }
        case `${api}/clusters/cl-a/machines`:
          return json(200, { items: listed });
        case `${api}/clusters/cl-a/health`:
          return json(200, { clusterId: "cl-a", status: "healthy", conditions: [], etcdMembers: [] });
        case `${api}/clusters/cl-a/components`:
          return json(200, { clusterId: "cl-a", kubernetes: "read", talosNotRead: [], components: [] });
        case `${api}/me`:
          if (me) return json(200, me);
          break;
        case `${api}/machines/mc-2`:
          return json(200, machine);
        case `${api}/machines`:
          return json(200, { items: [machine] });
        case `${api}/clusters/cl-a/intent/machines/mc-2/rendering`: {
          const from = u.searchParams.get("configImport");
          renderedFrom.push(from ?? "");
          const r = from ? renderedAll : rendered;
          return typeof r === "number" ? json(r, { title: "Conflict", status: r, detail: "the import rendered version 3 and the intent is at version 4: import again" }) : json(200, r);
        }
        case `${api}/clusters/cl-a/apply-requests`:
          return json(200, { items: applies });
        case `${api}/clusters/cl-a/config-imports`:
          return json(200, { items: imports });
        case `${api}/machines/mc-2/intent-report`:
          return json(200, declared ? reports[1] : { ...reports[1], comparison: "none", paths: [] });
      }
      // A cluster keeps no description unless a test gives one.
      if (u.pathname.endsWith("/description")) return json(404, { title: "Not Found", status: 404, detail: "the cluster keeps no description" });
      return unasked(u.pathname);
    }),
  );
}

let client = new QueryClient();

function show(path: string) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/clusters/:id" element={<ClusterSummary />} />
          <Route path="/clusters/:id/intent" element={<ClusterIntent />} />
          <Route path="/clusters/:id/intent/edit" element={<ClusterIntentEdit />} />
          <Route path="/clusters/:id/machines" element={<ClusterMachines />} />
          <Route path="/machines/:id" element={<MachineDetail />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  sent = [];
  reportsAsked = [];
  declared = intent;
  answer = taken;
  allPaths = paths;
  readsFail = false;
  failing = {};
  validated = noProblems;
  me = undefined;
  attachment = undefined;
  asked = [];
  rendered = { machineId: "mc-2", version: 4, text: "", fields: [], labelLayerIds: [] };
  reports = baseReports;
  renderedAll = 409;
  renderedFrom = [];
  imports = [];
  applies = [];
});

describe("the Intent tab", () => {
  it("opens on the differences when a machine differs, on the settings when none does, and keeps the view in the address", async () => {
    hub();
    show("/clusters/cl-a/intent");
    const diffs = await screen.findByRole("link", { name: /^Diff/ });
    expect(diffs.getAttribute("aria-current")).toBe("page");
    expect(await screen.findByRole("table", { name: "Machines" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Machine configuration" }).getAttribute("href")).toBe("/clusters/cl-a/intent?view=machine");
    const settings = screen.getByRole("link", { name: "Patches" });
    expect(settings.getAttribute("href")).toBe("/clusters/cl-a/intent?view=settings");
    fireEvent.click(settings);
    await waitFor(() => expect(screen.getByRole("link", { name: "Patches" }).getAttribute("aria-current")).toBe("page"));
    expect(screen.queryByRole("table", { name: "Machines" })).toBeNull();
    cleanup();
    reports = reports.map((r) => ({ ...r, paths: r.paths.map((x) => ({ ...x, state: "matches" })) }));
    hub();
    show("/clusters/cl-a/intent");
    expect((await screen.findByRole("link", { name: "Patches" })).getAttribute("aria-current")).toBe("page");
  });

  it("has a row per path with its counts, shows first the rows that do not match, open, and the rest on Show all", async () => {
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findAllByText("machine.network.nameservers");
    let rows = [...container.querySelectorAll<HTMLDetailsElement>(".paths details.pr")];
    expect(rows.map((d) => d.open)).toEqual([true, true]);
    expect(rows[0]?.textContent).toContain("alpha-w-001");
    // The invalid row is open, so the agent's message shows under the path, with the node.
    expect(rows[1]?.querySelector(".msg")?.textContent).toContain("KubeletConfig: extraArgs");
    // The worst state of a node first: alpha-w-001 differs and is invalid.
    expect(screen.getByText(/^Version \d+ invalid on 1 of 3 machines/)).toBeTruthy();
    // Each count is named for a screen reader.
    expect(rows[0]?.querySelector("summary")?.textContent).toContain(", 1 changed");
    // The path that matches folds into one line, counted; Show all brings it, closed, and the address keeps it.
    expect(container.querySelector(".paths .more")?.textContent).toContain("1 in sync");
    expect(screen.getByRole("button", { name: /^Out of sync/ }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Show all" }));
    rows = [...container.querySelectorAll<HTMLDetailsElement>(".paths details.pr")];
    expect(rows.map((d) => d.open)).toEqual([false, true, true]);
    expect(screen.getByRole("button", { name: "All" }).getAttribute("aria-pressed")).toBe("true");
    expect(container.querySelector(".paths .more")).toBeNull();
    // The cluster observes: nothing of applying, one quiet line.
    expect(screen.getByRole("table", { name: "Details" }).textContent).not.toMatch(/Agent|Apply/);
    expect(within(screen.getByRole("table", { name: "Details" })).queryByRole("radio")).toBeNull();
  });

  it("shows a stored intent the hub now refuses as its refused part, with the reason and what to do", async () => {
    // As a hub built with a later Talos lists a field it now redacts.
    allPaths = [Object.assign(sum(1, "machine.network.hostname", { notCompared: 3 }), { refused: "redactedPath" })];
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findByText("Version 4 is invalid. Fix it before applying.");
    const rows = [...container.querySelectorAll<HTMLDetailsElement>(".paths details")];
    expect(rows).toHaveLength(1);
    expect(rows[0]?.querySelector("summary")?.textContent).toContain("machine.network.hostname");
    expect(rows[0]?.querySelector("summary")?.textContent).toContain("Secret fields are not allowed");
    expect(rows[0]?.textContent).toContain("Invalid field. Fix or remove it in the configuration.");
  });

  it("tells a viewer, whom the hub gives no text, that operators read it, and still names the base and its paths", async () => {
    // The hub's read for a viewer: the same intent without its text and digest.
    declared = { ...intent, patches: undefined, digest: undefined };
    me = { kind: "user", userId: "us-9", grants: [{ role: "viewer", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    const { container } = show("/clusters/cl-a/intent?view=settings");
    await screen.findAllByText("Requires the operator role");
    expect(container.textContent).not.toContain("time.example");
    expect(screen.getByText(/^3 fields$/)).toBeTruthy();
    expect(screen.queryByText("Empty")).toBeNull();
    expect(screen.queryByRole("link", { name: /^Edit/ })).toBeNull();
    // The paths and their states are the viewer's as before, under Differences.
    fireEvent.click(screen.getByRole("link", { name: /^Diff/ }));
    expect((await screen.findAllByText("machine.network.nameservers")).length).toBeGreaterThan(0);
  });

  it("says beside a machine that differs why it does: a change made on it outside minosd, and since when", async () => {
    const hourAgo = new Date(Date.now() - 61 * 60_000).toISOString();
    reports = baseReports.map((r) =>
      r.machineId === "mc-2" ? { ...r, paths: r.paths.map((x) => (x.state === "differs" ? { ...x, changedOnMachine: true, since: hourAgo } : x)) } : r,
    );
    hub();
    show("/clusters/cl-a/intent?view=differences");
    const rowOf = (path: string) => screen.getAllByText(path).map((e) => e.closest("details.pr")).find(Boolean) as HTMLElement;
    await waitFor(() => expect(rowOf("machine.network.nameservers")?.textContent).toContain("alpha-w-001 (changed outside minosd, 1h 1m ago)"));
    // A machine that is invalid on another path has no such word.
    expect(rowOf("extraArgs.rotate-server-certificates").textContent).not.toContain("changed outside minosd");
  });

  it("gives a viewer who opens the edit page the role it takes and the way back, and no editor or Delete", async () => {
    me = { kind: "user", userId: "us-9", grants: [{ role: "viewer", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    openEdit();
    expect(await screen.findByText("Requires the operator role")).toBeTruthy();
    expect(screen.getByRole("link", { name: "View configuration" }).getAttribute("href")).toBe("/clusters/cl-a/intent");
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("button", { name: /Delete|Declare|Save/ })).toBeNull();
  });

  it("shows the text to an operator", async () => {
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    show("/clusters/cl-a/intent?view=settings");
    await screen.findAllByText("machine.network.nameservers");
    expect(screen.queryByText(/Only operators and admins/)).toBeNull();
    // The text is in colour: one line is several elements.
    await waitFor(() => expect(document.body.textContent).toMatch(/servers: \[time.example\]/));
  });

  it("offers an empty editor and a replace with the etag for a stored text the hub refuses", async () => {
    // The read carries no text (JSON drops an undefined field), only the refused parts.
    declared = { ...intent, patches: undefined, refused: [{ line: 5, path: "machine.network.hostname", reason: "redactedPath" }] };
    hub();
    openEdit();
    const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
    await screen.findByText(/Version 4 is invalid and can't be shown/);
    expect(textOf(area)).toBe("");
    typeText(area, "machine:\n  time:\n    servers: [b.example]\n");
    save(5);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect([sent[0]?.method, sent[0]?.headers.get("If-Match")]).toEqual(["PUT", '"e-4"']);
  });

  it("says nothing is declared and nothing compared when the cluster has no intent", async () => {
    declared = null;
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    show("/clusters/cl-a/intent");
    await screen.findByText("No configuration yet");
    expect(screen.getByRole("link", { name: "Create manually" }).getAttribute("href")).toBe("/clusters/cl-a/intent/edit");
    // This agent did not say that it reads imports: the page says what to do.
    expect(screen.getByText(/Import requires a newer agent/)).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Import configuration" })).toBeNull();
  });

  it("offers no start before the cluster has joined: there is nothing to read and no Talos version to differ from", async () => {
    declared = null;
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    attachment = { ...cluster.attachment, state: "pending", configImport: undefined };
    hub();
    show("/clusters/cl-a/intent");
    await screen.findByText(/Available after the agent connects/);
    expect(screen.queryByRole("link", { name: "Create manually" })).toBeNull();
  });

  it("starts from an import where the owner allows it, and names the other ways where not", async () => {
    declared = null;
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    attachment = { ...cluster.attachment, configImport: "allowed" };
    hub();
    const { unmount } = show("/clusters/cl-a/intent");
    expect((await screen.findByRole("link", { name: "Import configuration" })).getAttribute("href")).toBe("/clusters/cl-a/intent/config-import");
    unmount();
    attachment = { ...cluster.attachment, configImport: "forbidden" };
    show("/clusters/cl-a/intent");
    await screen.findByText("minosctl config push");
    expect(screen.queryByRole("link", { name: "Import configuration" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Create manually" })).toBeNull();
  });
});

const operator = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };

/** The edit page, as an operator unless a test chose the caller. */
/** The edit's two steps: Review, then the save. */
function save(version: number) {
  fireEvent.click(screen.getByRole("button", { name: /^Review/ }));
  fireEvent.click(screen.getByRole("button", { name: new RegExp(`^Save as version ${version}\\b`) }));
}

/** Saves a declaration: with nothing declared the hub numbers the save, so the button promises no number. */
function saveNew() {
  fireEvent.click(screen.getByRole("button", { name: /^Review/ }));
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
}

function openEdit() {
  me ??= operator;
  show("/clusters/cl-a/intent/edit");
}

/** The edit mode, read and ready. */
async function editing() {
  hub();
  openEdit();
  const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
  await waitFor(() => expect(textOf(area)).toBe(intent.patches));
  return area;
}

// The review: a detached cluster's Configuration said "live" and, in
// green, "Matches on 2 nodes" for a comparison an hour and a half old.
describe("the Intent tab when a read fails", () => {
  it("says the comparison was not read, not that nothing reaches a machine", async () => {
    failing = { "/clusters/cl-a/intent/reports": 503 };
    hub();
    show("/clusters/cl-a/intent?view=differences");
    expect(await screen.findByText("Couldn't load sync status")).toBeTruthy();
    expect(screen.queryByText("This configuration applies to no machines")).toBeNull();
    const table = await screen.findByRole("table", { name: "Machines" });
    const row = within(table).getByText("alpha-w-001").closest("tr");
    expect(row?.textContent).toContain("Unknown");
  });

  it("says the machines were not read, not that there are none", async () => {
    failing = { "/machines": 503 };
    hub();
    show("/clusters/cl-a/intent?view=differences");
    const table = await screen.findByRole("table", { name: "Machines" });
    expect(table.textContent).toContain("Couldn't load");
    expect(screen.queryByText("0 machines")).toBeNull();
  });
});

describe("a machine with a path in a state this console does not know", () => {
  const newer = () => [baseReports[0]!, report("mc-2", "alpha-w-001", ["matches", "withheld", "matches"]), baseReports[2]!];

  it("is not counted as one that runs the version", async () => {
    anotherHub("a state of a path this console does not know", /\/paths\/\d\/state: must be equal/);
    reports = newer();
    hub();
    show("/clusters/cl-a/intent?view=differences");
    expect(await screen.findByText("Compared machines in sync with version 4")).toBeTruthy();
    expect(screen.queryByText("In sync with version 4")).toBeNull();
    const table = await screen.findByRole("table", { name: "Machines" });
    expect(within(table).getByText("alpha-w-001").closest("tr")?.textContent).toContain("Out of sync");
  });

  it("shows the agent's word for it in the cluster's machines", async () => {
    anotherHub("a state of a path this console does not know", /\/paths\/\d\/state: must be equal/);
    reports = newer();
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
    hub();
    show("/clusters/cl-a/machines");
    expect(await screen.findByText("Out of sync · 1 field")).toBeTruthy();
  });
});

describe("fields a machine's report counts and does not name", () => {
  // The agent of a cluster that forbids config imports says how many fields only the machine holds, and none of them.
  const three = () => baseReports.map((r) => ({ ...r, paths: r.paths.map((p) => ({ document: p.document, path: p.path, state: "matches" })), ...(r.machineId === "mc-2" ? { unnamedExtra: 3 } : {}) }));

  it("are counted in the machine's row, which never says it matches", async () => {
    reports = three();
    hub();
    show("/clusters/cl-a/intent?view=differences");
    const table = await screen.findByRole("table", { name: "Machines" });
    const row = within(table).getByText("alpha-w-001").closest("tr");
    expect(row?.textContent).toContain("3");
    expect(row?.textContent).not.toContain("matches");
  });
});

describe("the Intent tab of a cluster whose agent is away", () => {
  for (const state of ["detached", "disconnected"] as const) {
    it(`says the comparison is the last one, when it was, and that the cluster is ${state}`, async () => {
      hub();
      attachment = { state, mode: "observe", attachedAt: now, lastSeenAt: now };
      show("/clusters/cl-a/intent");
      const band = await screen.findByText(/at last comparison/);
      expect(band.textContent).toMatch(/^Version \d+ invalid on 1 of 3 machines at last comparison/);
      // Each path's counts stay, grey: none of them is said in green or red.
      for (const b of screen.getAllByText(/^(Invalid|Out of sync|In sync) on/)) {
        expect(b.className).toContain("off");
      }
      expect(screen.getByText(/Last compared 2026-11-25 10:00 UTC/)).toBeTruthy();
      const strip = screen.getByText(state === "detached" ? "Detached" : "Agent disconnected");
      expect(strip.closest("p")?.textContent).toContain("last seen 2026-11-25 10:00 UTC");
    });
  }

  it("says the comparison as current while the agent reports", async () => {
    hub();
    show("/clusters/cl-a/intent");
    await screen.findAllByText(/^Invalid on/);
    expect(screen.queryByText(/at last comparison/)).toBeNull();
    expect(screen.queryByText(/last updated/)).toBeNull();
  });
});

describe("the edit mode", () => {
  it("saves with the etag it read in If-Match", async () => {
    const area = await editing();
    typeText(area, "machine:\n  time:\n    servers: [b.example]\n");
    save(5);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect([sent[0]?.method, sent[0]?.path, sent[0]?.headers.get("If-Match")]).toEqual(["PUT", `${api}/clusters/cl-a/intent`, '"e-4"']);
    expect(sent[0]?.body).toEqual({ patches: "machine:\n  time:\n    servers: [b.example]\n" });
  });

  it("says before a save, and before a delete, that it stops the apply that runs; nothing of one that ended", async () => {
    const run = { id: "ar-7", clusterId: "cl-a", intentVersion: 4, state: "running", cancelRequested: false, acknowledgedWarnings: [], requestedBy: { kind: "user", id: "us-1" }, createdAt: now, updatedAt: now, machines: [] };
    applies = [run];
    const area = await editing();
    expect(screen.queryByText("Applying version 4")).toBeNull();
    typeText(area, "machine:\n  time:\n    servers: [b.example]\n");
    fireEvent.click(screen.getByRole("button", { name: /^Review/ }));
    expect(await screen.findByText("Applying version 4")).toBeTruthy();
    expect(screen.getByText(/^Saving stops this apply\. Machines already updated stay on version 4\./)).toBeTruthy();
    expect(screen.getByRole("link", { name: "View apply" }).getAttribute("href")).toBe("/clusters/cl-a/intent/requests/ar-7");
    applies = [{ ...run, state: "done", endedAt: now }];
    await client.invalidateQueries();
    await waitFor(() => expect(screen.queryByText("Applying version 4")).toBeNull());
    applies = [run];
    await client.invalidateQueries();
    await screen.findByText("Applying version 4");
    fireEvent.click(screen.getByRole("button", { name: /^Edit|^Back/ }));
    fireEvent.click(screen.getByRole("button", { name: /^Delete…/ }));
    expect(await screen.findByText(/^Deleting stops this apply\./)).toBeTruthy();
  });

  it("declares a new intent with an Idempotency-Key and no If-Match", async () => {
    declared = null;
    hub();
    openEdit();
    const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
    typeText(area, "machine:\n  sysctls: {a: \"1\"}\n");
    // Ctrl Enter reviews; nothing is sent before the save.
    fireEvent.keyDown(area, { key: "Enter", ctrlKey: true });
    expect(screen.getByRole("list", { name: "Steps of the change" }).querySelector("[aria-current=step]")?.textContent).toBe("Review");
    expect(sent).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect([sent[0]?.method, sent[0]?.headers.get("If-Match"), Boolean(sent[0]?.headers.get("Idempotency-Key"))]).toEqual(["POST", null, true]);
    // Settings alone start: a difference from Talos's defaults of the version the cluster runs.
    expect(sent[0]?.body).toEqual({ patches: "machine:\n  sysctls: {a: \"1\"}\n", contract: "1.14" });
  });

  it("starts settings against another version's defaults on the person's choice, and offers no apply", async () => {
    declared = null;
    attachment = { ...cluster.attachment, mode: "manage" };
    hub();
    openEdit();
    const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
    expect(screen.getByText("No imported machines yet")).toBeTruthy();
    const from = screen.getByRole("combobox", { name: "Talos defaults version" });
    expect(offered(from)).toEqual(["1.14 (running)", "1.13", "1.12"]);
    choose(from, "1.13");
    typeText(area, "x: 1\n");
    fireEvent.click(screen.getByRole("button", { name: /^Review/ }));
    expect(screen.queryByRole("button", { name: /apply/i })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({ patches: "x: 1\n", contract: "1.13" });
  });

  it("shows a refused save as its parts, by line, path and reason, and nothing else of the answer", async () => {
    anotherHub("a reason and fields this console does not know", /422\/(extra|refused\/0\/value|refused\/2\/reason): must/);
    const echo = "ECHO-of-the-text";
    answer = () =>
      json(422, {
        title: "Unprocessable Entity",
        status: 422,
        detail: `refused near ${echo}`,
        refused: [
          { line: 18, path: "cluster.secretboxEncryptionSecret", reason: "redactedPath", value: echo },
          { line: 24, reason: "keyMaterial" },
          { line: 30, path: "x", reason: "aReasonFromANewerHub" },
        ],
        extra: echo,
      });
    const area = await editing();
    typeText(area, "cluster:\n" + Array.from({ length: 30 }, (_, i) => `  x${i}: 1\n`).join(""));
    save(5);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Couldn't save: 3 errors");
    const rows = within(screen.getByRole("table", { name: "Errors" })).getAllByRole("row").slice(1);
    expect(rows.map((r) => [...r.querySelectorAll("td")].map((td) => td.textContent))).toEqual([
      ["18", "cluster.secretboxEncryptionSecret", "Secret fields are not allowed. Set them with talosctl."],
      ["24", "—", "Private keys are not allowed. Set them with talosctl."],
      ["30", "x", "Invalid (aReasonFromANewerHub)."],
    ]);
    expect(document.body.textContent).not.toContain(echo);
    // A line number moves the caret to that line of the text.
    fireEvent.click(screen.getByRole("button", { name: "Go to line 18" }));
    // (The focus moves in a browser; jsdom does not focus an editable element: the e2e test sees it.)
    expect(selectedLine(area)).toBe(18);
  });

  it("says another version was saved meanwhile on 412, keeps the text, and loads the new one only when asked", async () => {
    answer = () => json(412, { title: "Precondition Failed", status: 412, detail: "If-Match does not match" });
    const area = await editing();
    typeText(area, "mine\n");
    save(5);
    expect((await screen.findByRole("alert")).textContent).toContain("a newer version exists");
    expect(textOf(area)).toBe("mine\n");
    declared = { ...intent, version: 5, etag: "e-5", patches: "theirs\n" };
    fireEvent.click(screen.getByRole("button", { name: "load the latest version" }));
    await waitFor(() => expect(textOf(area)).toBe("theirs\n"));
    expect(screen.getByRole("heading", { name: "Version 6" })).toBeTruthy();
  });
});

describe("deleting the configuration from the edit mode", () => {
  const del = async () => {
    fireEvent.click(screen.getByRole("button", { name: /^Delete…/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete configuration" }));
    await waitFor(() => expect(sent).toHaveLength(1));
  };

  it("deletes the version it read: the etag goes in If-Match", async () => {
    answer = () => json(204, null);
    await editing();
    await del();
    expect([sent[0]?.method, sent[0]?.path, sent[0]?.headers.get("If-Match")]).toEqual(["DELETE", `${api}/clusters/cl-a/intent`, '"e-4"']);
  });

  it("says nothing was deleted on 412, and keeps the page and the text", async () => {
    answer = () => json(412, { title: "Precondition Failed", status: 412, detail: "If-Match does not match" });
    const area = await editing();
    typeText(area, "mine\n");
    await del();
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Couldn't delete:"));
    expect(screen.queryByRole("button", { name: "Delete configuration" })).toBeNull();
    expect(textOf(area)).toBe("mine\n");
  });
});

describe("the Intent tab's paths, by document", () => {
  it("groups the paths by document, opens a document with a path that does not match, and folds the documents that match", async () => {
    allPaths = [
      sum(1, "machine.time.servers", { matches: 3 }),
      sum(2, "hostDNS.forwardKubeDNSToHost", { matches: 2, differs: 1 }, "ResolverConfig"),
      sum(3, "hostDNS.enabled", { matches: 3 }, "ResolverConfig"),
      sum(4, "enabled", { matches: 3 }, "TimeSyncConfig"),
    ];
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findByText("hostDNS.forwardKubeDNSToHost");
    let groups = [...container.querySelectorAll<HTMLDetailsElement>(".paths details.docg")];
    expect(groups.map((g) => [g.querySelector("summary .mono")?.textContent, g.open, g.querySelectorAll("details.pr").length])).toEqual([["ResolverConfig", true, 1]]);
    expect(groups[0]?.querySelector("summary")?.textContent).toContain("1 out of sync");
    expect(container.querySelector(".paths .more")?.textContent).toContain("3 in sync");
    fireEvent.click(screen.getByRole("button", { name: "Show all" }));
    groups = [...container.querySelectorAll<HTMLDetailsElement>(".paths details.docg")];
    expect(groups.map((g) => [g.querySelector("summary .mono")?.textContent, g.open, g.querySelectorAll("details.pr").length])).toEqual([
      ["v1alpha1", false, 1],
      ["ResolverConfig", true, 2],
      ["TimeSyncConfig", false, 1],
    ]);
    // Declared counts the documents; their names are one click away.
    const docs = within(screen.getByRole("table", { name: "Details" })).getByText("3");
    expect(docs.closest("details")?.textContent).toContain("v1alpha1, ResolverConfig, TimeSyncConfig");
  });
});

describe("the Intent tab, past one page", () => {
  it("reads every page of paths, up to the contract's 1,000", async () => {
    allPaths = Array.from({ length: 250 }, (_, i) => sum(i + 1, `machine.sysctls.k${i + 1}`, { matches: 3 }));
    allPaths[249] = sum(250, "machine.sysctls.k250", { matches: 2, differs: 1 });
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findAllByText("machine.sysctls.k250");
    expect(container.querySelector("#ip-h .pill")?.textContent).toBe("250");
    expect(container.querySelectorAll(".paths details.pr")).toHaveLength(1);
    expect(container.querySelector(".paths .more")?.textContent).toContain("249 in sync");
    fireEvent.click(screen.getByRole("button", { name: "Show all" }));
    expect(container.querySelectorAll(".paths details.pr")).toHaveLength(250);
  });
});

describe("the edit mode, when a save does not go through", () => {
  it("says another version was saved on 409 to a declaration", async () => {
    declared = null;
    answer = () => json(409, { title: "Conflict", status: 409, detail: "the cluster has an intent" });
    hub();
    openEdit();
    const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
    typeText(area, "machine:\n  sysctls: {a: \"1\"}\n");
    saveNew();
    expect((await screen.findByRole("alert")).textContent).toContain("a newer version exists");
  });

  it("says the role does not allow it on 403", async () => {
    answer = () => json(403, { title: "Forbidden", status: 403, detail: "viewer" });
    const area = await editing();
    typeText(area, "x: 1\n");
    save(5);
    expect((await screen.findByRole("alert")).textContent).toContain("the operator role is required");
  });

  it("after a lost answer to a replace, says it may have gone through and offers the current version", async () => {
    answer = () => {
      throw new TypeError("network down");
    };
    const area = await editing();
    typeText(area, "x: 1\n");
    save(5);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Connection lost while saving.");
    expect(alert.textContent).not.toContain("Save again");
    expect(within(alert).getByRole("button", { name: "Load the latest version" })).toBeTruthy();
  });

  it("after a lost answer to a declaration, sends the same request again", async () => {
    declared = null;
    answer = () => {
      throw new TypeError("network down");
    };
    hub();
    openEdit();
    const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
    typeText(area, "x: 1\n");
    saveNew();
    expect((await screen.findByRole("alert")).textContent).toContain("Save again");
    saveNew();
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.headers.get("Idempotency-Key")).toBe(sent[0]?.headers.get("Idempotency-Key"));
  });

  it("keeps the text and the version when the current version cannot be read", async () => {
    answer = () => json(412, { title: "Precondition Failed", status: 412 });
    const area = await editing();
    typeText(area, "mine\n");
    save(5);
    await screen.findByRole("alert");
    readsFail = true;
    fireEvent.click(screen.getByRole("button", { name: "load the latest version" }));
    expect((await screen.findByRole("alert")).textContent).toContain("could not be loaded");
    expect(textOf(area)).toBe("mine\n");
    expect(screen.getByRole("heading", { name: "Version 5" })).toBeTruthy();
  });

  it("keeps the editor and its text when a read in the background fails", async () => {
    const area = await editing();
    typeText(area, "mine\n");
    readsFail = true;
    await act(() => client.invalidateQueries());
    await screen.findByText(/Your edits are not lost/);
    expect(textOf(screen.getByRole("textbox", { name: "Configuration YAML" }))).toBe("mine\n");
  });
});

describe("leaving the edit mode", () => {
  it("asks before Esc leaves unsaved text, and stays on Cancel", async () => {
    const area = await editing();
    typeText(area, "mine\n");
    area.blur();
    fireEvent.keyDown(document.body, { key: "Escape" });
    const dialog = await screen.findByRole("alertdialog", { name: "Leave without saving?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(textOf(screen.getByRole("textbox", { name: "Configuration YAML" }))).toBe("mine\n");
    fireEvent.click(screen.getByRole("link", { name: /Cancel/ }));
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Leave" }));
    await screen.findByRole("heading", { name: /^Fields/ });
  });

  it("leaves at once when nothing changed", async () => {
    await editing();
    fireEvent.keyDown(document.body, { key: "Escape" });
    await screen.findByRole("heading", { name: /^Fields/ });
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });
});

describe("elsewhere in the console", () => {
  it("puts one band on the overview when a node cannot take the intent, linking to the configuration", async () => {
    hub();
    show("/clusters/cl-a");
    const link = await screen.findByRole("link", { name: "View configuration" });
    expect(link.getAttribute("href")).toBe("/clusters/cl-a/intent");
    expect(screen.getByText("Configuration invalid")).toBeTruthy();
    expect(screen.getByText(/The configuration is invalid for 1 machine/)).toBeTruthy();
  });

  it("puts no band of the intent on the overview without an intent", async () => {
    declared = null;
    hub();
    show("/clusters/cl-a");
    await screen.findByText("No issues");
    expect(screen.queryByText("Configuration invalid")).toBeNull();
    expect(screen.queryByText(/out of sync/i)).toBeNull();
  });

  it("shows a machine's report on its page, with the validation message of an invalid path", async () => {
    hub();
    show("/machines/mc-2");
    const block = await screen.findByRole("table", { name: "Fields on this machine" });
    const row = within(block).getByText("machine.network.nameservers").closest("tr") as HTMLElement;
    expect(row.textContent).toContain("Changed");
    expect(block.textContent).toContain("KubeletConfig: extraArgs is also set in machine.kubelet.extraArgs");
    await act(() => new Promise((r) => setTimeout(r, 10)));
  });

  it("says of a path only the machine holds, where no setting names it, that The next apply resets it to the Talos default", async () => {
    reports = baseReports.map((r, i) =>
      i === 1 ? { ...r, paths: [...r.paths, { document: "v1alpha1", path: "machine.features.hostDNS.forwardKubeDNSToHost", state: "extra", talosDefault: true }, { document: "v1alpha1", path: "machine.sysctls.x", state: "extra" }] } : r,
    );
    hub();
    show("/machines/mc-2");
    const block = await screen.findByRole("table", { name: "Fields on this machine" });
    const back = within(block).getByText("machine.features.hostDNS.forwardKubeDNSToHost").closest("tr") as HTMLElement;
    expect(back.textContent).toContain("The next apply resets it to the Talos default");
    const other = within(block).getByText("machine.sysctls.x").closest("tr") as HTMLElement;
    expect(other.textContent).not.toContain("Talos's default");
    await act(() => new Promise((r) => setTimeout(r, 10)));
  });

  it("says in the machine list how each machine stands against the intent, read for the machines listed only", async () => {
    reports = [...baseReports.slice(0, 2), { ...report("mc-3", "alpha-w-002", ["matches", "matches", "matches"]), comparison: "outdated", intentVersion: 3 }];
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
    hub();
    show("/clusters/cl-a/machines");
    const table = await screen.findByRole("table", { name: "Machines of alpha" });
    expect(await within(table).findByRole("columnheader", { name: /Configuration/ })).toBeTruthy();
    const cell = async (host: string) => {
      const row = await waitFor(() => {
        const r = [...table.querySelectorAll<HTMLElement>("tbody tr[data-index]")].find((x) => x.textContent?.includes(host));
        expect(r).toBeTruthy();
        return r as HTMLElement;
      });
      return waitFor(() => {
        expect(row.textContent).not.toContain("…");
        return row.textContent ?? "";
      });
    };
    expect(await cell("alpha-cp-1")).toContain("In sync");
    expect(await cell("alpha-w-001")).toContain("Invalid");
    expect(await cell("alpha-w-002")).toContain("Unknown · compared with version 3");
    // A machine the hub has no report for yet waits, and is never said to match.
    expect(within(table).getByText("alpha-w-003").closest("tr")?.textContent).not.toContain("version");
    expect(reportsAsked.length).toBeGreaterThan(0);
    for (const ids of reportsAsked) {
      expect(ids).toEqual(["mc-1", "mc-2", "mc-3", "mc-4"]);
    }
    vi.restoreAllMocks();
  });

  it("has no column of the configuration in the machine list of a cluster without an intent", async () => {
    declared = null;
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
    hub();
    show("/clusters/cl-a/machines");
    const table = await screen.findByRole("table", { name: "Machines of alpha" });
    await within(table).findByText("alpha-w-003");
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(within(table).queryByRole("columnheader", { name: /Configuration/ })).toBeNull();
    expect(reportsAsked).toEqual([]);
    vi.restoreAllMocks();
  });

  it("shows no block on a machine never compared", async () => {
    declared = null;
    hub();
    show("/machines/mc-2");
    await screen.findByText("Changes");
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(screen.queryByRole("link", { name: "Sync status" })).toBeNull();
  });
});

describe("Format and Rewrite in the editor", () => {
  const laidOut = "machine:\n  time:\n    servers: [\"time.example\"]\n";
  const formatted = (action: string, patches: string) => ({
    action,
    patches,
    changes: [{ kind: "layout", message: "indentation, quoting and document separators are set as Format sets them" }],
    refusals: [],
  });

  it("shows the hub's text against the editor's, and replaces it only on Replace the text; nothing is saved", async () => {
    const area = await editing();
    answer = (s) => json(200, formatted((s.body as { action: string }).action, laidOut));
    fireEvent.click(screen.getByRole("button", { name: /^Format/ }));
    const dialog = await screen.findByRole("dialog", { name: "Format" });
    await within(dialog).findByText(/indentation, quoting and document separators/);
    expect(within(dialog).getByLabelText("Diff").textContent).toContain('+    servers: ["time.example"]');
    expect(sent.map((s) => [s.method, s.path, (s.body as { action: string }).action])).toEqual([["POST", `${api}/clusters/cl-a/intent/format`, "layout"]]);
    expect(textOf(area)).toBe(intent.patches);

    fireEvent.click(within(dialog).getByRole("checkbox", { name: /Sort fields in Talos order/ }));
    await waitFor(() => expect((sent[1]?.body as { action: string } | undefined)?.action).toBe("schemaOrder"));

    fireEvent.click(await within(dialog).findByRole("button", { name: "Replace" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(textOf(area)).toBe(laidOut);
    expect(sent.filter((s) => !s.path.endsWith("/intent/format"))).toEqual([]);
  });

  it("opens with Alt Shift F from the text, and Cancel keeps the text", async () => {
    const area = await editing();
    answer = () => json(200, formatted("layout", laidOut));
    fireEvent.keyDown(area, { key: "F", code: "KeyF", altKey: true, shiftKey: true });
    const dialog = await screen.findByRole("dialog", { name: "Format" });
    await within(dialog).findByLabelText("Diff");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(textOf(area)).toBe(intent.patches);
  });

  it("says when there is nothing to change, and offers no replace", async () => {
    await editing();
    answer = () => json(200, { action: "layout", patches: intent.patches, changes: [], refusals: [] });
    fireEvent.click(screen.getByRole("button", { name: /^Format/ }));
    const dialog = await screen.findByRole("dialog", { name: "Format" });
    await within(dialog).findByText("No changes");
    expect(within(dialog).getByRole<HTMLButtonElement>("button", { name: "Replace" }).disabled).toBe(true);
  });

  it("offers Rewrite for the line the hub says a field moved on, and shows a refusal with its reason", async () => {
    validated = {
      lines: [
        {
          line: "1.14",
          validated: true,
          problems: [{ document: "v1alpha1", path: "machine.nodeLabels", line: 2, severity: "warning", kind: "moved", message: "moved", hint: "set it as labels of a KubeNodeConfig document" }],
        },
      ],
    };
    const area = await editing();
    typeText(area, "machine:\n  nodeLabels:\n    a: b\n");
    const rewrite = await screen.findByRole("button", { name: "Migrate to Talos 1.14 format" });
    answer = () =>
      json(200, {
        action: "rewrite",
        changes: [],
        refusals: [{ reason: "mixedLines", message: "the cluster's machines are on Talos 1.13 and 1.14" }],
      });
    fireEvent.click(rewrite);
    const dialog = await screen.findByRole("dialog", { name: /Migrate to Talos 1.14 format/ });
    await within(dialog).findByText(/the cluster's machines are on Talos 1.13 and 1.14/);
    expect(within(dialog).getByRole<HTMLButtonElement>("button", { name: "Replace" }).disabled).toBe(true);
    expect(sent.map((s) => (s.body as { action: string }).action)).toEqual(["rewrite"]);
  });

  it("shows a rewrite's moved fields and its validation, and replaces the text", async () => {
    validated = {
      lines: [{ line: "1.14", validated: true, problems: [{ path: "machine.nodeLabels", severity: "warning", kind: "moved", message: "moved" }] }],
    };
    const area = await editing();
    const next = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n";
    answer = () =>
      json(200, {
        action: "rewrite",
        patches: next,
        talosLine: "1.14",
        changes: [{ kind: "fieldMoved", path: "machine.nodeLabels", line: 2, message: "machine.nodeLabels moves to labels of the KubeNodeConfig document" }],
        refusals: [],
        validation: noProblems,
      });
    fireEvent.click(await screen.findByRole("button", { name: "Migrate to Talos 1.14 format" }));
    const dialog = await screen.findByRole("dialog", { name: "Migrate to Talos 1.14 format" });
    await within(dialog).findByText(/1 change; valid for Talos 1.14/);
    within(dialog).getByText(/Line 2: machine.nodeLabels moves to labels/);
    fireEvent.click(within(dialog).getByRole("button", { name: "Replace" }));
    await waitFor(() => expect(textOf(area)).toBe(next));
  });
});

describe("a machine the configuration does not cover", () => {
  it("names the machines that cannot be compared once for each reason, with the next step, and not one that is waited for", async () => {
    const none = (id: string, host: string, reason: string, since: string) => ({ ...report(id, host, []), comparison: "none", intentVersion: undefined, paths: [], notCompared: { reason, since } });
    const old = "2026-11-20T09:12:00Z";
    reports = [
      report("mc-1", "alpha-cp-1", ["matches", "matches", "matches"]),
      none("mc-2", "alpha-w-001", "reportRefused", old),
      none("mc-3", "alpha-w-002", "reportRefused", new Date().toISOString()),
      none("mc-4", "alpha-w-003", "notRead", new Date().toISOString()),
    ] as unknown as typeof baseReports;
    hub();
    show("/clusters/cl-a/intent?view=differences");
    expect(await screen.findByText("Can't compare 2 machines with version 4")).toBeTruthy();
    const line = screen.getByText("alpha-w-001, alpha-w-002").closest("p");
    expect(line?.textContent).toBe("alpha-w-001, alpha-w-002: the comparison result is invalid, since 2026-11-20 09:12 UTC. Update the agent. If it is up to date, revert the last configuration change. Agent");
    const table = await screen.findByRole("table", { name: "Machines" });
    expect(within(table).getByText("alpha-w-001").closest("tr")?.lastElementChild?.textContent).toBe("Unknown");
  });

  it("is every one after a start by hand: the page says so, and an operator reads them all at once", async () => {
    declared = { ...intent, machineIds: [] };
    attachment = { ...cluster.attachment, configImport: "allowed" };
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    const { unmount } = show("/clusters/cl-a/intent");
    await screen.findByText("No imported machines");
    // Said once: the first line's words for the same are left out.
    expect(screen.queryByText("This configuration applies to no machines")).toBeNull();
    expect(screen.getByRole("link", { name: "Import machines…" }).getAttribute("href")).toBe("/clusters/cl-a/intent/config-import?add=all");
    unmount();
    // Where that read cannot be asked for, the page says why and what is left.
    attachment = { ...cluster.attachment, configImport: "forbidden" };
    const no = show("/clusters/cl-a/intent");
    await screen.findByText(/Import is disabled/);
    expect(screen.queryByRole("link", { name: "Import machines…" })).toBeNull();
    no.unmount();
    attachment = { ...cluster.attachment, configImport: undefined };
    const old = show("/clusters/cl-a/intent");
    await screen.findByText(/Import requires a newer agent/);
    old.unmount();
    attachment = { ...cluster.attachment, configImport: "allowed" };
    declared = { ...declared, machineIds: ["mc-1"] };
    show("/clusters/cl-a/intent");
    await screen.findByRole("link", { name: /^Diff/ });
    expect(screen.queryByText(/No imported machines/)).toBeNull();
  });

  it("is said so with its import; not for those of a description", async () => {
    declared = { ...intent, machineIds: ["mc-1", "mc-3"] };
    attachment = { ...cluster.attachment, configImport: "allowed" };
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    const { unmount } = show("/clusters/cl-a/intent?view=differences");
    expect((await screen.findByRole("link", { name: "Import machine…" })).getAttribute("href")).toBe("/clusters/cl-a/intent/config-import?add=mc-2");
    unmount();
    declared = { ...declared, descriptionVersion: 3 };
    show("/clusters/cl-a/intent?view=differences");
    const row = within(await screen.findByRole("table", { name: "Machines" })).getByText("alpha-w-001").closest("tr");
    expect(row?.textContent).toContain("Not imported");
    expect(screen.queryByRole("link", { name: "Import machine…" })).toBeNull();
  });

  it("is said not in the configuration, counted apart, and an operator gets its import", async () => {
    declared = { ...intent, machineIds: ["mc-1", "mc-3"] };
    attachment = { ...cluster.attachment, configImport: "allowed" };
    me = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    hub();
    show("/clusters/cl-a/intent?view=differences");
    const table = await screen.findByRole("table", { name: "Machines" });
    const row = within(table).getByText("alpha-w-001").closest("tr");
    expect(row?.textContent).toContain("Not imported");
    expect(within(row as HTMLElement).getByRole("link", { name: "Import machine…" }).getAttribute("href")).toBe("/clusters/cl-a/intent/config-import?add=mc-2");
    // Its invalid path is not counted as an invalid node: Apply leaves it.
    expect(screen.getByText((_, e) => e?.tagName === "SPAN" && e.textContent === "1 not imported")).toBeTruthy();
    expect(screen.getByText((_, e) => e?.tagName === "B" && /^In sync with version \d+$/.test(e.textContent ?? ""))).toBeTruthy();
  });
});

describe("an intent of an old form", () => {
  const operator = { kind: "user", userId: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
  const old = { ...intent, oldForm: true, patches: "machine:\n  sysctls:\n    a: \"1\"\n" };

  it("is read-only: its text, Convert… to the import, Delete…, and nothing that edits, compares or applies", async () => {
    attachment = { ...cluster.attachment, mode: "manage", configImport: "allowed" };
    declared = old;
    me = operator;
    hub();
    show("/clusters/cl-a/intent");
    const alert = (await screen.findByText("This configuration is read-only")).closest(".alert") as HTMLElement;
    expect(alert.textContent).toContain("Version 4 uses an old format that can't be applied. The cluster keeps running.");
    expect(within(alert).getByRole("link", { name: "Convert…" }).getAttribute("href")).toBe("/clusters/cl-a/intent/config-import");
    expect(screen.getByRole("group", { name: "YAML of All machines" }).textContent).toContain("sysctls");
    expect(screen.queryByRole("link", { name: /^Edit/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add patch…" })).toBeNull();
    expect(screen.queryByRole("button", { name: /[Aa]pply/ })).toBeNull();
    expect(screen.queryByRole("navigation", { name: "Configuration views" })).toBeNull();
    // Its key opens no editor either.
    fireEvent.keyDown(document.body, { key: "e" });
    expect(screen.getByText("This configuration is read-only")).toBeTruthy();
    fireEvent.click(within(alert).getByRole("button", { name: "Delete…" }));
    expect(await screen.findByRole("alertdialog", { name: "Delete the configuration of alpha?" })).toBeTruthy();
  });

  it("converts nothing for a viewer, for a cluster with a description, or where the machines cannot be read, and says why", async () => {
    const viewer = { kind: "user", userId: "us-9", grants: [{ role: "viewer", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: now };
    for (const [who, over, configImport, words] of [
      [viewer, { patches: undefined }, "allowed", /Requires the operator role/],
      [operator, { descriptionVersion: 3 }, "allowed", /minosctl config convert/],
      [operator, {}, "forbidden", /Import is disabled/],
      [operator, {}, undefined, /Import requires a newer agent/],
    ] as const) {
      attachment = { ...cluster.attachment, configImport };
      declared = { ...old, ...over };
      me = who;
      hub();
      const { container, unmount } = show("/clusters/cl-a/intent");
      await screen.findByText("This configuration is read-only");
      expect(screen.queryByRole("link", { name: "Convert…" })).toBeNull();
      expect(container.innerHTML).toMatch(words);
      unmount();
    }
  });

  it("has no editor at its address: the page leads back", async () => {
    declared = old;
    me = operator;
    hub();
    openEdit();
    expect((await screen.findByRole("link", { name: "View configuration" })).getAttribute("href")).toBe("/clusters/cl-a/intent");
    expect(screen.queryByRole("textbox")).toBeNull();
  });
});

describe("a value the machine keeps", () => {
  const whole = { ...intent, patches: "version: v1alpha1\nmachine:\n  token: !kept\n  type: worker\n" };

  it("is a badge in the editor, its line marked, and the text is checked as any", async () => {
    declared = whole;
    hub();
    openEdit();
    const area = await screen.findByRole("textbox", { name: "Configuration YAML" });
    await waitFor(() => expect(textOf(area)).toBe(whole.patches));
    // The editor shows no result: the configuration's Machine configuration view does.
    expect(screen.queryByRole("heading", { name: "Machine" })).toBeNull();
    // Line 3 holds the kept token, and only it is marked.
    expect(marksOf(area)).toEqual(["3:kept"]);
    // The token is the badge, not the word.
    expect([...document.querySelectorAll(".cm-kept")].map((e) => e.textContent)).toEqual(["🔒 stored on the machine"]);
    typeText(area, `${whole.patches}  # more\n`);
    expect(await screen.findByText(/for Talos 1\.14$/)).toBeTruthy();
    expect(asked.at(-1)).toEqual({ patches: `${whole.patches}  # more\n` });
  });

  it("shows the result on a machine in the Machine configuration view, each line with the part that set it", async () => {
    declared = whole;
    rendered = {
      machineId: "mc-2",
      version: 4,
      text: "version: v1alpha1\nmachine:\n  token: !kept\n  type: worker\n",
      fields: [
        { document: "v1alpha1", path: "machine.token", kept: true, line: 3 },
        { document: "v1alpha1", path: "machine.type", kept: false, line: 4 },
      ],
      labelLayerIds: [],
    };
    me = operator;
    hub();
    show("/clusters/cl-a/intent?view=machine");
    expect(await screen.findByRole("heading", { name: "Machine" })).toBeTruthy();
    const result = await screen.findByRole("group", { name: "Configuration of alpha-w-001" });
    expect([...result.children].map((l) => l.querySelector(".note-at")?.textContent ?? "")).toEqual(["", "", "Stored on machine", "All machines"]);
    expect(result.textContent).toContain("🔒 stored on the machine");
    expect(screen.getByRole("link", { name: "Machine configuration" }).getAttribute("aria-current")).toBe("page");
  });

});

describe("the settings in the Machine configuration view", () => {
  const settings = { ...intent, patches: "machine:\n  sysctls:\n    a: \"1\"\n" };
  const only = {
    machineId: "mc-2",
    version: 4,
    text: "machine:\n  sysctls:\n    a: \"1\"\n",
    fields: [{ document: "v1alpha1", path: "machine.sysctls.a", kept: false, line: 3 }],
    labelLayerIds: [],
  };
  const everything = {
    machineId: "mc-2",
    version: 4,
    text: "version: v1alpha1\nmachine:\n  type: worker\n  token: !kept\n  sysctls:\n    a: \"1\"\n",
    fields: [
      { document: "v1alpha1", path: "machine.type", kept: false, line: 3, talosDefault: true },
      { document: "v1alpha1", path: "machine.token", kept: true, line: 4, talosDefault: true },
      { document: "v1alpha1", path: "machine.sysctls.a", kept: false, line: 6 },
    ],
    labelLayerIds: [],
  };
  const notes = (g: HTMLElement) => [...g.children].map((l) => l.querySelector(".note-at")?.textContent ?? "");

  it("shows what the settings set, and everything the machine gets from the newest ready import", async () => {
    declared = settings;
    rendered = only;
    renderedAll = everything;
    imports = [{ id: "ci-9", clusterId: "cl-a", state: "ready", machines: [], requestedBy: { kind: "user", id: "us-1" }, createdAt: now }];
    hub();
    me = operator;
    show("/clusters/cl-a/intent?view=machine");
    const result = await screen.findByRole("group", { name: "Configuration of alpha-w-001" });
    expect(notes(result)).toEqual(["", "", "All machines"]);
    expect(screen.getByRole("button", { name: "Configured" }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "All fields" }));
    await waitFor(() => expect(renderedFrom).toContain("ci-9"));
    const whole = await screen.findByRole("group", { name: "Configuration of alpha-w-001" });
    await waitFor(() => expect(notes(whole)).toEqual(["", "", "Talos default", "Stored on machine", "", "All machines"]));
  });

  it("asks for an import when there is none, and says the hub's reason when the import is of another version", async () => {
    declared = settings;
    rendered = only;
    hub();
    me = operator;
    show("/clusters/cl-a/intent?view=machine");
    await screen.findByRole("group", { name: "Configuration of alpha-w-001" });
    fireEvent.click(screen.getByRole("button", { name: "All fields" }));
    const link = await screen.findByRole("link", { name: "Import configuration…" });
    expect(link.getAttribute("href")).toBe("/clusters/cl-a/intent/config-import");
    expect(renderedFrom).not.toContain("ci-9");
    cleanup();
    imports = [{ id: "ci-9", clusterId: "cl-a", state: "ready", machines: [], requestedBy: { kind: "user", id: "us-1" }, createdAt: now }];
    hub();
    me = operator;
    show("/clusters/cl-a/intent?view=machine");
    await screen.findByRole("group", { name: "Configuration of alpha-w-001" });
    fireEvent.click(screen.getByRole("button", { name: "All fields" }));
    expect((await screen.findByText(/The import rendered version 3 and the intent is at version 4: import again\./)).textContent).toContain("import again");
    expect(screen.getByRole("link", { name: "Import configuration…" })).toBeTruthy();
  });
});
