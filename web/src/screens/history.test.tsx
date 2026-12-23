// A cluster's Activity against a stand-in for the hub: one row per entry in
// words, its details opened below it, the mark of a change made past minosd, the diff of two kept versions made
// in the browser, the filter by kind sent to the hub, and the empty state.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterHistory, { versionText } from "./ClusterHistory";

const api = "/api/v1alpha1";
const now = "2026-11-26T20:44:00Z";

const cluster = {
  id: "cl-a",
  name: "alpha",
  labels: {},
  etag: "1",
  createdAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.37.2", health: "healthy", machines: { total: 2, controlPlane: 1, worker: 1, ready: 2 } },
};

const ada = { kind: "user", id: "us-1", name: "ada@example.org" };

const feed = [
  {
    kind: "change",
    id: "ch-9",
    at: "2026-11-26T21:00:00Z",
    machineId: "mc-2",
    paths: [{ path: "machine.kubelet.extraArgs.max-pods", name: "The extraArgs field is used to provide additional flags to the kubelet: max-pods", change: "changed" }],
    pathsLeftOut: 0,
    throughMinosd: false,
  },
  {
    kind: "apply",
    id: "ar-1",
    at: "2026-11-26T20:41:00Z",
    request: {
      id: "ar-1",
      clusterId: "cl-a",
      intentVersion: 2,
      state: "done",
      cancelRequested: false,
      requestedBy: ada,
      createdAt: "2026-11-26T20:41:00Z",
      updatedAt: now,
      startedAt: "2026-11-26T20:41:00Z",
      endedAt: "2026-11-26T20:44:05Z",
      machines: [
        { machine: "10.7.0.2", machineId: "mc-2", controlPlane: false, state: "confirmed" },
        { machine: "10.7.0.9", controlPlane: true, state: "confirmed" },
        { machine: "10.7.0.3", controlPlane: false, state: "notChosen" },
      ],
    },
  },
  {
    kind: "version",
    id: "version-2",
    at: "2026-11-26T20:40:00Z",
    version: 2,
    savedBy: ada,
    comparedWith: 1,
    paths: [
      { document: "v1alpha1", path: "machine.certSANs", name: "Extra certificate subject alternative names for the machine’s certificate", change: "changed", value: '["b.example"]' },
      { document: "v1alpha1", path: 'machine.sysctls."net.ipv4.ip_forward"', change: "removed" },
    ],
    pathsLeftOut: 2,
  },
  { kind: "version", id: "version-1", at: "2026-11-26T20:07:00Z", version: 1, savedBy: ada, paths: [], pathsLeftOut: 0 },
];

const versions: Record<string, object> = {
  "1": { id: "cl-a@1", clusterId: "cl-a", version: 1, patches: 'machine:\n  certSANs: [a.example]\n  sysctls:\n    net.ipv4.ip_forward: "1"\n', savedBy: ada, savedAt: "2026-11-26T20:07:00Z", layers: [] },
  "2": {
    id: "cl-a@2",
    clusterId: "cl-a",
    version: 2,
    patches: "machine:\n  certSANs: [b.example]\n",
    savedBy: ada,
    savedAt: "2026-11-26T20:40:00Z",
    layers: [{ id: "ly-1", target: { kind: "role", role: "worker" }, patches: "machine:\n  install:\n    wipe: false\n", position: 1, savedBy: ada, savedAt: now }],
  },
};

let shown: object[] = feed;
const asked: URL[] = [];
const operator = { kind: "user", id: "us-8", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }] };
/** Who the stand-in says the caller is: the hub gives a version's text to an operator only. */
let me: object = operator;

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string | URL | Request) => {
      const url = new URL(String(input), location.origin);
      asked.push(url);
      const path = url.pathname;
      const ok = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
      if (path === `${api}/clusters/cl-a`) return ok(cluster);
      if (path === `${api}/me`) return ok(me);
      if (path === `${api}/clusters/cl-a/history`) {
        const kinds = url.searchParams.getAll("kind");
        return ok({ items: kinds.length ? shown.filter((e) => kinds.includes((e as { kind: string }).kind)) : shown });
      }
      if (path.startsWith(`${api}/clusters/cl-a/intent/versions/`)) return ok(versions[path.slice(path.lastIndexOf("/") + 1)]);
      if (path === `${api}/clusters/cl-a/machines`) return ok({ items: [{ id: "mc-2", clusterId: "cl-a", hostname: "worker-2", addresses: [], role: "worker", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } }, { id: "mc-3", clusterId: "cl-a", hostname: "cp-1", addresses: ["10.7.0.9"], role: "controlplane", stage: "running", ready: true, lastSeenAt: now, versions: { talos: "v1.14.5", extensions: [] } }] });
      return ok({ items: [] });
    }),
  );
}

function show(path = "/clusters/cl-a/history") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/clusters/:id/history" element={<ClusterHistory />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  shown = feed;
  asked.length = 0;
  me = operator;
});

/** Every row of the table opened, then each entry's text: its row and the details below it. */
async function entriesOpened(): Promise<string[]> {
  const table = await screen.findByRole("table", { name: "Activity of alpha" });
  await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(4));
  await waitFor(() => expect(within(table).getAllByText("worker-2").length).toBeGreaterThan(0));
  for (const b of within(table).getAllByRole("button", { name: /^Details of / })) {
    fireEvent.click(b);
  }
  return [...table.querySelectorAll("tbody > tr.ev")].map((tr) => `${tr.textContent ?? ""} ${tr.nextElementSibling?.classList.contains("xrow") ? (tr.nextElementSibling.textContent ?? "") : ""}`);
}

describe("the Activity page", () => {
  it("says a machine that joined or left, by its name then, without the mark of a change made past minosd", async () => {
    hub();
    shown = [
      { kind: "change", id: "ch-9", at: "2026-12-12T10:02:00Z", machineId: "mc-9", paths: [], pathsLeftOut: 0, throughMinosd: false, membership: { event: "left", hostname: "worker-9", role: "worker", talos: "v1.14.7" } },
      { kind: "change", id: "ch-8", at: "2026-12-12T10:01:00Z", machineId: "mc-8", paths: [], pathsLeftOut: 0, throughMinosd: false, membership: { event: "joined", hostname: "worker-8", role: "worker", talos: "v1.14.5", olderTalos: true } },
      { kind: "change", id: "ch-7", at: "2026-12-12T10:00:00Z", machineId: "mc-3", paths: [], pathsLeftOut: 0, throughMinosd: false, membership: { event: "joined", hostname: "cp-1", role: "controlplane", talos: "v1.14.7" } },
    ];
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(3));
    const rows = [...table.querySelectorAll("tbody > tr.ev")];
    expect(rows[0]!.textContent).toContain("Machine left");
    expect(rows[0]!.textContent).toContain("worker · was on Talos v1.14.7");
    expect(rows[0]!.textContent).toContain("worker-9");
    expect(rows[0]!.textContent).toContain("Left");
    expect(rows[1]!.textContent).toContain("Machine joined on an older Talos");
    expect(rows[1]!.textContent).toContain("Older Talos");
    expect(rows[2]!.textContent).toContain("control plane · Talos v1.14.7");
    for (const r of rows) {
      expect(r.classList.contains("hl")).toBe(false);
      expect(r.textContent).not.toContain("by hand");
    }
  });

  it("says each entry in words, newest first, with the mark of a change made past minosd", async () => {
    hub();
    show();
    const entries = await entriesOpened();
    expect(entries).toHaveLength(4);
    expect(entries[0]).toContain("Changed by hand, not through minosd");
    expect(entries[0]).toContain("worker-2");
    expect(entries[0]).toContain("values not shown");
    expect(entries[1]).toContain("Apply of version 2");
    expect(entries[1]).toContain("on 2 machines");
    expect(entries[1]).toContain("took 3 min 5 s");
    expect(entries[1]).not.toContain("10.7.0.3");
    // A machine of the apply by its hostname, its address beside it: found by its id, or by its address.
    expect(entries[1]).toContain("worker-2 10.7.0.2");
    expect(entries[1]).toContain("cp-1 10.7.0.9");
    expect(entries[2]).toContain("Version 2 saved");
    expect(entries[2]).toContain("Extra certificate subject alternative names for the machine’s certificate changed = [\"b.example\"]");
    // No name in the schema: the path stands, and a removed path has no value.
    expect(entries[2]).toContain('machine.sysctls."net.ipv4.ip_forward" removed');
    expect(entries[2]).not.toContain('"1"');
    expect(entries[2]).toContain("and 2 paths more");
    expect(entries[2]).toContain("Diff with 1");
    expect(entries[3]).toContain("Version 1 saved");
    expect(entries[3]).not.toContain("Diff with");
  });

  it("opens an entry's details below its row, and closes them again", async () => {
    hub();
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    const open = await within(table).findByRole("button", { name: /^Details of Version 2 saved/ });
    expect(open.getAttribute("aria-expanded")).toBe("false");
    expect(table.querySelectorAll("tr.xrow")).toHaveLength(0);
    fireEvent.click(open);
    expect(open.getAttribute("aria-expanded")).toBe("true");
    expect(table.querySelectorAll("tr.xrow")).toHaveLength(1);
    fireEvent.click(open);
    expect(table.querySelectorAll("tr.xrow")).toHaveLength(0);
  });

  it("opens an entry's details on a click anywhere on its row, and closes them on a second", async () => {
    hub();
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    const open = await within(table).findByRole("button", { name: /^Details of Version 2 saved/ });
    const row = open.closest("tr");
    const cell = row?.querySelector("td.when");
    if (!row || !cell) {
      throw new Error("no row");
    }
    fireEvent.click(cell);
    expect(open.getAttribute("aria-expanded")).toBe("true");
    expect(row.nextElementSibling?.classList.contains("xrow")).toBe(true);
    // The button inside the row is the row's own: one click on it toggles once, not twice.
    fireEvent.click(open);
    expect(open.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(cell);
    fireEvent.click(cell);
    expect(table.querySelectorAll("tr.xrow")).toHaveLength(0);
    // A click with a modifier key is left to the browser.
    fireEvent.click(cell, { ctrlKey: true });
    expect(table.querySelectorAll("tr.xrow")).toHaveLength(0);
  });

  it("diffs two kept versions in the browser, from two reads", async () => {
    hub();
    show();
    await entriesOpened();
    fireEvent.click(await screen.findByRole("button", { name: "Diff with 1" }));
    const pre = await screen.findByLabelText(/Version 1 to 2/);
    const lines = (pre.textContent ?? "").split("\n").filter(Boolean);
    expect(lines).toEqual([
      "  machine:",
      "-   certSANs: [a.example]",
      "-   sysctls:",
      '-     net.ipv4.ip_forward: "1"',
      "+   certSANs: [b.example]",
      "+ # layer ly-1, role worker",
      "+ machine:",
      "+   install:",
      "+     wipe: false",
    ]);
    const read = asked.filter((u) => u.pathname.includes("/intent/versions/")).map((u) => u.pathname.slice(u.pathname.lastIndexOf("/") + 1));
    expect(read.sort()).toEqual(["1", "2"]);
    expect(pre.querySelectorAll(".add")).toHaveLength(5);
    expect(pre.querySelectorAll(".del")).toHaveLength(3);
  });

  it("shows a version's text, its layers under a comment", async () => {
    hub();
    show();
    await entriesOpened();
    const texts = await screen.findAllByRole("button", { name: "Text" });
    fireEvent.click(texts[1] as HTMLElement); // the version's own, after the apply's
    const pre = await screen.findByLabelText("Version 2");
    expect(pre.textContent).toBe("machine:\n  certSANs: [b.example]\n# layer ly-1, role worker\nmachine:\n  install:\n    wipe: false\n");
  });

  it("tells a viewer, whom the hub gives no text, that operators read it", async () => {
    me = { kind: "user", id: "us-9", grants: [{ role: "viewer", scope: "clusters", clusterIds: ["cl-a"] }] };
    hub();
    show();
    await entriesOpened();
    const texts = await screen.findAllByRole("button", { name: "Text" });
    fireEvent.click(texts[1] as HTMLElement);
    expect(await screen.findByText("Only operators and admins of this cluster read the text of a version.")).toBeTruthy();
    expect(screen.queryByLabelText("Version 2")).toBeNull();
  });

  it("asks the hub for one kind when a filter is chosen", async () => {
    hub();
    show();
    await screen.findByRole("table", { name: "Activity of alpha" });
    fireEvent.click(screen.getByRole("button", { name: "Changes" }));
    await waitFor(() => expect(asked.some((u) => u.pathname.endsWith("/history") && u.searchParams.getAll("kind").join() === "change")).toBe(true));
    expect(screen.getByRole("button", { name: "Changes" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("lists the changes an upgrade made inside its entry, and one in its time that is not its own on its own", async () => {
    shown = [
      {
        kind: "change",
        id: "ch-20",
        at: "2026-11-26T21:03:00Z",
        machineId: "mc-3",
        paths: [{ path: "machine.certSANs", change: "added" }],
        pathsLeftOut: 0,
        throughMinosd: false,
      },
      {
        kind: "upgrade",
        id: "ur-1",
        at: "2026-11-26T21:00:00Z",
        request: {
          id: "ur-1",
          clusterId: "cl-a",
          kind: "kubernetes",
          toVersion: "v1.37.3",
          allowPreRelease: false,
          drain: true,
          drainTimeoutSeconds: 600,
          pauseAfterFirstWorker: false,
          pauseAfterEachStep: false,
          runsWithoutPauses: false,
          allowTwoControlPlanes: false,
          schematicOverride: false,
          state: "done",
          cancelRequested: false,
          requestedBy: ada,
          createdAt: "2026-11-26T21:00:00Z",
          updatedAt: now,
          startedAt: "2026-11-26T21:00:00Z",
          endedAt: "2026-11-26T21:14:22Z",
          machines: [
            { machine: "10.7.0.9", machineId: "mc-3", controlPlane: true, state: "done" },
            { machine: "10.7.0.2", machineId: "mc-2", controlPlane: false, state: "done" },
          ],
        },
        changes: [
          { machineId: "mc-3", at: "2026-11-26T21:01:00Z", path: "KubeAPIServerConfig.image" },
          { machineId: "mc-3", at: "2026-11-26T21:02:00Z", path: "KubeSchedulerConfig.image" },
          { machineId: "mc-2", at: "2026-11-26T21:12:00Z", path: "KubeletConfig.image" },
        ],
        changesLeftOut: 0,
        notItsOwn: 1,
      },
    ];
    hub();
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(2));
    await waitFor(() => expect(within(table).getAllByText("cp-1").length).toBeGreaterThan(0));
    for (const b of within(table).getAllByRole("button", { name: /^Details of / })) {
      fireEvent.click(b);
    }
    const rows = [...table.querySelectorAll("tbody > tr.ev")];
    expect(rows[0]?.textContent).toContain("Changed by hand, not through minosd");
    const up = `${rows[1]?.textContent ?? ""} ${rows[1]?.nextElementSibling?.textContent ?? ""}`;
    expect(up).toContain("Upgrade of Kubernetes to v1.37.3");
    expect(up).toContain("on 2 machines · took 14 min 22 s · 3 changes its own, 1 in its time is not");
    expect(up).toContain("2 of 2 done");
    expect(up).toContain("cp-1 changed KubeAPIServerConfig.image, KubeSchedulerConfig.image");
    expect(up).toContain("worker-2 changed KubeletConfig.image");
    expect(up).toContain("1 change on its machines in its time is not its own: listed as entries of their own.");
    expect(within(rows[1]?.nextElementSibling as HTMLElement).getByRole("link", { name: "Details" }).getAttribute("href")).toBe("/clusters/cl-a/upgrades/ur-1");
    // Only the change by hand is marked.
    expect(table.querySelectorAll("tbody > tr.ev.hl")).toHaveLength(1);
  });

  it("calls a change in the time of an apply neither minosd's nor the owner's, and one of an upgrade minosd's", async () => {
    const change = (id: string, more: object) => ({ kind: "change", id, at: now, machineId: "mc-2", paths: [{ path: "machine.nodeLabels.team", change: "changed" }], pathsLeftOut: 0, ...more });
    shown = [
      change("ch-31", { throughMinosd: true, applyRequestId: "ar-1" }),
      change("ch-32", { throughMinosd: true, upgradeRequestId: "ur-1" }),
      change("ch-33", { throughMinosd: false }),
    ];
    hub();
    show("/clusters/cl-a/history?kind=change");
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(3));
    const rows = [...table.querySelectorAll("tbody > tr.ev")].map((r) => r.textContent ?? "");
    expect(rows[0]).toMatch(/Changed around an apply1 path · by the apply or by hand.*Apply or by hand/);
    expect(rows[1]).toMatch(/Changed through minosd1 path · values not shown.*Through minosd/);
    expect(rows[2]).toMatch(/Changed by hand, not through minosd.*Not through minosd/);
  });

  it("asks the hub for applies and upgrades under Requests, and a change of an upgrade links it", async () => {
    shown = [{ kind: "change", id: "ch-21", at: now, machineId: "mc-2", paths: [{ path: "KubeletConfig.image", change: "changed" }], pathsLeftOut: 0, throughMinosd: true, upgradeRequestId: "ur-1" }];
    hub();
    show("/clusters/cl-a/history?kind=change");
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    fireEvent.click(await within(table).findByRole("button", { name: /^Details of / }));
    expect(within(table).getByRole("link", { name: "Upgrade" }).getAttribute("href")).toBe("/clusters/cl-a/upgrades/ur-1");
    expect(table.querySelectorAll("tbody > tr.ev.hl")).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Requests" }));
    await waitFor(() => expect(asked.some((u) => u.pathname.endsWith("/history") && u.searchParams.getAll("kind").join() === "apply,upgrade")).toBe(true));
  });

  it("shows an entry of a kind it does not know by the hub's word for it, beside the others", async () => {
    shown = [{ kind: "certificateRenewed", id: "cr-1", at: now }, ...feed];
    hub();
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(5));
    const row = table.querySelector("tbody > tr.ev");
    expect(row?.textContent).toContain("certificateRenewed");
    expect(row?.textContent).toContain("This console does not know this kind of entry.");
    // Nothing is said of it that the hub did not say: neither a change by hand nor one through minosd.
    expect(row?.textContent).not.toMatch(/minosd|by hand/i);
    fireEvent.click(within(table).getByRole("button", { name: /^Details of certificateRenewed/ }));
    expect(row?.nextElementSibling?.textContent).toBe("This console does not know this kind of entry.");
  });

  it("says whose text this hub refuses: the version's own, or the one before it", async () => {
    const v = (version: number, pathsNotShown: string) => ({ kind: "version", id: `version-${version}`, at: now, version, savedBy: ada, comparedWith: version - 1, pathsNotShown, paths: [], pathsLeftOut: 0 });
    shown = [v(9, "previousRefused"), v(8, "refused")];
    hub();
    show();
    const row = async (n: number) => (await screen.findByText(`Version ${n} saved`)).closest("tr")?.textContent;
    expect(await row(9)).toContain("This hub refuses the text of the version before, so no change is shown.");
    expect(await row(8)).toContain("This hub refuses the text, so no path is shown.");
  });

  it("says when nothing is kept", async () => {
    shown = [];
    hub();
    show();
    expect(await screen.findByText("Nothing is kept yet: no version saved, no request, no change observed.")).toBeTruthy();
  });

  it("does not show a version whose kept text this hub refuses", () => {
    expect(versionText({ id: "x", clusterId: "cl-a", version: 3, refused: [{ line: 1, path: "machine.ca.key", reason: "keyMaterial" }], savedBy: ada, savedAt: now } as never)).toBeNull();
  });
});
