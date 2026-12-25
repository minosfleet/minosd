// The Settings tab: what is shown of a value by its kind, "differs on N",
// the update hint for an older agent, nothing to change on an observe
// cluster, and the draft: each edit goes to the part that reaches the
// machines that have the value now, saved through the intent's own API.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { describedClusterType, intentTooLargeType } from "../api/fetcher";
import { draftPatch, editable, rowName, steps } from "../lib/settings";
import ClusterSettings from "./ClusterSettings";
import { choose, chosenOf } from "../test/choice";
import { json, someMachine, unasked } from "../test/answers";

const api = "/api/v1alpha1";
const now = "2026-11-29T10:00:00Z";
const observe = {
  id: "cl-a", name: "alpha", labels: {}, etag: "1", createdAt: now, apply: "onRequest",
  leadBy: "hub", attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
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

/** Three control planes and two workers; labels of the first ones, of one worker, of two machines of both roles. */
const fleet5 = [1, 2, 3].map((n) => someMachine({ id: `cp-${n}`, hostname: `alpha-cp-${n}`, role: "controlplane" })).concat([1, 2].map((n) => someMachine({ id: `w-${n}`, hostname: `alpha-w-${n}` })));
const held = (key: string, ids: string[], role?: string) => ({
  document: "v1alpha1", path: `machine.nodeLabels{=${key}}`, kind: "label", machines: ids.length, differs: 0, moreVariants: false, variants: [{ value: "a", machines: ids.length, machineIds: ids, role }],
});
const labels5 = {
  ...reported, machines: 5,
  sections: [{ name: "v1alpha1 machine.nodeLabels", settings: [held("lb.example/off", ["cp-1", "cp-2", "cp-3"], "controlplane"), held("disk", ["w-1"]), held("odd", ["cp-1", "w-2"]), { ...held("zone", []), machines: 5, variants: [{ value: "a", machines: 5, machineIds: [] }] }] }],
};

let shown: object = reported;
let machines: object[] = [someMachine({ id: "mc-2", hostname: "alpha-w-002" })];
/** The configuration's paths, as the hub lists them. */
/** A path the configuration has whatever a test adds: with none the console asks for no configuration. */
const somePath = { document: "v1alpha1", path: "machine.time.disabled", matches: 1, differs: 0, absent: 0, invalid: 0, notCompared: 0, position: 1 };
let intentPaths: object[] = [];
let oldForm = false;
let described = false;
/** The method and path of a write the hub does not answer. */
let failing = "";
let hasIntent = true;
/** The read of the settings fails (503) while set. */
let settingsFail = false;
let cluster: object = manage;
const intent = { id: "in-1", clusterId: "cl-a", savedBy: { kind: "user", id: "us-1" }, savedAt: now, createdAt: now };
const caller = (role: string) => ({ kind: "user", userId: "us-1", grants: [{ role, scope: "fleet", clusterIds: [] }], expiresAt: "2099-01-01T00:00:00Z" });
let me = caller("operator");
/** What the hub answers a save with instead of taking it. */
let refusal: { status: number; type?: string } | null = null;
/** The layers of the cluster's configuration, one answer per read; the last one stays. */
let layers: object[][] = [[]];
const writes: { method: string; path: string; body: string; ifMatch: string | null }[] = [];

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const path = new URL(String(url), location.origin).pathname;
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        if (refusal) return json(refusal.status, { title: "Refused", ...refusal });
        if (failing && path.endsWith(failing)) return json(503, { title: "Service Unavailable", status: 503 });
        writes.push({ method, path, body: String(init?.body ?? ""), ifMatch: new Headers(init?.headers).get("If-Match") });
        const layer = { id: "ly-cp", clusterId: "cl-a", target: { kind: "role", role: "controlplane" }, position: 0, savedBy: intent.savedBy, savedAt: now, etag: "l5", patches: "x" };
        if (path.includes("/layers")) return json(path.endsWith("/layers") ? 201 : 200, layer);
        return json(200, { ...intent, version: 5, etag: "e5", patches: "x" });
      }
      if (path === `${api}/me`) return json(200, me);
      if (path === `${api}/clusters/cl-a/intent/layers`) {
        // The page asks for one to know whether there is a configuration: the answers are for the review.
        const one = new URL(String(url), location.origin).searchParams.get("pageSize") === "1";
        return json(200, { items: layers.length > 1 && !one ? layers.shift() : layers[0] });
      }
      if (path === `${api}/clusters/cl-a`) return json(200, cluster);
      if (path === `${api}/clusters/cl-a/settings`) return settingsFail ? json(503, { title: "Service Unavailable", status: 503 }) : json(200, shown);
      if (path === `${api}/clusters/cl-a/intent` && !hasIntent) return json(404, { title: "Not Found", status: 404 });
      if (path === `${api}/clusters/cl-a/intent`) return json(200, { ...intent, version: 4, etag: "e4", patches: "machine:\n  time:\n    disabled: false\n", ...(oldForm && { oldForm }), ...(described && { descriptionVersion: 2 }) });
      if (path === `${api}/clusters/cl-a/machines`) return json(200, { items: machines });
      if (path === `${api}/clusters/cl-a/intent/paths`) return json(200, { items: hasIntent ? [somePath, ...intentPaths] : [] });
      return unasked(path);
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
          <Route path="/clusters/:id/settings" element={<><Link to="/elsewhere">elsewhere</Link><ClusterSettings /></>} />
          <Route path="/elsewhere" element={<p>another screen</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  shown = reported;
  machines = [someMachine({ id: "mc-2", hostname: "alpha-w-002" })];
  intentPaths = [];
  oldForm = false;
  described = false;
  failing = "";
  cluster = manage;
  writes.length = 0;
  hasIntent = true;
  settingsFail = false;
  me = caller("operator");
  refusal = null;
  layers = [[]];
});

/** Opens the label's field and types a value into it. */
async function typeLabel(value: string) {
  fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
  fireEvent.change(screen.getByLabelText("New value"), { target: { value } });
}

describe("a value that is not shown", () => {
  it("gives its place to the field while it is replaced: the cell has no room for both", async () => {
    hub();
    show();
    const cell = (await screen.findByText("Value hidden")).closest("tr") as HTMLElement;
    fireEvent.click(within(cell).getByRole("button", { name: "Replace" }));
    expect(screen.getByLabelText("New value")).toBeTruthy();
    expect(cell.textContent).not.toContain("not shown");
    fireEvent.keyDown(screen.getByLabelText("New value"), { key: "Escape" });
    expect(cell.textContent).toContain("Value hidden");
  });
});

describe("a save of the settings that the hub refuses", () => {
  it.each([
    [{ status: 403 }, "Couldn't save: your role doesn't allow this."],
    [{ status: 409 }, "Couldn't save: unexpected error (409)."],
    [{ status: 409, type: intentTooLargeType }, /^Couldn't save: the configuration with its patches exceeds 256 KiB\. .*\.$/],
    [{ status: 409, type: describedClusterType }, /^Couldn't save: .*\.$/],
    [{ status: 500 }, "Couldn't save: unexpected error (500)."],
  ])("with %o says why, and keeps the change", async (answer, words) => {
    refusal = answer;
    hub();
    show();
    await typeLabel("billing");
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("button", { name: "Review 1 change" }));
    fireEvent.click(await screen.findByRole("button", { name: "Save" }));
    const said = await waitFor(() => {
      const p = screen.getAllByRole("alert").find((x) => x.textContent?.startsWith("Couldn't save"));
      expect(p).toBeTruthy();
      return p?.textContent ?? "";
    });
    if (words instanceof RegExp) {
      expect(said).toMatch(words);
    } else {
      expect(said).toBe(words);
    }
    expect(screen.getByRole("button", { name: "Review 1 change" })).toBeTruthy();
    expect(screen.getByText("billing")).toBeTruthy();
  });

  it("says that the layer chosen is gone", async () => {
    layers = [[{ id: "ly-1", clusterId: "cl-a", savedBy: intent.savedBy, savedAt: now, target: { kind: "labels", labels: { disk: "nvme" } }, patches: "machine: {}\n", position: 1, etag: "l1" }], []];
    hub();
    show();
    await typeLabel("billing");
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("button", { name: "Review 1 change" }));
    choose(await screen.findByRole("combobox", { name: "Applies to" }), /nvme/);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Couldn't save: the selected patch was deleted. Select another one.")).toBeTruthy();
    expect(writes).toEqual([]);
  });
});

describe("where an edit goes", () => {
  /** Edits the label of a key and opens the review. */
  const edit = async (...keys: string[]) => {
    for (const key of keys) {
      const row = (await screen.findByText(key)).closest("tr") as HTMLElement;
      fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
      fireEvent.change(screen.getByLabelText("New value"), { target: { value: "b" } });
      fireEvent.click(screen.getByRole("button", { name: "Done" }));
    }
    fireEvent.click(screen.getByRole("button", { name: new RegExp(`^Review ${keys.length} change`) }));
    return screen.findAllByRole("combobox", { name: "Applies to" });
  };
  const chosen = chosenOf;
  const save = () => fireEvent.click(screen.getByRole("button", { name: "Save" }));
  const start = () => {
    shown = labels5;
    machines = fleet5;
    hub();
    show();
  };

  it("is the control planes alone when only they have the value, with a layer made for them", async () => {
    start();
    const [to] = await edit("lb.example/off");
    expect(chosen(to!)).toBe("Control planes (3) (current)");
    expect(screen.getByText("New patch")).toBeTruthy();
    expect(screen.queryByText(/Also adds this value/)).toBeNull();
    save();
    await waitFor(() => expect(writes).toHaveLength(1));
    expect([writes[0]?.method, writes[0]?.path]).toEqual(["POST", `${api}/clusters/cl-a/intent/layers`]);
    expect(JSON.parse(writes[0]?.body ?? "{}")).toEqual({ target: { kind: "role", role: "controlplane" }, patches: 'machine:\n  nodeLabels:\n    "lb.example/off": "b"\n', position: 0 });
    await waitFor(() => expect(screen.getByRole("button", { name: "Review 0 changes" })).toBeTruthy());
    // The review was closed by the save: the next edit does not open it.
    fireEvent.click(within(screen.getByText("zone").closest("tr") as HTMLElement).getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "c" } });
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByRole("region", { name: "Review" })).toBeNull();
  });

  // An apply is on its way: the control planes have the new value, the workers still the old one.
  const half = { ...held("tier", ["cp-1", "cp-2", "cp-3"], "controlplane"), machines: 5, differs: 2 };
  half.variants.push({ value: "old", machines: 2, machineIds: ["w-1", "w-2"], role: "worker" });
  const said = (layerId?: string) => ({ ...somePath, path: "machine.nodeLabels.tier", position: 2, ...(layerId && { layerId }) });
  const role = (r: string) => ({ id: `ly-${r}`, clusterId: "cl-a", savedBy: intent.savedBy, savedAt: now, target: { kind: "role", role: r }, patches: "machine: {}\n", position: 1, etag: "l1" });
  it.each([
    ["the part that gives the value to all, while an apply has reached some", [said()], [], "All machines (5) (current)"],
    ["the machines that have the value, when nothing gives it", [], [], "Control planes (3) (current)"],
    ["the machines that have the value, when two parts give one", [said(), said("ly-worker")], [role("worker")], "Control planes (3) (current)"],
    ["the machines that have the value, when the part that gives one does not reach them", [said("ly-worker")], [role("worker")], "Control planes (3) (current)"],
    // The control planes' value comes from a patch that replaces the whole map: the common part's never reaches them.
    ["the machines that have the value, when a part states the map it is in", [said(), { ...said("ly-controlplane"), path: "machine.nodeLabels" }], [role("controlplane")], "Control planes (3) (current)"],
    ["the machines that have the value, when a document of another kind has the path", [{ ...said(), document: "KubeNodeConfig" }], [], "Control planes (3) (current)"],
  ])("is %s", async (_, stated, there, want) => {
    shown = { ...labels5, sections: [{ name: "v1alpha1 machine.nodeLabels", settings: [half] }] };
    machines = fleet5;
    intentPaths = stated;
    layers = [there];
    hub();
    show();
    const [to] = await edit("tier");
    expect(chosen(to!)).toBe(want);
    // Whoever does not have the value yet is named.
    expect(screen.queryByText("Also adds this value to 2 machines: alpha-w-1, alpha-w-2") !== null).toBe(want.startsWith("All"));
    save();
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.path).toBe(`${api}/clusters/cl-a/intent/${want.startsWith("All") ? "edits" : there.some((l) => l.id === "ly-controlplane") ? "layers/ly-controlplane/edits" : "layers"}`);
  });

  it("is the role's part that gives the value, also in a cluster of that role alone", async () => {
    const some = { ...held("tier", ["cp-2", "cp-3"]), machines: 3, differs: 1 };
    some.variants.push({ value: "new", machines: 1, machineIds: ["cp-1"], role: undefined });
    shown = { ...labels5, machines: 3, sections: [{ name: "v1alpha1 machine.nodeLabels", settings: [some] }] };
    machines = fleet5.slice(0, 3);
    intentPaths = [said("ly-controlplane")];
    layers = [[role("controlplane")]];
    hub();
    show();
    const [to] = await edit("tier");
    expect(chosen(to!)).toBe("Control planes (3) (current)");
    save();
    await waitFor(() => expect(writes.map((w) => w.path)).toEqual([`${api}/clusters/cl-a/intent/layers/ly-controlplane/edits`]));
  });

  it("names the machines that would get the value for the first time", async () => {
    start();
    const [to] = await edit("lb.example/off");
    choose(to!, /^All machines/);
    expect(screen.getByText("Also adds this value to 2 machines: alpha-w-1, alpha-w-2")).toBeTruthy();
    save();
    await waitFor(() => expect(writes.map((w) => w.path)).toEqual([`${api}/clusters/cl-a/intent/edits`]));
  });

  it("is chosen by the person when no one part reaches just the machines that have it", async () => {
    start();
    const [to] = await edit("odd");
    expect(chosen(to!)).toBe("Select machines");
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
    choose(to!, /^Workers/);
    expect(screen.getByText("Also adds this value to 1 machine: alpha-w-1")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("is one save for each part, the widest first, into the layer that is there", async () => {
    layers = [[{ id: "ly-cp", clusterId: "cl-a", savedBy: intent.savedBy, savedAt: now, target: { kind: "role", role: "controlplane" }, patches: "machine: {}\n", position: 1, etag: "l1" }]];
    start();
    const to = await edit("disk", "lb.example/off", "zone");
    expect(to.map(chosen)).toEqual(["alpha-w-1 (current)", "Control planes (3) (current)", "All machines (5) (current)"]);
    save();
    await waitFor(() => expect(writes).toHaveLength(3));
    expect(writes.map((w) => [w.path, w.ifMatch])).toEqual([
      [`${api}/clusters/cl-a/intent/edits`, '"e4"'],
      [`${api}/clusters/cl-a/intent/layers/ly-cp/edits`, '"l1"'],
      [`${api}/clusters/cl-a/intent/layers`, null],
    ]);
    expect(JSON.parse(writes[2]?.body ?? "{}").target).toEqual({ kind: "machine", machineId: "w-1" });
  });

  it("keeps what was not saved, and says what was", async () => {
    failing = "/intent/layers";
    start();
    await edit("disk", "zone");
    save();
    expect(await screen.findByText("Saved for All machines (5). Couldn't save for alpha-w-1: unexpected error (503).")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Review 1 change" })).toBeTruthy();
    failing = "";
    save();
    await waitFor(() => expect(writes.map((w) => w.path)).toEqual([`${api}/clusters/cl-a/intent/edits`, `${api}/clusters/cl-a/intent/layers`]));
  });

  it("says where a narrower layer keeps its own value", async () => {
    layers = [[{ id: "ly-w1", clusterId: "cl-a", savedBy: intent.savedBy, savedAt: now, target: { kind: "machine", machineId: "w-1" }, patches: "machine: {}\n", position: 1, etag: "l1" }]];
    intentPaths = [{ position: 1, document: "v1alpha1", path: 'machine.nodeLabels."lb.example/off"', layerId: "ly-w1", matches: 1, differs: 0, absent: 0, invalid: 0, notCompared: 0 }];
    start();
    const [to] = await edit("lb.example/off");
    await waitFor(() => expect(screen.queryByText(/narrower layer/)).toBeNull());
    choose(to!, /^All machines/);
    expect(await screen.findByText("Overridden by patches: alpha-w-1")).toBeTruthy();
  });

  it("says which machines were not read", async () => {
    shown = { ...labels5, notRead: ["w-2"], machines: 4, sections: [{ name: "v1alpha1 machine.nodeLabels", settings: [held("disk", ["w-1"], "worker")] }] };
    machines = fleet5;
    hub();
    show();
    const [to] = await edit("disk");
    expect(chosen(to!)).toBe("Workers (2) (current)");
    expect(screen.getByText("May also change alpha-w-2 (current value unknown)")).toBeTruthy();
  });
});

describe("changes of the settings not saved yet", () => {
  it("are asked about before a link leaves the screen, kept or still being typed", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "billing" } });
    fireEvent.click(screen.getByText("elsewhere"));
    expect(await screen.findByRole("alertdialog", { name: "Leave without saving?" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByText("elsewhere"));
    fireEvent.click(await screen.findByRole("button", { name: "Leave" }));
    expect(await screen.findByText("another screen")).toBeTruthy();
  });

  it("are not asked about when nothing was typed", async () => {
    hub();
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    fireEvent.click(screen.getByText("elsewhere"));
    expect(await screen.findByText("another screen")).toBeTruthy();
  });
});

describe("the settings for a viewer", () => {
  it("offer no change, and say who makes one, on a cluster that is managed", async () => {
    me = caller("viewer");
    hub();
    show();
    await screen.findByText("payments");
    expect(await screen.findByText("Requires the operator role")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /edit|replace|review/i })).toBeNull();
    expect(screen.queryByText("Read-only")).toBeNull();
    expect(screen.getByText("On", { selector: ".tag" })).toBeTruthy();
    expect(screen.queryByText("Turn on management to edit")).toBeNull();
  });
});

describe("the settings tab", () => {
  it("shows a safe value, hides free text and secrets, and counts the machines that differ", async () => {
    hub();
    show();
    expect(await screen.findByText("payments")).toBeTruthy();
    expect(screen.getAllByText("Value hidden")).toHaveLength(1);
    expect(screen.getByText("Secret")).toBeTruthy();
    expect(screen.getByText(/1 with another value/)).toBeTruthy();
    // A secret Talos keeps is never edited here.
    expect(screen.getAllByRole("button", { name: /^(Edit|Replace)$/ })).toHaveLength(2);
  });

  it("keeps the draft and the value being typed when a later read fails, and says so", async () => {
    hub();
    show();
    await screen.findByText("payments");
    fireEvent.click(screen.getByRole("button", { name: "Replace" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "250" } });
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "billing" } });
    const read = () => act(async () => void (await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${api}/clusters`) })));
    settingsFail = true;
    await read();
    expect(await screen.findByText(/^Couldn't refresh\. Data may be out of date/)).toBeTruthy();
    expect((screen.getByLabelText("New value") as HTMLInputElement).value).toBe("billing");
    settingsFail = false;
    await read();
    await waitFor(() => expect(screen.queryByText(/Data may be out of date/)).toBeNull());
    expect((screen.getByLabelText("New value") as HTMLInputElement).value).toBe("billing");
    expect(screen.getByRole("button", { name: "Review 1 change" })).toBeTruthy();
  });

  it("says the agent must be updated when it sends none", async () => {
    shown = { ...reported, read: "notReported", machines: 0, sections: [] };
    hub();
    show();
    expect(await screen.findByText(/Update it/)).toBeTruthy();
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
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("button", { name: "Replace" }));
    fireEvent.change(screen.getByLabelText("New value"), { target: { value: "250" } });
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("button", { name: "Review 2 changes" }));
    // One value is on every machine, the other on two of three: both go to every machine by the person's choice.
    const to = await screen.findAllByRole("combobox", { name: "Applies to" });
    choose(to[1]!, /^All machines/);
    for (const patch of ['machine:\n  nodeLabels:\n    team: "billing"\n', 'machine:\n  kubelet:\n    extraArgs:\n      "max-pods": "250"\n']) {
      expect(screen.getByText((_, el) => el?.tagName === "PRE" && el.textContent === patch)).toBeTruthy();
    }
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
  it("offers no edit, and says to import first", async () => {
    hasIntent = false;
    hub();
    show();
    const link = await screen.findByRole("link", { name: "Import the configuration" });
    expect(link.getAttribute("href")).toBe("/clusters/cl-a/intent");
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(screen.getByText("payments")).toBeTruthy();
  });

  it("offers no edit of a configuration in an old form, and leads to where it is converted", async () => {
    oldForm = true;
    hub();
    show();
    const link = await screen.findByRole("link", { name: "Convert the configuration" });
    expect(link.getAttribute("href")).toBe("/clusters/cl-a/intent");
    expect(screen.getByText("payments")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^(Edit|Replace|Review)/ })).toBeNull();
  });

  it("offers no edit of a configuration that files hold", async () => {
    described = true;
    hub();
    show();
    expect(await screen.findByText("Managed by configuration files. Edit the files and push them.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^(Edit|Replace|Review)/ })).toBeNull();
  });

  it("says so when the configuration goes before the save, and keeps the change", async () => {
    hub();
    show();
    await typeLabel("billing");
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(screen.getByRole("button", { name: "Review 1 change" }));
    const saveIt = await screen.findByRole("button", { name: "Save" });
    hasIntent = false;
    fireEvent.click(saveIt);
    expect((await screen.findByRole("alert")).textContent).toContain("the configuration was deleted. Import it first.");
    expect(writes).toHaveLength(0);
    expect(screen.getByText("1 unsaved change")).toBeTruthy();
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
