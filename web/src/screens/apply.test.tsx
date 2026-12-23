// Applying a cluster's intent in the console (the Intent tab): the setting
// apply written with If-Match, the observe mode's step, the Apply button and
// its key, the confirmation that names the version and the machines and
// closes with Esc, the request it makes, each refusal (409) as one line
// naming the rule, the request at its own address while it runs and after
// each end, the one-click Cancel, and the history with its filters.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { textOf } from "../test/editor";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterApply from "./ClusterApply";
import ClusterIntent from "./ClusterIntent";
import ClusterIntentEdit from "./ClusterIntentEdit";

const api = "/api/v1alpha1";
const now = "2026-11-26T09:30:00Z";

const baseCluster = {
  id: "cl-a",
  name: "alpha",
  description: "edge",
  labels: { env: "prod" },
  apply: "onRequest",
  etag: "7",
  createdAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 } },
};
const intent = { id: "in-1", clusterId: "cl-a", patches: "machine: {}\n", version: 4, digest: `sha256:${"0".repeat(64)}`, savedBy: { kind: "user", id: "us-1" }, savedAt: now, createdAt: now, etag: "e-4" };
const path = { position: 1, document: "v1alpha1", path: "machine.time.servers", matches: 2, differs: 1, absent: 0, invalid: 0, notCompared: 0 };
const report = (id: string, host: string, state: string) => ({
  machineId: id, clusterId: "cl-a", hostname: host, comparison: "current", intentVersion: 4, intentDigest: intent.digest, talosVersion: "v1.14.5", reportedAt: now,
  paths: [{ document: "v1alpha1", path: "machine.time.servers", state }] as { document: string; path: string; state: string; message?: string }[],
});
const reports = [report("mc-1", "alpha-cp-1", "matches"), report("mc-2", "alpha-w-001", "differs"), report("mc-3", "alpha-w-002", "matches")];
const machine = (id: string, host: string, role: string) => ({
  id, clusterId: "cl-a", hostname: host, role, stage: "running", ready: true, addresses: [host], lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] },
});
const machines = [machine("mc-1", "10.0.0.7", "controlplane"), machine("mc-2", "10.0.0.8", "worker"), machine("mc-3", "10.0.0.9", "worker")];

const operator = { kind: "user", userId: "us-2", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: "2026-11-27T00:00:00Z" };
const viewer = { ...operator, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }] };

type Machine = { machine: string; machineId?: string; controlPlane: boolean; state: string; reason?: string; startedAt?: string; endedAt?: string };
const mach = (addr: string, id: string | undefined, cp: boolean, state: string, reason?: string, startedAt?: string, endedAt?: string): Machine => ({
  machine: addr, ...(id ? { machineId: id } : {}), controlPlane: cp, state, ...(reason ? { reason } : {}), ...(startedAt ? { startedAt } : {}), ...(endedAt ? { endedAt } : {}),
});
const req = (over: Record<string, unknown>) => ({
  id: "ar-1", clusterId: "cl-a", intentVersion: 4, state: "pending", cancelRequested: false, requestedBy: { kind: "user", id: "us-2" },
  createdAt: "2026-11-26T09:30:58Z", updatedAt: "2026-11-26T09:30:58Z", machines: [] as Machine[], ...over,
});

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}
let sent: Sent[] = [];
let cluster: Record<string, unknown> = baseCluster;
let me: object = operator;
let requests: Record<string, unknown>[] = [];
/** The intent the stand-in serves: its version moves when a test saves it again. */
let current: typeof intent = intent;
let answer: (s: Sent) => Response = () => json(500, { title: "Internal Server Error", status: 500 });
let listed: URLSearchParams[] = [];
/** The path summaries the stand-in serves. */
let served: Record<string, unknown>[] = [path];
let machinesAsked: URLSearchParams[] = [];
/** The machines the cluster's own list gives, page by page: a status for a read that fails, "never" for one without an answer. */
let ofCluster: ReturnType<typeof machine>[] | number | "never" = machines;
let pagesAsked = 0;
/** The problems the stand-in's validation finds in any text. */
let validated: Record<string, unknown>[] = [];
/** The stand-in's validation fails: a status in place of an answer. */
let validationFails = 0;
/** The layers of the served intent. */
let layers: object[] = [];
/** How many times the hub's validation was asked. */
let validations = 0;
/** The texts sent to the check, as they were asked. */
interface AskedText {
  patches: string;
  form?: string;
}
let asked: AskedText[] = [];
/** The cluster's config imports, newest first, and the preview of each machine (a status and a body). */
let imports: Record<string, unknown>[] = [];
let previews: Record<string, [number, unknown]> = {};

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

/** The text of version 3, the one before the shown version 4: the same base unless a test changes it. */
let previous = intent.patches;

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const method = init?.method ?? "GET";
      // The hub's validation of the shown text is advice, asked on its own: not a write.
      if (u.pathname.endsWith("/intent/validation")) {
        validations++;
        asked.push(JSON.parse(String(init?.body)) as AskedText);
        if (validationFails) return json(validationFails, { title: "Failed", status: validationFails });
        // The tags of settings are refused in patches, as the hub does it.
        if (asked.at(-1)?.form !== "settings" && /!(kept|remove|replace)/.test(String(init?.body))) return json(422, { title: "Unprocessable Entity", status: 422, refused: [{ line: 6, reason: "notYaml" }] });
        return json(200, { lines: [{ line: "1.14", validated: true, problems: validated }] });
      }
      if (method !== "GET") {
        const s = { method, path: u.pathname, headers: new Headers(init?.headers), body: init?.body ? JSON.parse(String(init.body)) : undefined };
        sent.push(s);
        return answer(s);
      }
      const one = /^\/api\/v1alpha1\/clusters\/cl-a\/apply-requests\/([^/]+)$/.exec(u.pathname);
      if (one) {
        if (one[1] === "ar-broken") return json(500, { title: "Internal Server Error", status: 500 });
        const r = requests.find((x) => x.id === one[1]);
        return r ? json(200, r) : json(404, { title: "Not Found", status: 404 });
      }
      const pv = /^\/api\/v1alpha1\/clusters\/cl-a\/config-imports\/ci-1\/machines\/([^/]+)\/preview$/.exec(u.pathname);
      if (pv) {
        const [st, body] = previews[pv[1] as string] ?? [404, { title: "Not Found", status: 404 }];
        return json(st, body);
      }
      if (u.pathname === `${api}/clusters/cl-a/config-imports`) {
        return json(200, { items: imports });
      }
      if (u.pathname === `${api}/clusters/cl-a/intent/versions/3`) {
        return json(200, { ...intent, id: "cl-a@3", version: 3, patches: previous });
      }
      switch (u.pathname) {
        case `${api}/me`:
          return json(200, me);
        case `${api}/clusters/cl-a`:
          return json(200, cluster);
        case `${api}/clusters/cl-a/intent/layers`:
          return json(200, { items: layers });
        case `${api}/clusters/cl-a/intent`:
          return json(200, current);
        case `${api}/clusters/cl-a/intent/paths`:
          return json(200, { items: served });
        case `${api}/clusters/cl-a/intent/reports`:
          return json(200, { items: reports });
        case `${api}/clusters/cl-a/machines`:
          {
            if (ofCluster === "never") return new Promise<Response>(() => undefined);
            if (typeof ofCluster === "number") return json(ofCluster, { title: "Failed", status: ofCluster });
            pagesAsked++;
            const from = Number(u.searchParams.get("cursor") ?? 0);
            const to = from + Number(u.searchParams.get("pageSize") ?? 50);
            return json(200, { items: ofCluster.slice(from, to), ...(to < ofCluster.length ? { nextCursor: String(to) } : {}) });
          }
        case `${api}/machines`:
          machinesAsked.push(u.searchParams);
          return json(200, { items: u.searchParams.getAll("clusterId").includes("cl-a") ? machines : [] });
        case `${api}/clusters/cl-a/apply-requests`: {
          listed.push(u.searchParams);
          const states = u.searchParams.getAll("state").flatMap((s) => s.split(","));
          const size = Number(u.searchParams.get("pageSize") ?? 50);
          return json(200, { items: requests.filter((r) => !states.length || states.includes(String(r.state))).slice(0, size) });
        }
      }
      // A cluster keeps no description unless a test gives one.
      if (u.pathname.endsWith("/description")) return json(404, { title: "Not Found", status: 404, detail: "the cluster keeps no description" });
      return json(200, { items: [] });
    }),
  );
}

const seen = { where: "" };
function Where() {
  const l = useLocation();
  useEffect(() => {
    seen.where = l.pathname + l.search;
  });
  return null;
}

function show(at: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Where />
        <Routes>
          <Route path="/clusters/:id/intent" element={<ClusterIntent />} />
          <Route path="/clusters/:id/intent/edit" element={<ClusterIntentEdit />} />
          <Route path="/clusters/:id/intent/requests" element={<ClusterApply />} />
          <Route path="/clusters/:id/intent/requests/:rid" element={<ClusterApply />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  sent = [];
  cluster = baseCluster;
  me = operator;
  requests = [];
  current = intent;
  listed = [];
  served = [path];
  machinesAsked = [];
  ofCluster = machines;
  pagesAsked = 0;
  validated = [];
  validationFails = 0;
  layers = [];
  validations = 0;
  asked = [];
  imports = [];
  previews = {};
  answer = () => json(500, { title: "Internal Server Error", status: 500 });
});

/** The rows of the machines of a request, without the rows of its phases and of an open log. */
const machineRows = (table: HTMLElement) => [...table.querySelectorAll("tbody tr:not(.phase):not(.tlr)")];

const applyButton = (n = "3") => screen.findByRole("button", { name: new RegExp(`^Apply version 4 to ${n} machines?…`) });

describe("applying the intent", () => {
  it("reviews a draft, saves it on Save and apply, and opens the confirmation of the version saved", async () => {
    hub();
    show("/clusters/cl-a/intent/edit");
    const area = await screen.findByRole("textbox", { name: "Patches, YAML" });
    await waitFor(() => expect(textOf(area)).toBe(intent.patches));
    fireEvent.click(screen.getByRole("button", { name: /^Review/ }));
    expect(screen.getByRole("list", { name: "Steps of the change" }).querySelector("[aria-current=step]")?.textContent).toBe("Review");
    expect(screen.getByText("Version 5 is the same text as version 4.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Save as version 5, apply later" })).toBeTruthy();
    expect(sent).toHaveLength(0);
    answer = () => {
      current = { ...intent, version: 5, etag: "e-5" };
      return json(200, current);
    };
    fireEvent.click(screen.getByRole("button", { name: "Save and apply…" }));
    await screen.findByRole("heading", { name: "Apply version 5?" }, { timeout: 3000 });
    expect(sent.map((s) => [s.method, s.path, s.headers.get("If-Match")])).toEqual([["PUT", `${api}/clusters/cl-a/intent`, '"e-4"']]);
    expect(seen.where).toBe("/clusters/cl-a/intent");
  });

  it("opens the confirmation with a, names the version and the machines, makes one request with a key, and lands on Cancel", async () => {
    hub();
    show("/clusters/cl-a/intent");
    const btn = await applyButton();
    expect(btn.getAttribute("aria-keyshortcuts")).toBe("a");
    fireEvent.keyDown(document.body, { key: "a" });
    await screen.findByRole("heading", { name: "Apply version 4?" });
    // The confirmation is a dialog; the focus starts on its first choice.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("radio", { name: "All machines" })));
    expect(screen.getByText(/1 control plane, then 2 workers/)).toBeTruthy();
    expect(screen.getByText(/2 machines already match: passed over/)).toBeTruthy();
    // No name to type: the button names what it does.
    expect(screen.queryByRole("textbox")).toBeNull();

    answer = (s) => {
      if (s.method === "POST" && s.path === `${api}/clusters/cl-a/apply-requests`) {
        requests = [req({ id: "ar-9" })];
        return json(201, requests[0]);
      }
      return json(500, {});
    };
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 3 machines" }));
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/intent/requests/ar-9"));
    expect(sent).toHaveLength(1);
    expect(sent[0]?.body).toEqual({ intentVersion: 4 });
    expect(sent[0]?.headers.get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
    const cancel = await screen.findByRole("button", { name: "Cancel" });
    await waitFor(() => expect(document.activeElement).toBe(cancel));
    expect(screen.getByText("Asked: waiting for the agent")).toBeTruthy();
  });

  it("names the version's warnings and applies only once each is acknowledged; the request acknowledges them", async () => {
    current = {
      ...intent,
      applyWarnings: [
        {
          line: "1.14",
          managed: true,
          warnings: ["mayCutNetwork", "notUndone"],
          paths: [
            { document: "LinkConfig/ens3", path: "mtu", warnings: ["mayCutNetwork"], notApplied: false },
            { document: "KernelModuleConfig/nbd", warnings: ["notUndone"], notApplied: false },
          ],
        },
      ],
    } as typeof intent;
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("Version 4 carries 2 warnings on these machines: acknowledge each");
    expect(screen.getByText(/LinkConfig\/ens3 · mtu/)).toBeTruthy();
    const go = screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    answer = (s) => {
      requests = [req({ id: "ar-9", acknowledgedWarnings: (s.body as { acknowledgedWarnings?: string[] }).acknowledgedWarnings ?? [] })];
      return json(201, requests[0]);
    };
    fireEvent.click(screen.getByRole("checkbox", { name: /^mayCutNetwork/ }));
    expect(screen.getByText("Acknowledged: 1 of 2.")).toBeTruthy();
    expect(go.disabled).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: /^notUndone/ }));
    expect(go.disabled).toBe(false);
    fireEvent.click(screen.getByRole("checkbox", { name: /^notUndone/ }));
    expect(go.disabled).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: /^notUndone/ }));
    fireEvent.click(go);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({ intentVersion: 4, acknowledgedWarnings: ["mayCutNetwork", "notUndone"] });
  });

  it("groups the machines by what the apply does to them", async () => {
    current = {
      ...intent,
      applyWarnings: [{ line: "1.14", managed: true, warnings: ["restartsKubelet"], paths: [{ document: "v1alpha1", path: "machine.time.servers", warnings: ["restartsKubelet"], notApplied: false }] }],
    } as typeof intent;
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    const plan = await screen.findByRole("region", { name: "What the apply does, by effect" });
    expect(plan.textContent).toContain("1 machine changes · 1 restarts a service · 2 passed over.");
    const restarts = within(plan).getByRole("group", { name: "Restarts a service" });
    expect(restarts.textContent).toContain("alpha-w-001 · the kubelet v1alpha1 · machine.time.servers");
    expect(within(plan).getByRole("group", { name: "No change" }).textContent).toContain("alpha-cp-1");
  });

  it("says which paths go back to Talos's default, on how many machines, and none that a machine of another version or a path without a default names", async () => {
    current = { ...intent, form: "settings", contract: "1.14" } as typeof intent;
    const back = (id: string, host: string, extra: { path: string; talosDefault?: boolean }[], version = 4) => ({
      ...report(id, host, "matches"),
      intentVersion: version,
      paths: [{ document: "v1alpha1", path: "machine.time.servers", state: "matches" }, ...extra.map((x) => ({ document: "v1alpha1", state: "extra", ...x }))],
    });
    reports.splice(
      0,
      reports.length,
      back("mc-1", "alpha-cp-1", [{ path: 'machine.sysctls."net.core.somaxconn"', talosDefault: true }]),
      back("mc-2", "alpha-w-001", [{ path: 'machine.sysctls."net.core.somaxconn"', talosDefault: true }, { path: "machine.sysctls.own" }]),
      back("mc-3", "alpha-w-002", [{ path: "machine.kernel.modules", talosDefault: true }], 3),
    );
    try {
      hub();
      show("/clusters/cl-a/intent");
      fireEvent.click(await applyButton());
      const plan = await screen.findByRole("region", { name: "What the apply does, by effect" });
      const line = within(plan).getByLabelText("Back to Talos's default");
      expect(line.textContent).toContain('Goes back to Talos\'s default: machine.sysctls."net.core.somaxconn" on 2 machines. No setting names it any more');
      expect(line.textContent).not.toContain("machine.sysctls.own");
      expect(line.textContent).not.toContain("kernel.modules");
    } finally {
      reports.splice(0, reports.length, report("mc-1", "alpha-cp-1", "matches"), report("mc-2", "alpha-w-001", "differs"), report("mc-3", "alpha-w-002", "matches"));
    }
  });

  describe("a configuration that covers named machines", () => {
    const covers = (n: number) => Array.from({ length: n }, (_, i) => machine(`mc-${i}`, `10.0.1.${i}`, i < 3 ? "controlplane" : "worker"));
    const own = (ms: { id: string }[], form = "whole") => ({ ...intent, form, machineIds: ms.map((m) => m.id) }) as typeof intent;
    const open = async () => {
      cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "forbidden" } };
      hub();
      show("/clusters/cl-a/intent?view=settings");
      fireEvent.click(await applyButton("\\d+"));
      return (await screen.findByRole("dialog", { name: "Apply version 4?" })) as HTMLElement;
    };
    const go = (dialog: HTMLElement) => within(dialog).getByRole("button", { name: /^Apply version 4/ }) as HTMLButtonElement;
    const why = (b: HTMLButtonElement) => document.getElementById(b.getAttribute("aria-describedby") ?? "")?.textContent;

    it.each([
      ["never" as const, "The cluster's machines are being read."],
      [503, "The cluster's machines were not read: the hub answered 503."],
    ])("is not applied while they are not read (%s), and says why without a number", async (answered, words) => {
      ofCluster = answered;
      current = own(machines);
      const dialog = await open();
      await waitFor(() => expect(why(go(dialog))).toBe(words));
      expect(go(dialog).disabled).toBe(true);
      expect(go(dialog).textContent).toBe("Apply version 4");
      expect(dialog.textContent).not.toMatch(/\b0 (machines|control planes|workers)/);
      fireEvent.click(go(dialog));
      expect(sent).toHaveLength(0);
    });

    it.each(["whole", "settings"])("counts them past the first page of the cluster's list, in the %s form", async (form) => {
      ofCluster = covers(240);
      current = own(ofCluster, form);
      const were = reports.splice(0, reports.length, ...ofCluster.map((m) => report(m.id, m.hostname, "matches")));
      const dialog = await open();
      await waitFor(() => expect(go(dialog).textContent).toBe("Apply version 4 to 240 machines"));
      await waitFor(() => expect(go(dialog).disabled).toBe(false));
      expect(dialog.textContent).toContain("3 control planes, then 237 workers");
      reports.splice(0, reports.length, ...were);
    });

    it.each([
      ["whole", "an earlier version compared", { intentVersion: 3 }],
      ["settings", "no comparison yet", { comparison: "none" }],
    ])("waits, in the %s form, for the comparison of a machine it reaches (%s), and goes without that machine", async (form, _, over) => {
      current = own(machines, form);
      const were = reports.splice(1, 1, { ...report("mc-2", "alpha-w-001", "matches"), ...over });
      const dialog = await open();
      await waitFor(() => expect(why(go(dialog))).toBe("1 machine is not compared with version 4 yet: the hub would refuse the request. This button waits for it."));
      expect(go(dialog).disabled).toBe(true);
      fireEvent.click(within(dialog).getByRole("radio", { name: "Chosen machines" }));
      fireEvent.click(within(dialog).getByRole("checkbox", { name: /10\.0\.0\.9/ }));
      expect(go(dialog).disabled).toBe(false);
      reports.splice(1, 1, ...were);
    });

    it("does not wait for a machine that cannot be compared: says so, and it cannot be chosen", async () => {
      current = own(machines, "settings");
      const were = reports.splice(1, 1, { ...report("mc-2", "alpha-w-001", "matches"), comparison: "none", notCompared: { reason: "tooLarge", since: now } } as (typeof reports)[number]);
      const dialog = await open();
      await waitFor(() => expect(why(go(dialog))).toBe("10.0.0.8 cannot be compared with version 4: what an apply would change there cannot be told. Choose the other machines."));
      expect(go(dialog).disabled).toBe(true);
      fireEvent.click(within(dialog).getByRole("radio", { name: "Chosen machines" }));
      expect((within(dialog).getByRole("checkbox", { name: /cannot be compared/ }) as HTMLInputElement).disabled).toBe(true);
      reports.splice(1, 1, ...were);
    });

    it("is not applied when the list ends before all of them were found, and offers the choice of machines", async () => {
      const all = covers(1100);
      ofCluster = all;
      current = own([...all.slice(0, 2), ...all.slice(-1)]);
      const dialog = await open();
      await waitFor(() => expect(why(go(dialog))).toBe("The first 1,000 machines were read, and not all of version 4 are among them: choose the machines."));
      expect(go(dialog).disabled).toBe(true);
      fireEvent.click(within(dialog).getByRole("radio", { name: "Chosen machines" }));
      fireEvent.click(within(dialog).getByRole("checkbox", { name: /10\.0\.1\.1 / }));
      expect(go(dialog).textContent).toBe("Apply version 4 to 1 machine");
      expect(go(dialog).disabled).toBe(false);
    });

    it("is not applied when none of them is in the cluster now", async () => {
      current = own([{ id: "mc-gone" }]);
      const dialog = await open();
      await waitFor(() => expect(why(go(dialog))).toBe("No machine of version 4 is in the cluster now."));
      expect(go(dialog).disabled).toBe(true);
    });
  });

  it("holds the apply of a text this hub refuses, says why, and leads to the text", async () => {
    // As an earlier hub kept it: an apply of it is answered 409.
    current = { ...intent, patches: undefined, refused: [{ line: 1, reason: "headerOnly" }] } as unknown as typeof intent;
    hub();
    show("/clusters/cl-a/intent");
    const go = (await applyButton()) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    expect(screen.getByText("This hub refuses the text of version 4: nothing is applied until it is corrected.")).toBeTruthy();
    const edit = go.closest(".apb")?.querySelector("a");
    expect(edit?.textContent).toBe("Edit text");
    expect(edit?.getAttribute("href")).toBe("/clusters/cl-a/intent/edit");
    fireEvent.keyDown(document.body, { key: "a" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("offers no apply of settings that cover no machine: the button and its key say to read the machines first", async () => {
    current = { ...intent, form: "settings", contract: "1.14", machineIds: [] } as typeof intent;
    hub();
    show("/clusters/cl-a/intent?view=settings");
    const none = (await applyButton("0")) as HTMLButtonElement;
    expect(none.disabled).toBe(true);
    expect(document.getElementById(none.getAttribute("aria-describedby") ?? "")?.textContent).toBe("It covers no machine yet: read the machines first.");
    fireEvent.keyDown(document.body, { key: "a" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("applies a whole form only to the machines its version covers, and says how many it leaves", async () => {
    current = { ...intent, form: "whole", machineIds: ["mc-1", "mc-2"] } as typeof intent;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "forbidden" } };
    hub();
    show("/clusters/cl-a/intent?view=settings");
    fireEvent.click(await applyButton("2"));
    expect(await screen.findByText("1 machine not in the configuration: Apply leaves it; an import of the cluster takes it in.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Apply version 4 to 2 machines" })).toBeTruthy();
    // A text of the whole form is not validated as patches, which would refuse its `!kept`: the dialog says what holds.
    expect(screen.getByText(/Version 4 is of the whole form: the hub checked its text when it was saved/)).toBeTruthy();
    expect((await screen.findAllByText("checked when saved")).length).toBeGreaterThan(0);
    expect(screen.queryByText(/did not answer/)).toBeNull();
    expect(validations).toBe(0);
  });

  it("has every part of settings checked as settings, whatever tags it holds", async () => {
    const patches = "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n";
    current = { ...intent, form: "settings", contract: "1.14", patches } as typeof intent;
    const removes = "machine:\n  sysctls:\n    a: !remove\n";
    layers = [{ id: "ly-w", clusterId: "cl-a", target: { kind: "role", role: "worker" }, position: 0, patches: removes, savedBy: intent.savedBy, savedAt: now, createdAt: now, etag: "le-w" }];
    validated = [{ severity: "error", kind: "unknownField", document: "v1alpha1", path: "machine.sysctl", line: 2, message: "unknown field sysctl" }];
    hub();
    show("/clusters/cl-a/intent?view=settings");
    fireEvent.click(await applyButton());
    expect((await screen.findByText("The hub finds 2 errors in version 4")).closest(".alert")?.textContent).toContain("the base, Talos 1.14:");
    expect((screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement).disabled).toBe(true);
    expect(asked.map((b) => b.patches)).toContain(patches);
    expect(asked.map((b) => b.patches)).toContain(removes);
    expect(asked.every((b) => b.form === "settings")).toBe(true);
    expect(screen.queryByText(/did not answer|checked its text when it was saved|^checked when saved$/)).toBeNull();
  });

  it("edits settings as settings: says that a deleted line goes back to Talos's default, and calls nothing patches", async () => {
    current = { ...intent, form: "settings", contract: "1.14", patches: "machine:\n  time:\n    disabled: true\n" } as typeof intent;
    hub();
    show("/clusters/cl-a/intent/edit");
    expect(await screen.findByRole("heading", { name: "Settings" })).toBeTruthy();
    expect(screen.getByText(/A line you delete goes back to Talos's default/)).toBeTruthy();
    expect(screen.getByRole("textbox", { name: "Settings, YAML" })).toBeTruthy();
    expect(screen.queryByText(/Strategic-merge patches/)).toBeNull();
  });

  it("has a plain text of settings checked, and says nothing of the save", async () => {
    current = { ...intent, form: "settings", contract: "1.14" } as typeof intent;
    validated = [{ severity: "warning", kind: "deprecated", document: "v1alpha1", path: "machine.nodeLabels", line: 2, message: "Talos still takes it" }];
    hub();
    show("/clusters/cl-a/intent?view=settings");
    fireEvent.click(await applyButton());
    await screen.findByText("The hub finds 1 warning in version 4");
    expect(await screen.findByText(/^Checked by Talos 1\.14 validators/)).toBeTruthy();
    expect(screen.queryByText(/checked its text when it was saved|^checked when saved$/)).toBeNull();
  });

  it("says that the check of a version of patches did not answer, when it did not", async () => {
    validationFails = 500;
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    expect(await screen.findByText(/The hub's check of version 4 did not answer/)).toBeTruthy();
    expect(screen.queryByText(/checked its text when it was saved/)).toBeNull();
  });

  it("gives a machine that differs a band of its own: take it into the text, or apply the version to it alone", async () => {
    current = { ...intent, form: "whole", machineIds: ["mc-1", "mc-2", "mc-3"] } as typeof intent;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "allowed" } };
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await waitFor(() => expect([...container.querySelectorAll(".alert")].some((a) => a.textContent?.includes("alpha-w-001 differs from version 4"))).toBe(true));
    const bands = [...container.querySelectorAll<HTMLElement>(".alert")].filter((a) => a.textContent?.includes("alpha-w-001 differs from version 4"));
    expect(bands).toHaveLength(1);
    const band = bands[0] as HTMLElement;
    expect(band.textContent).toContain("alpha-w-001 differs from version 4");
    expect(within(band).getByRole("link", { name: "Take it into the configuration…" }).getAttribute("href")).toBe("/clusters/cl-a/intent/config-import");
    fireEvent.click(within(band).getByRole("button", { name: "Apply to alpha-w-001 alone…" }));
    // The confirmation opens with that machine alone chosen.
    expect(await screen.findByRole("button", { name: /^Apply version 4 to 1 machine/ })).toBeTruthy();
  });

  it("gives no band where nothing can be done about a machine that differs: an observed cluster", async () => {
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, mode: "observe" } };
    hub();
    const { container } = show("/clusters/cl-a/intent");
    await screen.findByRole("table", { name: "Declared" });
    expect([...container.querySelectorAll(".alert")].some((a) => a.textContent?.includes("alpha-w-001 differs from version"))).toBe(false);
  });

  it("shows a whole form's change on each machine from a ready read, and offers to read the machines without one", async () => {
    current = { ...intent, form: "whole", machineIds: ["mc-1", "mc-2", "mc-3"] } as typeof intent;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "allowed" } };
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    const read = await screen.findByRole("button", { name: "Read the machines" });
    answer = () => {
      imports = [{ id: "ci-1", clusterId: "cl-a", state: "reading", machines: [], requestedBy: { kind: "user", id: "us-2" }, createdAt: now }];
      return json(202, imports[0]);
    };
    fireEvent.click(read);
    await screen.findByText("The agent is reading the machines…");
    expect(sent[0]?.path).toBe(`${api}/clusters/cl-a/config-imports`);
    expect(sent[0]?.headers.get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
    const ready = { ...imports[0], state: "ready", readAt: now, expiresAt: "2999-01-01T00:00:00Z", machines: [{ machineId: "mc-1", read: true }, { machineId: "mc-2", read: true }, { machineId: "mc-3", read: false, reason: "unreachable" }] };
    imports = [ready];
    const pv = (id: string, diff: string, removed: number, added: number, warnings: string[]) =>
      [200, { importId: "ci-1", machineId: id, intentVersion: 4, readAt: now, diff, removed, added, warnings, paths: warnings.map((w) => ({ document: "KubeletConfig", path: "extraArgs", warnings: [w], notApplied: false })) }] as [number, unknown];
    previews = {
      "mc-1": pv("mc-1", "", 0, 0, []),
      "mc-2": pv("mc-2", "--- a\n+++ b\n@@ -3,2 +3,2 @@\n   servers:\n-    - time.cloudflare.com\n+    - ntp1.example.net\n", 1, 1, ["restartsKubelet"]),
    };
    // The list is read again while the agent reads.
    const side = await screen.findByRole("listbox", { name: "Machines, in order" }, { timeout: 4000 });
    await within(side).findByText("+1 −1 · 1 ⚠");
    const opts = within(side).getAllByRole("option");
    expect(opts.map((o) => o.textContent)).toEqual(["1 · 10.0.0.7no change", "2 · 10.0.0.8+1 −1 · 1 ⚠", "3 · 10.0.0.9not read"]);
    expect((opts[2] as HTMLButtonElement).disabled).toBe(true);
    // The first read machine is shown; it changes nothing.
    expect(screen.getByText("Nothing changes on this machine: it is passed over.")).toBeTruthy();
    expect(screen.queryByRole("list", { name: "The warnings of this machine" })).toBeNull();
    fireEvent.click(opts[1] as HTMLElement);
    // Its own warnings stand by its diff, with the paths that raise them.
    expect((await screen.findByRole("list", { name: "The warnings of this machine" })).textContent).toBe("⚠ restartsKubelet KubeletConfig · extraArgs");
    const diff = await screen.findByRole("group", { name: "The machine's configuration against the result" });
    expect([...diff.querySelectorAll(".del")].map((r) => r.textContent)).toEqual(["4−    - time.cloudflare.com"]);
    expect([...diff.querySelectorAll(".add")].map((r) => r.textContent)).toEqual(["4+    - ntp1.example.net"]);
    expect(screen.getByText("1 line removed, 1 line added. Talos's secrets are not shown.")).toBeTruthy();
  });

  it("offers to import a change made past the hub instead of overwriting it, in the whole form only", async () => {
    const warned = (form: string) =>
      ({
        ...intent,
        form,
        machineIds: ["mc-1", "mc-2", "mc-3"],
        applyWarnings: [{ line: "1.14", managed: true, warnings: ["overwritesChange"], paths: [{ document: "TimeSyncConfig", path: "ntp.servers", warnings: ["overwritesChange"], notApplied: false }] }],
      }) as typeof intent;
    current = warned("whole");
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "forbidden" } };
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    const link = await screen.findByRole("link", { name: "Import it instead" });
    expect(link.getAttribute("href")).toBe("/clusters/cl-a/intent/config-import");
    expect(link.closest("li")?.textContent).toContain("overwritesChange");
    fireEvent.click(link);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    cleanup();
    current = warned("patches");
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("checkbox", { name: /^overwritesChange/ });
    expect(screen.queryByRole("link", { name: "Import it instead" })).toBeNull();
  });

  it("binds a whole form's apply to the read shown, and waits for one where the cluster allows reads", async () => {
    current = { ...intent, form: "whole", machineIds: ["mc-1", "mc-2", "mc-3"] } as typeof intent;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "allowed" } };
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("button", { name: "Read the machines" });
    const go = screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    cleanup();
    imports = [{ id: "ci-1", clusterId: "cl-a", state: "ready", readAt: now, expiresAt: "2999-01-01T00:00:00Z", machines: [{ machineId: "mc-1", read: true }], requestedBy: { kind: "user", id: "us-2" }, createdAt: now }];
    const digest = "d".repeat(64);
    previews = { "mc-1": [200, { importId: "ci-1", machineId: "mc-1", intentVersion: 4, readAt: now, diff: "", removed: 0, added: 0, warnings: [], paths: [], previewDigest: digest }] };
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("Nothing changes on this machine: it is passed over.");
    answer = (s) => {
      requests = [req({ id: "ar-9", configImportId: (s.body as { configImportId?: string }).configImportId })];
      return json(201, requests[0]);
    };
    const bound = screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement;
    await waitFor(() => expect(bound.disabled).toBe(false));
    fireEvent.click(bound);
    await waitFor(() => expect(sent).toHaveLength(1));
    // The previews shown go with it, for the hub to hold each machine to.
    expect(sent[0]?.body).toEqual({ intentVersion: 4, configImportId: "ci-1", previewed: [{ machineId: "mc-1", previewDigest: digest }] });
  });

  it("applies a whole form unbound where the cluster forbids reads", async () => {
    current = { ...intent, form: "whole", machineIds: ["mc-1", "mc-2", "mc-3"] } as typeof intent;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "forbidden" } };
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("The cluster's owner forbade imports on the agent.");
    expect((screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("says why a machine has no preview, in the hub's rule", async () => {
    current = { ...intent, form: "whole", machineIds: ["mc-1", "mc-2", "mc-3"] } as typeof intent;
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, configImport: "allowed" } };
    imports = [{ id: "ci-1", clusterId: "cl-a", state: "ready", readAt: now, expiresAt: "2999-01-01T00:00:00Z", machines: [{ machineId: "mc-1", read: true }], requestedBy: { kind: "user", id: "us-2" }, createdAt: now }];
    previews = { "mc-1": [409, { title: "Conflict", status: 409, conflict: "machineChanged", detail: "the machine's current comparison names other differences" }] };
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("The machine changed since the read, or was compared before it. Read the machines again.");
    expect(screen.getByRole("button", { name: "Read again" })).toBeTruthy();
  });

  it("asks for no read of a patches intent", async () => {
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    expect(screen.queryByRole("region", { name: "What changes on each machine" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Read the machines" })).toBeNull();
  });

  it("offers no Apply for a version that changes what the manage mode never changes, and names the path", async () => {
    current = {
      ...intent,
      applyWarnings: [{ line: "1.14", managed: true, warnings: [], paths: [{ document: "v1alpha1", path: "cluster.clusterName", warnings: [], notApplied: true }] }],
    } as typeof intent;
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("The manage mode never changes 1 path of version 4");
    expect(screen.getByText("v1alpha1 · cluster.clusterName")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("says why each path is not applied, by the rule the hub names", async () => {
    current = {
      ...intent,
      applyWarnings: [
        {
          line: "1.13",
          managed: true,
          warnings: [],
          paths: [
            { document: "v1alpha1", path: "machine.files", warnings: [], notApplied: true, notAppliedFor: "needsReboot" },
            { document: "v1alpha1", path: "cluster.clusterName", warnings: [], notApplied: true, notAppliedFor: "clusterKeys" },
          ],
        },
      ],
    } as typeof intent;
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("The manage mode never changes 2 paths of version 4");
    const files = screen.getByText("v1alpha1 · machine.files").closest("li");
    expect(files?.textContent).toContain("Talos 1.13 takes it only with a reboot");
    expect(screen.getByText("v1alpha1 · cluster.clusterName").closest("li")?.textContent).toContain("authorities, keys, identity, access and network");
  });

  it("says the hub's validation of the version, and offers no Apply while it finds an error", async () => {
    validated = [
      { severity: "error", kind: "conflict", document: "v1alpha1", path: "cluster.apiServer", line: 2, message: "kube-apiserver config is already set in v1alpha1 config (.cluster.apiServer) (on 1 machine of this cluster, which hold a KubeAPIServerConfig document)", hint: "set it in a KubeAPIServerConfig document" },
    ];
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    const alert = (await screen.findByText("The hub finds 1 error in version 4")).closest("[role=alert], .alert, div");
    expect(alert?.textContent).toContain("the base, Talos 1.14:");
    expect(alert?.textContent).toContain("set it in a KubeAPIServerConfig document");
    expect((screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("says the hub's warnings on the version and still applies", async () => {
    validated = [{ severity: "warning", kind: "deprecated", document: "v1alpha1", path: "machine.nodeLabels", line: 2, message: "the Talos 1.14 schema does not describe machine.nodeLabels; Talos still takes it" }];
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByText("The hub finds 1 warning in version 4");
    expect((screen.getByRole("button", { name: "Apply version 4 to 3 machines" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("reads the warnings from the hub's refusal when the read had none, then applies with them", async () => {
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    answer = (s) => {
      const ack = (s.body as { acknowledgedWarnings?: string[] }).acknowledgedWarnings;
      if (!ack) {
        return json(409, { title: "Conflict", status: 409, conflict: "warningsNotAcknowledged", warnings: ["restartsKubelet"] });
      }
      requests = [req({ id: "ar-9", acknowledgedWarnings: ack })];
      return json(201, requests[0]);
    };
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 3 machines" }));
    await screen.findByText("Version 4 carries 1 warning on these machines: acknowledge each");
    fireEvent.click(screen.getByRole("checkbox", { name: /^restartsKubelet/ }));
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 3 machines" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.body).toEqual({ intentVersion: 4, acknowledgedWarnings: ["restartsKubelet"] });
  });

  it("warns when a changed base goes to chosen machines only, and offers all of them", async () => {
    previous = "machine:\n  sysctls: {}\n";
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    fireEvent.click(screen.getByRole("radio", { name: "Chosen machines" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: /10\.0\.0\.9 worker/ }));
    expect(await screen.findByText(/changes the/)).toBeTruthy();
    expect(screen.getByText(/will\s+show as differing until version 4 is applied to them too/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^Apply to all \d+ instead$/ }));
    expect((screen.getByRole("radio", { name: "All machines" }) as HTMLInputElement).checked).toBe(true);
    previous = intent.patches;
  });

  it("applies to chosen machines only: the button counts them and the request names them", async () => {
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    expect((screen.getByRole("radio", { name: "All machines" }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("radio", { name: "Chosen machines" }));
    const go = screen.getByRole("button", { name: "Apply version 4 to 0 machines" });
    expect((go as HTMLButtonElement).disabled).toBe(true);
    const w2 = await screen.findByRole("checkbox", { name: /10\.0\.0\.9 worker/ });
    expect(screen.getByRole("checkbox", { name: /10\.0\.0\.7 control plane/ })).toBeTruthy();
    // The cluster's machines, in the one page they take.
    expect(pagesAsked).toBe(1);
    fireEvent.click(w2);
    expect(screen.getByText(/0 control planes, then 1 worker/)).toBeTruthy();
    expect(screen.getByText(/Machines not chosen are not changed/)).toBeTruthy();
    answer = (s) => {
      if (s.method === "POST" && s.path === `${api}/clusters/cl-a/apply-requests`) {
        return json(422, { title: "Unprocessable Entity", status: 422, rule: "unknownMachine" });
      }
      return json(500, {});
    };
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 1 machine" }));
    const line = await screen.findByRole("alert");
    expect(line.textContent).toContain("A chosen machine is no longer in the cluster. Choose again.");
    expect(sent[0]?.body).toEqual({ intentVersion: 4, machineIds: ["mc-3"] });

    answer = (s) => {
      if (s.method === "POST" && s.path === `${api}/clusters/cl-a/apply-requests`) {
        requests = [req({ id: "ar-9", machineIds: ["mc-2", "mc-3"] })];
        return json(201, requests[0]);
      }
      return json(500, {});
    };
    fireEvent.click(screen.getByRole("checkbox", { name: /10\.0\.0\.8 worker/ }));
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 2 machines" }));
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/intent/requests/ar-9"));
    // In the order the agent takes them, and under another key than the
    // first choice: another body is another request.
    expect(sent[1]?.body).toEqual({ intentVersion: 4, machineIds: ["mc-2", "mc-3"] });
    expect(sent[1]?.headers.get("Idempotency-Key")).not.toBe(sent[0]?.headers.get("Idempotency-Key"));
  });

  it("says where the last apply stopped only when that machine is among those this one goes to", async () => {
    requests = [req({ id: "ar-1", state: "failed", reason: "machineNotConfirmed", machines: [mach("10.0.0.7", "mc-1", true, "rolledBack", "gatesFailed", now, now), mach("10.0.0.9", "mc-3", false, "skipped", "halted")] })];
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    const said = () => screen.queryByText(/This one starts from the same first machine/);
    await waitFor(() => expect(said()).toBeTruthy());
    fireEvent.click(screen.getByRole("radio", { name: "Chosen machines" }));
    fireEvent.click(await screen.findByRole("checkbox", { name: /10\.0\.0\.9 worker/ }));
    expect(said()).toBeNull();
    fireEvent.click(screen.getByRole("checkbox", { name: /10\.0\.0\.7 control plane/ }));
    expect(said()).toBeTruthy();
  });

  it("closes the confirmation with Esc and gives the focus back to Apply", async () => {
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    fireEvent.keyDown(screen.getByRole("radio", { name: "All machines" }), { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Apply version 4?" })).toBeNull());
    await waitFor(() => expect(document.activeElement?.textContent).toMatch(/^Apply version 4 to 3 machines…/));
    expect(sent).toEqual([]);
  });

  it.each([
    ["applyOff", "Apply requests are off for this cluster: switch them to On request."],
    ["agentObserves", "The agent observes now: switch it to manage in the cluster."],
    ["intentNotCurrent", "That version is no longer current. Review the intent, then apply."],
    ["requestOpen", "Another apply of this cluster is not finished."],
  ])("says a refusal for %s in one line naming the rule", async (conflict, words) => {
    hub();
    answer = () => json(409, { title: "Conflict", status: 409, detail: "hub's own words", conflict });
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    fireEvent.click(await screen.findByRole("button", { name: "Apply version 4 to 3 machines" }));
    const line = await screen.findByRole("alert");
    expect(line.textContent).toContain(`Not applied. ${words}`);
    expect(line.textContent).not.toContain("hub's own words");
    expect(seen.where).toBe("/clusters/cl-a/intent");
  });

  // On a described cluster the intent itself takes no write: only the hub's words say where to correct it.
  it.each([
    ["intentRefused", "This hub refuses the stored intent: correct it, or the description's files, then apply."],
    ["intentNotCompared", "What the apply would change on a machine cannot be told."],
  ])("says the hub's own words of %s, and its own when the hub gave none", async (conflict, words) => {
    hub();
    let detail: string | undefined = "hub's own words";
    answer = () => json(409, { title: "Conflict", status: 409, detail, conflict });
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    const go = await screen.findByRole("button", { name: "Apply version 4 to 3 machines" });
    fireEvent.click(go);
    expect((await screen.findByRole("alert")).textContent).toContain("Not applied. Hub's own words.");
    detail = undefined;
    fireEvent.click(go);
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain(`Not applied. ${words}`));
  });

  it("keeps the same key when the answer of a request is lost and it is sent again", async () => {
    hub();
    answer = () => {
      throw new TypeError("network down");
    };
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    const go = await screen.findByRole("button", { name: "Apply version 4 to 3 machines" });
    fireEvent.click(go);
    await screen.findByRole("alert");
    fireEvent.click(go);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.headers.get("Idempotency-Key")).toBe(sent[0]?.headers.get("Idempotency-Key"));
  });

  it("shows a running request's machines by their names, the one under its try with its window, and cancels in one click", async () => {
    const ago = (s: number) => new Date(Date.now() - s * 1000).toISOString();
    requests = [
      req({
        id: "ar-1", state: "running", sentAt: "2026-11-26T09:31:01Z", startedAt: "2026-11-26T09:31:02Z",
        machines: [mach("10.0.0.1", "mc-1", true, "confirmed", undefined, "2026-11-26T09:31:04Z", "2026-11-26T09:32:21Z"), mach("10.0.0.2", "mc-2", false, "applying", undefined, ago(18)), mach("10.0.0.3", undefined, false, "pending")],
      }),
    ];
    hub();
    show("/clusters/cl-a/intent");
    // The Configuration page says an apply runs and leads to it; while it is open there is no second way to start one.
    const lead = await screen.findByRole("link", { name: /Open the apply/ });
    expect(lead.getAttribute("href")).toBe("/clusters/cl-a/intent/requests/ar-1");
    expect(screen.queryByRole("button", { name: /^Apply version 4/ })).toBeNull();
    fireEvent.click(lead);
    const line = await screen.findByRole("status");
    expect(line.textContent).toContain("Applying version 4");
    expect(line.textContent).toContain("1 of 3 confirmed");
    expect(line.textContent).toContain("alpha-w-001 under its try");
    // The window is 2 min or 5: nothing counts it down, and no clock ticks in the live region.
    expect(line.textContent).not.toMatch(/\d:\d\d|left/);
    // The request has its own address once it is shown.
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/intent/requests/ar-1"));
    const table = screen.getByRole("table", { name: "Machines, in the order the agent takes them" });
    const rows = machineRows(table);
    expect(rows[0]?.textContent).toContain("alpha-cp-1");
    expect(rows[0]?.textContent).toContain("control plane");
    expect(rows[1]?.className).toBe("now");
    expect(rows[1]?.textContent).toMatch(/Under Talos's try: kept if it passes its checks\. Under it for 0:1\d\./);
    // Without an id in the cluster's view, the machine is named by its address.
    expect(rows[2]?.textContent).toContain("10.0.0.3");
    // While a request is open there is no second way to start one.
    expect(screen.queryByRole("button", { name: /^Apply version 4…/ })).toBeNull();

    answer = (s) => {
      if (s.path === `${api}/clusters/cl-a/apply-requests/ar-1/cancel`) {
        requests = [{ ...requests[0]!, cancelRequested: true, canceledBy: { kind: "user", id: "us-2" } }];
        return json(200, requests[0]);
      }
      return json(500, {});
    };
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Stopping"));
    // No try of the machine is reported sent: the cancel may have come before it, so no roll-back is promised.
    expect(screen.getByRole("status").textContent).toContain("alpha-w-001 is not confirmed once the agent hears the cancel; its try may not be sent yet");
    expect(screen.getByRole("status").textContent).not.toContain("Talos takes it back");
    expect(machineRows(screen.getByRole("table", { name: "Machines, in the order the agent takes them" }))[1]?.textContent).toContain("Its try may not have been sent yet; the agent reads what the machine holds.");
    expect(screen.getByRole("status").textContent).not.toMatch(/\d:\d\d/);
    expect(screen.getByRole("status").textContent).toContain("1 not touched");
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(sent.map((s) => s.path)).toEqual([`${api}/clusters/cl-a/apply-requests/ar-1/cancel`]);
  });

  it("names a machine the request gives by its address alone by its hostname, the address beside it", async () => {
    ofCluster = [{ ...machine("mc-9", "alpha-w-009", "worker"), addresses: ["10.0.0.9", "fd00::9"] }];
    requests = [req({ id: "ar-1", state: "failed", sentAt: "2026-11-26T09:31:01Z", endedAt: "2026-11-26T09:33:01Z", machines: [mach("10.0.0.9", undefined, false, "failed", "checksAfter", "2026-11-26T09:31:04Z", "2026-11-26T09:32:21Z"), mach("10.0.0.5", undefined, false, "skipped", "halted")] })];
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    const host = machineRows(table)[0]?.querySelector(".host");
    expect(host?.querySelector("b")?.textContent).toBe("alpha-w-009");
    expect(host?.querySelector(".mono")?.textContent).toBe("10.0.0.9");
    // A machine the cluster's read does not have keeps its address alone.
    expect(machineRows(table)[1]?.querySelector(".host")?.textContent).toBe("10.0.0.5");
  });

  it("counts and groups only the chosen machines: the one chosen worker goes alone, the rest are listed apart, last", async () => {
    ofCluster = machines;
    requests = [
      req({
        id: "ar-1",
        state: "failed",
        reason: "machineNotConfirmed",
        sentAt: "2026-11-26T09:31:01Z",
        endedAt: "2026-11-26T09:33:01Z",
        machines: [mach("10.0.0.7", "mc-1", true, "notChosen"), mach("10.0.0.8", "mc-2", false, "notChosen"), mach("10.0.0.9", "mc-3", false, "rolledBack", "gatesFailed", "2026-11-26T09:31:04Z", "2026-11-26T09:32:21Z")],
      }),
    ];
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    expect((await screen.findAllByText("Failed on machine 1 of 1")).length).toBeGreaterThan(0);
    expect(screen.queryByText(/of 3$/)).toBeNull();
    const text = table.textContent ?? "";
    const at = (s: string) => text.indexOf(s);
    expect(text).not.toContain("Control planes, one at a time");
    expect(at("First worker, alone")).toBeGreaterThanOrEqual(0);
    expect(at("10.0.0.9")).toBeGreaterThan(at("First worker, alone"));
    expect(at("Not chosen")).toBeGreaterThan(at("10.0.0.9"));
    expect(at("10.0.0.7")).toBeGreaterThan(at("Not chosen"));
    expect(at("10.0.0.8")).toBeGreaterThan(at("Not chosen"));
  });

  it("lists the machines in the order they ran when the report lists them otherwise", async () => {
    ofCluster = machines;
    requests = [
      req({
        id: "ar-1",
        state: "done",
        sentAt: "2026-11-26T09:31:01Z",
        endedAt: "2026-11-26T09:36:01Z",
        machines: [mach("10.0.0.8", "mc-2", false, "confirmed", undefined, "2026-11-26T09:34:00Z", "2026-11-26T09:35:00Z"), mach("10.0.0.9", "mc-3", false, "confirmed", undefined, "2026-11-26T09:31:04Z", "2026-11-26T09:32:21Z")],
      }),
    ];
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
    const text = table.textContent ?? "";
    const at = (s: string) => text.indexOf(s);
    expect(at("10.0.0.9")).toBeGreaterThan(at("First worker, alone"));
    expect(at("Workers, one at a time")).toBeGreaterThan(at("10.0.0.9"));
    expect(at("10.0.0.8")).toBeGreaterThan(at("Workers, one at a time"));
  });

  it("says a cancel that came after the end in one line", async () => {
    requests = [req({ id: "ar-1", state: "sent", sentAt: "2026-11-26T09:31:01Z" })];
    answer = () => json(409, { title: "Conflict", status: 409, conflict: "ended" });
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    expect((await screen.findByRole("status")).textContent).toContain("Taken by the agent");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect((await screen.findByRole("alert")).textContent).toBe("Not canceled. It ended before the cancel arrived: nothing to cancel.");
  });

  const ended: [string, Record<string, unknown>, string[], string[]][] = [
    [
      "done",
      { state: "done", endedAt: "2026-11-26T09:36:05Z", machines: [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "confirmed"), mach("10.0.0.3", "mc-3", false, "refused", "noChange")] },
      ["Applied version 4", "2 confirmed, 1 no change", "took 5 min 7 s"],
      [],
    ],
    [
      "failed, rolled back",
      { state: "failed", reason: "machineNotConfirmed", endedAt: "2026-11-26T09:34:33Z", machines: [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "rolledBack", "gatesFailed"), mach("10.0.0.3", "mc-3", false, "skipped", "halted")] },
      ["Failed on alpha-w-001: rolled back", "1 confirmed, 1 rolled back, 1 not reached"],
      ["Failed its checks within its try window", "kubectl --context KUBE_CONTEXT -n minosd-system get events --sort-by=.lastTimestamp | grep minosd-agent", "Fix the configuration and apply again", "The rollout stopped at alpha-w-001."],
    ],
    [
      "failed, refused before anything was sent",
      { state: "failed", reason: "machineNotConfirmed", machines: [mach("10.0.0.1", "mc-1", true, "refused", "fieldNotLive"), mach("10.0.0.2", "mc-2", false, "skipped", "halted"), mach("10.0.0.3", "mc-3", false, "skipped", "halted")] },
      ["Refused on alpha-cp-1: nothing changed"],
      ["Changes a field the agent may not change on a running machine.", "Set that field with talosctl"],
    ],
    [
      "failed, the configuration unknown",
      { state: "failed", reason: "machineNotConfirmed", machines: [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2\nrm -rf /", "mc-2", false, "failed", "rollbackNotSeen"), mach("10.0.0.3", "mc-3", false, "skipped", "halted")] },
      ["Failed on alpha-w-001: its configuration is unknown"],
      ["Check alpha-w-001 with talosctl before you apply again.", "wait for its window"],
    ],
    ["failed, the intent changed", { state: "failed", reason: "intentChanged" }, ["Not run", "The intent changed after the request.", "nothing changed"], ["Apply the new version."]],
    [
      "failed, stopped by a save",
      { state: "failed", reason: "intentChanged", machines: [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "rolledBack", "canceled"), mach("10.0.0.3", "mc-3", false, "skipped", "canceled")] },
      ["Stopped: the configuration was changed while it ran", "1 confirmed, 1 rolled back, 1 skipped"],
      ["alpha-w-001: Stopped after its try was sent: the configuration was changed while it ran.", "Not reached: the configuration was changed while the rollout ran.", "Apply the new one", "Stopped at machine 2 of 3"],
    ],
    [
      "canceled",
      { state: "canceled", reason: "canceled", canceledBy: { kind: "user", id: "us-2" }, machines: [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "rolledBack", "canceled"), mach("10.0.0.3", "mc-3", false, "skipped", "canceled")] },
      ["Canceled by user us-2", "1 confirmed, 1 rolled back, 1 skipped"],
      ["Apply again to finish."],
    ],
    [
      "lost",
      { state: "failed", reason: "agentLost", updatedAt: "2026-11-26T09:32:40Z", machines: [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "applying"), mach("10.0.0.3", "mc-3", false, "pending")] },
      ["Lost: no word from the agent for 10 min", "last report 09:32:40"],
      ["kubectl --context KUBE_CONTEXT -n minosd-system get pods", "Last reported under its try."],
    ],
    ["not taken", { state: "failed", reason: "notTaken" }, ["Not taken: nothing changed", "the agent did not ask for 10 min"], ["Check on the Attachment page"]],
  ];
  it.each(ended)("shows a request that ended %s at its own address, with what to do", async (_, over, line, todo) => {
    requests = [req({ id: "ar-5", sentAt: "2026-11-26T09:31:01Z", startedAt: "2026-11-26T09:31:02Z", endedAt: "2026-11-26T09:36:05Z", ...over })];
    hub();
    const { container } = show("/clusters/cl-a/intent/requests/ar-5");
    await screen.findByRole("heading", { name: /^Apply of v4/ });
    const state = container.querySelector(".stline");
    await waitFor(() => expect(state?.textContent).toContain(line[0]));
    for (const l of line) {
      expect(state?.textContent).toContain(l);
    }
    const area = container.querySelector(".ap")?.textContent ?? "";
    for (const t of todo) {
      expect(area).toContain(t);
    }
    expect(area.includes("What to do")).toBe(todo.length > 0);
    // Nothing a machine reported goes into a command unchecked.
    expect([...container.querySelectorAll("pre")].map((p) => p.textContent).join("\n")).not.toContain("rm -rf");
    // An end that is not done offers to apply again; a done one does not.
    expect(Boolean(screen.queryByRole("button", { name: / again…$/ }))).toBe(over.state !== "done");
  });

  it("names the window as 2 min or 5 in the confirmation", async () => {
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    expect(screen.getByText(/passes its checks within its window: 2\.5 min, or 5 when a control-plane pod restarts\./)).toBeTruthy();
    // One control plane, the first worker alone, one more worker: three steps of about 2 min.
    expect(screen.getByText(/About 2 to 5 min per machine\. 6 min in all\./)).toBeTruthy();
  });

  it("offers workers at a time and says the time before the button", async () => {
    served = [{ ...path, path: 'machine.nodeLabels."demo/x"' }];
    hub();
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    await screen.findByRole("heading", { name: "Apply version 4?" });
    expect(screen.getByText(/Control planes one at a time\./)).toBeTruthy();
    expect(screen.getByText(/A machine not kept stops every later batch/)).toBeTruthy();
    expect(screen.getByText(/Node labels and annotations only: no kubelet restart, about 15 s per machine\. 50 s in all\./)).toBeTruthy();
    expect((screen.getByRole("radio", { name: "1" }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("radio", { name: "10 %" }));
    answer = (s) => {
      if (s.method === "POST" && s.path === `${api}/clusters/cl-a/apply-requests`) {
        requests = [req({ id: "ar-9" })];
        return json(201, requests[0]);
      }
      return json(500, {});
    };
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 3 machines" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({ intentVersion: 4, workersAtOnce: "10%" });
  });

  it("keeps the version the confirmation opened with when a newer one is saved meanwhile", async () => {
    hub();
    answer = () => {
      current = { ...intent, version: 5, etag: "e-5" };
      return json(409, { title: "Conflict", status: 409, conflict: "intentNotCurrent" });
    };
    show("/clusters/cl-a/intent");
    fireEvent.click(await applyButton());
    fireEvent.click(await screen.findByRole("button", { name: "Apply version 4 to 3 machines" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Version 4 is no longer current: the intent is version 5 now.");
    await act(() => new Promise((r) => setTimeout(r, 50)));
    // Read again, the intent is version 5; the open confirmation still names, and would send, version 4.
    expect(screen.getByRole("heading", { name: "Apply version 4?" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Apply version 4 to 3 machines" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent.map((s) => s.body)).toEqual([{ intentVersion: 4 }, { intentVersion: 4 }]);
  });

  it("keeps a request in view at its own address when it ends", async () => {
    requests = [req({ id: "ar-1", state: "pending" })];
    answer = (s) => {
      if (s.path === `${api}/clusters/cl-a/apply-requests/ar-1/cancel`) {
        requests = [{ ...requests[0]!, state: "canceled", reason: "canceled", cancelRequested: true, canceledBy: { kind: "user", id: "us-2" }, endedAt: "2026-11-26T09:31:30Z" }];
        return json(200, requests[0]);
      }
      return json(500, {});
    };
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    expect((await screen.findByText(/Canceled by/)).textContent).toContain("user us-2");
    expect(seen.where).toBe("/clusters/cl-a/intent/requests/ar-1");
    expect(screen.getByText("Nothing was changed. Apply again when you are ready.")).toBeTruthy();
  });

  const canceled: [string, Machine[], string[], string[]][] = [
    ["before any machine", [], ["Nothing was changed."], ["try", "keeps version"]],
    ["with every machine not reached", [mach("10.0.0.1", "mc-1", true, "skipped", "canceled"), mach("10.0.0.2", "mc-2", false, "skipped", "canceled")], ["Nothing was changed."], ["try"]],
    [
      "after a machine was kept, with none under a try",
      [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "skipped", "canceled"), mach("10.0.0.3", "mc-3", false, "skipped", "canceled")],
      ["1 machine keeps version 4.", "2 machines were not touched.", "Apply again to finish."],
      ["try", "Nothing was changed"],
    ],
    [
      "with a machine taken back from its try",
      [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "rolledBack", "canceled"), mach("10.0.0.3", "mc-3", false, "skipped", "canceled")],
      ["1 machine keeps version 4. 1 machine that got a try runs its earlier configuration. 1 machine was not touched."],
      ["talosctl"],
    ],
    [
      "while the agent was sending",
      [mach("10.0.0.1", "mc-1", true, "confirmed"), mach("10.0.0.2", "mc-2", false, "failed", "canceled"), mach("10.0.0.3", "mc-3", false, "skipped", "canceled")],
      ["Check alpha-w-001 with talosctl before you apply again.", "Apply again to finish."],
      ["taken back"],
    ],
  ];
  it.each(canceled)("says what a cancel %s left, from its machines", async (_, machines, says, never) => {
    requests = [req({ id: "ar-5", state: "canceled", reason: "canceled", cancelRequested: true, canceledBy: { kind: "user", id: "us-2" }, endedAt: "2026-11-26T09:31:30Z", machines })];
    hub();
    const { container } = show("/clusters/cl-a/intent/requests/ar-5");
    await screen.findByText("What to do");
    const todo = container.querySelector(".todo")?.textContent ?? "";
    for (const t of says) {
      expect(todo).toContain(t);
    }
    for (const t of never) {
      expect(todo).not.toContain(t);
    }
  });

  it("gives a viewer a request to read, with no Cancel and no way to apply again", async () => {
    me = viewer;
    requests = [req({ id: "ar-1", state: "running", sentAt: now, machines: [mach("10.0.0.1", "mc-1", true, "applying", undefined, now)] }), req({ id: "ar-2", state: "failed", reason: "notTaken" })];
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    expect((await screen.findByRole("status")).textContent).toContain("Applying version 4");
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    cleanup();
    show("/clusters/cl-a/intent/requests/ar-2");
    expect((await screen.findByText("What to do"))).toBeTruthy();
    expect(screen.queryByRole("button", { name: /again…$/ })).toBeNull();
  });

  it("offers no way to apply again while applying is blocked", async () => {
    cluster = { ...baseCluster, apply: "report" };
    requests = [req({ id: "ar-2", state: "failed", reason: "notTaken" })];
    hub();
    show("/clusters/cl-a/intent/requests/ar-2");
    await screen.findByText("What to do");
    expect(screen.queryByRole("button", { name: /again…$/ })).toBeNull();
  });

  it.each([
    ["no answer", () => Promise.reject(new TypeError("network down")), "Not sent: the hub did not answer."],
    ["a 500", () => json(500, { title: "Internal Server Error", status: 500, detail: "store: disk full" }), "Not sent: the hub answered 500."],
    ["a 403", () => json(403, { title: "Forbidden", status: 403 }), "Not sent: your role does not allow it."],
  ])("says no answer only when there was none: %s", async (_, fail, words) => {
    requests = [req({ id: "ar-1", state: "sent", sentAt: now })];
    answer = fail as unknown as (s: Sent) => Response;
    hub();
    show("/clusters/cl-a/intent/requests/ar-1");
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    expect((await screen.findByRole("alert")).textContent).toBe(`Not canceled. ${words}`);
  });

  it("says a request that could not be read, and offers no Apply meanwhile", async () => {
    hub();
    show("/clusters/cl-a/intent/requests/ar-broken");
    expect((await screen.findByText(/This apply request was not read/)).textContent).toBe("This apply request was not read: the hub answered 500.");
    expect(screen.queryByRole("button", { name: /^Apply version/ })).toBeNull();
  });

  it("says a request the hub no longer keeps", async () => {
    hub();
    show("/clusters/cl-a/intent/requests/ar-gone");
    expect((await screen.findByText(/no apply request with this id/)).textContent).toContain("newest 100");
  });
});

describe("before applying", () => {
  it("shows Apply disabled and not primary while applying is off, with the reason beside it, and no setting in the tab", async () => {
    cluster = { ...baseCluster, apply: "report" };
    hub();
    show("/clusters/cl-a/intent");
    const btn = (await applyButton()) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    expect(btn.className).not.toContain("primary");
    const why = screen.getByText("Applying is paused (Management: on · applying paused).");
    expect(btn.getAttribute("aria-describedby")).toBe(why.id);
    expect(btn.parentElement).toBe(why.parentElement);
    expect(screen.queryByRole("radio")).toBeNull();
    expect(screen.getByRole("table", { name: "Declared" }).textContent).toContain("Applyingreport only");
    expect(screen.getByRole("table", { name: "Declared" }).textContent).not.toContain("Agent");
    fireEvent.keyDown(document.body, { key: "a" });
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(screen.queryByRole("heading", { name: "Apply version 4?" })).toBeNull();
    // One way to resume: the header switch, on the Attachment page the reason links to; nothing is written here.
    const resume = screen.getByRole("link", { name: "Resume it on the Attachment tab" });
    expect(resume.getAttribute("href")).toBe("/clusters/cl-a/attachment");
    expect(resume.parentElement).toBe(why.parentElement);
    expect(screen.queryByRole("button", { name: "Resume applying" })).toBeNull();
    expect(sent).toEqual([]);
    // A viewer gets the plain reason, no link.
    cleanup();
    me = viewer;
    show("/clusters/cl-a/intent");
    await screen.findByText("Your role views only: an operator of the cluster applies.");
    expect(screen.queryByRole("link", { name: "Resume it on the Attachment tab" })).toBeNull();
  });

  it("is primary and names the machines when it can be pressed", async () => {
    hub();
    show("/clusters/cl-a/intent");
    const btn = (await applyButton()) as HTMLButtonElement;
    expect(btn.disabled).toBe(false);
    expect(btn.className).toContain("primary");
    expect(btn.getAttribute("aria-describedby")).toBeNull();
    expect(screen.getByRole("table", { name: "Declared" }).textContent).toContain("Applyingon request");
  });

  it("shows an observed cluster's intent as a comparison only: nothing of applying", async () => {
    cluster = { ...baseCluster, attachment: { ...baseCluster.attachment, mode: "observe" } };
    requests = [req({ id: "ar-1", state: "failed", reason: "agentObserves" }), req({ id: "ar-2", state: "pending" })];
    hub();
    const { container } = show("/clusters/cl-a/intent");
    expect(await screen.findByText("Compared only: this cluster is observed, nothing is applied.")).toBeTruthy();
    await screen.findAllByText("alpha-w-001");
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.queryByRole("button", { name: /^Apply version/ })).toBeNull();
    expect(screen.queryByRole("radio")).toBeNull();
    expect(screen.queryByRole("table", { name: "Apply requests, newest first" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(container.textContent).not.toMatch(/Apply requests|Applying|manage|minosd-system/);
    expect(screen.getByRole("link", { name: /^Change…/ })).toBeTruthy();
    expect(seen.where).toBe("/clusters/cl-a/intent");
    fireEvent.keyDown(document.body, { key: "a" });
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(screen.queryByRole("heading", { name: "Apply version 4?" })).toBeNull();
    cleanup();
    show("/clusters/cl-a/intent/requests");
    expect(await screen.findByText("Compared only: this cluster is observed, nothing is applied.")).toBeTruthy();
    expect(screen.queryByRole("table", { name: "Apply requests, newest first" })).toBeNull();
  });

  it("gives a viewer the facts and no control", async () => {
    me = viewer;
    hub();
    show("/clusters/cl-a/intent");
    expect(await screen.findByText("Your role views only: an operator of the cluster applies.")).toBeTruthy();
    expect(screen.queryByRole("radio")).toBeNull();
    expect(screen.queryByRole("button", { name: /^Apply version/ })).toBeNull();
    expect(screen.getByRole("table", { name: "Declared" }).textContent).toContain("Applyingon request");
  });

  it("disables Apply when every compared node is invalid for a path, saying nothing would be applied", async () => {
    const bad = (id: string, host: string) => ({ ...report(id, host, "invalid"), paths: [{ document: "v1alpha1", path: "machine.time.servers", state: "invalid", message: "the patched configuration fails Talos validation at machine.time" }] });
    reports.splice(0, reports.length, bad("mc-1", "alpha-cp-1"), bad("mc-2", "alpha-w-001"), bad("mc-3", "alpha-w-002"));
    served = [{ ...path, matches: 0, differs: 0, invalid: 3 }];
    try {
      hub();
      show("/clusters/cl-a/intent");
      const btn = (await applyButton()) as HTMLButtonElement;
      await waitFor(() => expect(btn.disabled).toBe(true));
      expect(btn.className).not.toContain("primary");
      const why = screen.getByText("1 path is invalid on every node: nothing would be applied.");
      expect(why.className).toBe("no");
      expect(btn.getAttribute("aria-describedby")).toBe(why.id);
      fireEvent.keyDown(document.body, { key: "a" });
      await act(() => new Promise((r) => setTimeout(r, 20)));
      expect(screen.queryByRole("heading", { name: "Apply version 4?" })).toBeNull();
    } finally {
      reports.splice(0, reports.length, report("mc-1", "alpha-cp-1", "matches"), report("mc-2", "alpha-w-001", "differs"), report("mc-3", "alpha-w-002", "matches"));
    }
  });

  it("keeps Apply pressable when a node can still take the intent", async () => {
    const bad = (id: string, host: string) => ({ ...report(id, host, "invalid"), paths: [{ document: "v1alpha1", path: "machine.time.servers", state: "invalid", message: "x" }] });
    reports.splice(0, reports.length, bad("mc-1", "alpha-cp-1"), bad("mc-2", "alpha-w-001"), report("mc-3", "alpha-w-002", "differs"));
    try {
      hub();
      show("/clusters/cl-a/intent");
      await screen.findAllByText("alpha-w-002");
      expect(((await applyButton()) as HTMLButtonElement).disabled).toBe(false);
      expect(screen.queryByText(/nothing would be applied/)).toBeNull();
    } finally {
      reports.splice(0, reports.length, report("mc-1", "alpha-cp-1", "matches"), report("mc-2", "alpha-w-001", "differs"), report("mc-3", "alpha-w-002", "matches"));
    }
  });
});

describe("who", () => {
  it("names the person who saved the intent and who asked, and falls back to the id", async () => {
    current = { ...intent, savedBy: { kind: "user", id: "us-1", name: "ada@example.com" } as typeof intent.savedBy };
    requests = [req({ id: "ar-1", state: "failed", reason: "notTaken", requestedBy: { kind: "user", id: "us-2", name: "Grace" } })];
    hub();
    show("/clusters/cl-a/intent");
    const declared = await screen.findByRole("table", { name: "Declared" });
    // The name first, the id beside it: the name is as the provider sent it.
    expect(declared.textContent).toContain("Byada@example.com user us-1");
    expect(within(declared).getByText("user us-1").className).toContain("dim");
    cleanup();
    show("/clusters/cl-a/intent/requests/ar-1");
    // The page's line of facts names the person too; the Details card's row is the last.
    expect((await screen.findAllByText("Grace")).at(-1)?.parentElement?.textContent).toMatch(/^Grace user us-2 · /);
    cleanup();
    show("/clusters/cl-a/intent/requests");
    expect((await screen.findByText("Grace")).getAttribute("title")).toBe("user us-2");
    cleanup();
    current = intent;
    requests = [req({ id: "ar-1", state: "failed", reason: "notTaken" })];
    show("/clusters/cl-a/intent");
    expect((await screen.findByRole("table", { name: "Declared" })).textContent).toContain("Byuser us-1");
    cleanup();
    show("/clusters/cl-a/intent/requests/ar-1");
    expect((await screen.findAllByText("user us-2")).at(-1)?.parentElement?.textContent).toMatch(/^user us-2 · /);
  });
});

describe("an invalid path", () => {
  const labels = 'machine.nodeLabels."demo/patched"';
  const msg = "the patched configuration fails Talos validation at machine.nodeLabels";
  const text = 'machine:\n  nodeLabels:\n    demo/patched: "yes"\n  time:\n    servers: [time.example]\n';
  const inval = (id: string, host: string, talos: string) => ({ ...report(id, host, "invalid"), talosVersion: talos, paths: [{ document: "v1alpha1", path: labels, state: "invalid", message: msg }] });

  it("shows the agent's message under the path, and where Talos 1.14 moved the field, with the owner's block there", async () => {
    current = { ...intent, patches: text };
    reports.splice(0, reports.length, inval("mc-1", "alpha-cp-1", "v1.14.5"), inval("mc-2", "alpha-w-001", "v1.13.12"), inval("mc-3", "alpha-w-002", "v1.14.5"));
    try {
      served = [{ position: 1, document: "v1alpha1", path: labels, matches: 0, differs: 0, absent: 0, invalid: 3, notCompared: 0 }];
      hub();
      const { container } = show("/clusters/cl-a/intent");
      const row = (await screen.findByText(msg)).closest("details")!;
      // Open from the start, so the message is in view under the path.
      expect(row.open).toBe(true);
      expect(row.querySelector("summary")?.textContent).toContain(labels);
      expect(row.textContent).toContain("On Talos 1.14 node labels are in the KubeNodeConfig document:");
      expect([...container.querySelectorAll(".paths pre")].map((p) => p.textContent)).toEqual(['apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  demo/patched: "yes"']);
    } finally {
      reports.splice(0, reports.length, report("mc-1", "alpha-cp-1", "matches"), report("mc-2", "alpha-w-001", "differs"), report("mc-3", "alpha-w-002", "matches"));
    }
  });

  it("names no move on a line older than the move", async () => {
    current = { ...intent, patches: text };
    reports.splice(0, reports.length, inval("mc-2", "alpha-w-001", "v1.13.12"));
    try {
      served = [{ position: 1, document: "v1alpha1", path: labels, matches: 0, differs: 0, absent: 0, invalid: 1, notCompared: 0 }];
      hub();
      const { container } = show("/clusters/cl-a/intent");
      await screen.findByText(msg);
      expect(container.textContent).not.toContain("KubeNodeConfig");
    } finally {
      reports.splice(0, reports.length, report("mc-1", "alpha-cp-1", "matches"), report("mc-2", "alpha-w-001", "differs"), report("mc-3", "alpha-w-002", "matches"));
    }
  });
});

describe("a refused apply", () => {
  const msg = "the patched configuration fails Talos validation at machine.nodeLabels";
  const refusedReq = () =>
    req({
      id: "ar-7", state: "failed", reason: "machineNotConfirmed", sentAt: now, endedAt: "2026-11-26T09:31:10Z",
      machines: [mach("10.0.0.1", "mc-1", true, "refused", "intentInvalid", now, now), mach("10.0.0.2", "mc-2", false, "skipped", "halted"), mach("10.0.0.3", "mc-3", false, "skipped", "halted")],
    });
  const withMessage = () => {
    const r = report("mc-1", "alpha-cp-1", "invalid");
    return { ...r, paths: [{ document: "v1alpha1", path: 'machine.nodeLabels."demo/patched"', state: "invalid", message: msg }, { document: "v1alpha1", path: "machine.time.servers", state: "matches" }] };
  };

  it("says in the machine's row why the intent is invalid there, names the rest not reached, and offers Change…", async () => {
    requests = [refusedReq()];
    reports.splice(0, 1, withMessage());
    try {
      hub();
      const { container } = show("/clusters/cl-a/intent/requests/ar-7");
      const table = await screen.findByRole("table", { name: "Machines, in the order the agent takes them" });
      const rows = machineRows(table);
      await waitFor(() => expect(rows[0]?.textContent).toContain(msg));
      expect(rows[0]?.textContent).toContain("The intent is invalid on this machine.");
      expect(rows[0]?.textContent).toContain("On Talos 1.14 node labels are in KubeNodeConfig.");
      expect(rows[1]?.textContent).toContain("not reached");
      expect(rows[1]?.textContent).not.toContain("skipped");
      expect(rows[1]?.textContent).toContain("The rollout stopped at alpha-cp-1.");
      const edit = container.querySelector<HTMLAnchorElement>(".ap .panel .acts a");
      expect(edit?.textContent).toBe("Change…");
      expect(edit?.className).toBe("btn primary");
      expect(edit?.getAttribute("href")).toBe("/clusters/cl-a/intent/edit");
      expect(screen.queryByRole("button", { name: /again…$/ })).toBeNull();
    } finally {
      reports.splice(0, 1, report("mc-1", "alpha-cp-1", "matches"));
    }
  });

  it("names the document to write when Talos 1.14 refuses the API server's section of the machine configuration", async () => {
    requests = [refusedReq()];
    const r = report("mc-1", "alpha-cp-1", "invalid");
    reports.splice(0, 1, { ...r, paths: [{ document: "v1alpha1", path: "cluster.apiServer.extraArgs.audit-log-maxage", state: "invalid", message: "the patched configuration fails Talos validation at cluster.apiServer" }] });
    try {
      hub();
      show("/clusters/cl-a/intent/requests/ar-7");
      await screen.findByText("What to do");
      await waitFor(() => expect(document.querySelector(".todo")?.textContent).toContain("Write it in a KubeAPIServerConfig document, as the row says, and apply the new version."));
      const rows = machineRows(await screen.findByRole("table", { name: "Machines, in the order the agent takes them" }));
      expect(rows[0]?.textContent).toContain("On Talos 1.14 the API server's arguments are in KubeAPIServerConfig.");
    } finally {
      reports.splice(0, 1, report("mc-1", "alpha-cp-1", "matches"));
    }
  });

  it("gives the Events command with the cluster's kube context, changed in place and kept per cluster", async () => {
    localStorage.removeItem("minosd.kubeContext.cl-a");
    requests = [refusedReq()];
    hub();
    const { container } = show("/clusters/cl-a/intent/requests/ar-7");
    await screen.findByText("What to do");
    const cmd = () => container.querySelector(".todo pre")?.textContent;
    expect(cmd()).toBe("kubectl --context KUBE_CONTEXT -n minosd-system get events --sort-by=.lastTimestamp | grep minosd-agent");
    fireEvent.click(screen.getByRole("button", { name: "Change" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Kube context" }), { target: { value: "prod west" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(cmd()).toBe("kubectl --context 'prod west' -n minosd-system get events --sort-by=.lastTimestamp | grep minosd-agent");
    expect(localStorage.getItem("minosd.kubeContext.cl-a")).toBe("prod west");
    localStorage.removeItem("minosd.kubeContext.cl-a");
  });
});

describe("the history", () => {
  const many = [
    req({ id: "ar-3", state: "failed", reason: "machineNotConfirmed", createdAt: "2026-11-26T09:30:58Z", endedAt: "2026-11-26T09:34:33Z" }),
    req({ id: "ar-2", state: "done", createdAt: "2026-11-25T16:02:00Z", endedAt: "2026-11-25T16:07:07Z" }),
    req({ id: "ar-1", state: "canceled", reason: "canceled", createdAt: "2026-11-24T11:20:00Z" }),
    req({ id: "ar-0", state: "failed", reason: "notTaken", createdAt: "2026-11-23T10:15:00Z" }),
  ];

  it("lists the newest requests on their own page, each opening its request", async () => {
    requests = many;
    hub();
    show("/clusters/cl-a/intent/requests");
    const table = await screen.findByRole("table", { name: "Apply requests, newest first" });
    expect(within(table).getAllByRole("row")).toHaveLength(5);
    expect(within(table).getAllByRole("row")[1]?.textContent).toContain("A machine was not kept.");
    fireEvent.click(within(table).getAllByRole("link")[0]!);
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/intent/requests/ar-3"));
    expect(await screen.findByRole("heading", { name: "Apply of v4" })).toBeTruthy();
  });

  it("filters by state on the server, with the filter in the address", async () => {
    requests = many;
    hub();
    show("/clusters/cl-a/intent/requests");
    await screen.findByRole("button", { name: "Failed" });
    fireEvent.click(screen.getByRole("button", { name: "Failed" }));
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/intent/requests?state=failed"));
    await waitFor(() => expect(listed.at(-1)?.getAll("state").join(",")).toBe("failed"));
    expect(screen.getByRole("button", { name: "Failed" }).getAttribute("aria-pressed")).toBe("true");
    const rows = within(screen.getByRole("table", { name: "Apply requests, newest first" })).getAllByRole("row").slice(1);
    expect(rows.map((r) => r.textContent?.includes("failed"))).toEqual([true, true]);
  });
});


describe("a machine's log", () => {
  const at = (s: number) => new Date(Date.parse("2026-11-26T09:31:00Z") + s * 1000).toISOString();
  const steps = [
    { step: "planned", outcome: "done", at: at(0) },
    { step: "built", outcome: "done", at: at(1), paths: [{ document: "v1alpha1", path: "machine.time.servers" }, { document: "v1alpha1", path: "machine.sysctls.gone", talosDefault: true }] },
    { step: "sentTry", outcome: "done", at: at(2), seconds: 150 },
    { step: "checksAfter", outcome: "failed", at: at(90), reason: "gatesFailed", gate: "kubeletNotReady", gateMachine: "10.0.0.8" },
    { step: "rolledBack", outcome: "done", at: at(180), reason: "gatesFailed" },
    { step: "rebooted", outcome: "maybe", at: at(181), gate: "diskFull" },
  ];
  const withLog = { ...mach("10.0.0.8", "mc-2", false, "rolledBack", "gatesFailed", at(0), at(180)), steps, stepsLeftOut: 1 };

  it("opens from the machine's row to the agent's steps with times, lengths and marks, and for a machine that ended badly the command for the agent's log with the cluster's context", async () => {
    requests = [req({ id: "ar-6", state: "failed", reason: "machineNotConfirmed", sentAt: at(-2), startedAt: at(-1), endedAt: at(181), machines: [mach("10.0.0.7", "mc-1", true, "confirmed"), withLog] })];
    hub();
    const { container } = show("/clusters/cl-a/intent/requests/ar-6");
    const button = await screen.findByRole("button", { name: "Steps (7)" });
    // The machine the rollout stopped on is open from the start, and only the machine with a log has the button.
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getAllByRole("button", { name: /^Steps / })).toHaveLength(1);
    const list = await screen.findByRole("list", { name: /^Steps of / });
    // Each line as its point's tone, the outcome its point is named by, and its text; the mark is a drawn icon.
    const lines = within(list)
      .getAllByRole("listitem")
      .map((li) => {
        const dot = li.querySelector(".dot");
        expect(dot?.querySelector("svg.mk")).toBeTruthy();
        expect(dot?.textContent).toBe("");
        return `${li.className}|${dot?.getAttribute("aria-label") ?? ""}|${li.textContent ?? ""}`;
      });
    expect(lines).toEqual([
      // A step is told when it ends: each with how long it took, since the one before; the paths and the try's window beneath the name.
      "ok|done|Judged before any machine changed09:31:00",
      // A path the change takes back to Talos's default says so.
      "ok|done|Built the change2 paths: machine.time.servers, machine.sysctls.gone (back to Talos's default)09:31:01 · 1 s",
      "ok|done|Sent in try modeTalos takes it back after 150 s unless kept09:31:02 · 1 s",
      "crit|failed|Checks after: alpha-w-001 kubelet NotReady09:32:30 · 1 min 28 s",
      "back|done|The machine runs its earlier configuration09:34:00 · 1 min 30 s",
      // A step, an outcome and a gate this console does not know: shown by their own words.
      "|maybe|rebooted: diskFull09:34:01 · 1 s",
    ]);
    const area = container.querySelector(".tlw")?.textContent ?? "";
    expect(area).toContain("1 step before the last left out.");
    expect(area).toContain("Talos's own messages are not sent to minosd.");
    const cmd = [...container.querySelectorAll(".tlw pre")].map((p) => p.textContent);
    expect(cmd).toEqual([`kubectl --context KUBE_CONTEXT -n minosd-system logs deploy/minosd-agent | grep -F '"machine":"10.0.0.8"'`]);
    fireEvent.click(button);
    await waitFor(() => expect(container.querySelector(".atl")).toBeNull());
  });

  it("heads a finished apply with a sentence, and gives a machine that went well its steps without the log command", async () => {
    const ok = { ...mach("10.0.0.7", "mc-1", true, "refused", "noChange", at(0), at(0)), steps: [{ step: "planned", outcome: "done", at: at(0), reason: "noChange" }] };
    requests = [req({ id: "ar-8", state: "done", sentAt: at(-2), startedAt: at(-1), endedAt: at(5), machines: [ok, mach("10.0.0.8", "mc-2", false, "confirmed")] })];
    hub();
    const { container } = show("/clusters/cl-a/intent/requests/ar-8");
    expect((await screen.findByRole("region", { name: "Progress" })).textContent).toContain("Done on all 2 machines");
    expect(container.querySelector(".cnts")?.textContent).toBe("1 kept1 no change");
    fireEvent.click(await screen.findByRole("button", { name: "Steps (1)" }));
    await screen.findByRole("list", { name: /^Steps of / });
    expect(container.querySelector(".tlw pre")).toBeNull();
  });

  it("shows a machine of an older agent, which sends no log, by its state and reason only", async () => {
    requests = [req({ id: "ar-7", state: "failed", reason: "machineNotConfirmed", machines: [mach("10.0.0.8", "mc-2", false, "rolledBack", "gatesFailed")] })];
    hub();
    show("/clusters/cl-a/intent/requests/ar-7");
    await screen.findAllByText(/Failed its checks within its try window/);
    expect(screen.queryByRole("button", { name: /^Steps / })).toBeNull();
  });
});
