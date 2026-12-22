// "Revert…" on an apply of the History tab against a stand-in for the hub:
// the button only on an ended apply, the dry run asked at the intent's etag
// and shown in its groups with the layer beside a path, every unknown path
// held until it is chosen, the choices sent by "Make the new version" and
// the owner taken to the Intent tab, and a changed intent or a refusal said.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterHistory from "./ClusterHistory";
import { onMachines } from "./RevertPanel";

const api = "/api/v1alpha1";
const now = "2026-11-26T20:44:00Z";
const ada = { kind: "user", id: "us-1", name: "ada@example.org" };

const cluster = {
  id: "cl-a",
  name: "alpha",
  labels: {},
  etag: "1",
  createdAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.37.2", health: "healthy", machines: { total: 1, controlPlane: 1, worker: 0, ready: 1 } },
};

const request = (id: string, state: string, version: number) => ({
  kind: "apply",
  id,
  at: now,
  request: { id, clusterId: "cl-a", intentVersion: version, state, cancelRequested: false, requestedBy: ada, createdAt: now, updatedAt: now, machines: [{ machine: "10.7.0.2", controlPlane: true, state: "confirmed" }] },
});

const feed = [request("ar-2", "running", 4), request("ar-1", "done", 3)];

const intent = { id: "cl-a", clusterId: "cl-a", patches: "", version: 4, savedBy: ada, savedAt: now, createdAt: now, etag: "e4" };

const dry = {
  applyRequestId: "ar-1",
  revertedVersion: 3,
  earlierVersion: 2,
  currentVersion: 4,
  dryRun: true,
  paths: [
    { document: "v1alpha1", path: "machine.nodeLabels.gpu", action: "remove" },
    { layerId: "ly-1", document: "v1alpha1", path: "machine.nodeLabels.team", action: "restore" },
    { document: "v1alpha1", path: "machine.kubelet.extraArgs.max-pods", action: "unknown" },
    { layerId: "ly-1", document: "v1alpha1", path: "machine.sysctls.a", action: "unknown" },
    { document: "ExtensionServiceConfig/x", path: "environment", action: "documentAdded" },
  ],
};

type Sent = { body: { applyRequestId: string; dryRun?: boolean; choices?: object[] }; ifMatch: string | null };
const sent: Sent[] = [];
/** What the hub answers a revert that is not a dry run: a status and a body. */
let made: [number, object] = [200, { ...dry, dryRun: false, currentVersion: 4, intent: { ...intent, version: 5, etag: "e5" } }];
let dryAnswer: [number, object] = [200, dry];

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
      const path = new URL(String(input), location.origin).pathname;
      const res = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": status < 300 ? "application/json" : "application/problem+json" } });
      if (path === `${api}/clusters/cl-a/intent/reverts` && init?.method === "POST") {
        const body = JSON.parse(String(init.body)) as Sent["body"];
        sent.push({ body, ifMatch: new Headers(init.headers).get("If-Match") });
        const [status, out] = body.dryRun ? dryAnswer : made;
        return res(status, out);
      }
      if (path === `${api}/clusters/cl-a`) return res(200, cluster);
      if (path === `${api}/clusters/cl-a/history`) return res(200, { items: feed });
      if (path === `${api}/clusters/cl-a/intent`) return res(200, intent);
      return res(200, { items: [] });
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
          <Route path="/clusters/:id/intent" element={<p>The Intent tab</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const panel = () => screen.findByRole("dialog", { name: "Revert the apply of version 3" });

afterEach(() => {
  vi.unstubAllGlobals();
  sent.length = 0;
  made = [200, { ...dry, dryRun: false, intent: { ...intent, version: 5, etag: "e5" } }];
  dryAnswer = [200, dry];
});

describe("what a revert leaves on the machines", () => {
  // The review's case: version 4 set team in the base and team and stage in
  // the layer Workers; reverting to version 2 restores the base's team, and
  // the layer no longer names either. The panel listed team as restored and
  // as not named, and did not say that stage stays on the workers.
  const review = [
    { document: "v1alpha1", path: "machine.nodeLabels.team", action: "restore" as const },
    { layerId: "workers", document: "v1alpha1", path: "machine.nodeLabels.team", action: "unnamed" as const },
    { layerId: "workers", document: "v1alpha1", path: "machine.nodeLabels.stage", action: "unnamed" as const },
  ];

  it("says team comes back everywhere, the layer's machines too, and stage stays on the layer's machines", () => {
    expect(onMachines(review, 2)).toEqual([
      "v1alpha1 machine.nodeLabels.team: back to version 2's value on every machine, the machines of layer workers too.",
      "v1alpha1 machine.nodeLabels.stage: stays as it is on the machines of layer workers; nothing removes it.",
    ]);
  });

  it("is shown in the panel above the groups", async () => {
    dryAnswer = [200, { ...dry, paths: review }];
    hub();
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(2));
    const row = table.querySelectorAll<HTMLElement>("tbody > tr.ev")[1]!;
    fireEvent.click(within(row).getByRole("button", { name: /^Details of / }));
    fireEvent.click(within(row.nextElementSibling as HTMLElement).getByRole("button", { name: "Revert…" }));
    const d = await panel();
    expect(await within(d).findByRole("heading", { name: "On the machines" })).toBeTruthy();
    expect(d.textContent).toContain("machine.nodeLabels.stage: stays as it is on the machines of layer workers");
  });
});

describe("a revert of settings", () => {
  const paths = [
    { document: "v1alpha1", path: "machine.sysctls.a", action: "restore" as const },
    { document: "v1alpha1", path: "machine.sysctls.b", action: "unset" as const },
    { layerId: "workers", document: "v1alpha1", path: "machine.sysctls.c", action: "unset" as const },
  ];

  it("says what is no longer set goes back to Talos's default, and asks nothing", async () => {
    expect(onMachines(paths, 2)).toEqual([
      "v1alpha1 machine.sysctls.a: back to version 2's value on every machine.",
      "v1alpha1 machine.sysctls.b: no longer set: back to what another part sets, or to Talos's default.",
      "v1alpha1 machine.sysctls.c: no longer set by layer workers: back to what another part sets, or to Talos's default.",
    ]);
    dryAnswer = [200, { ...dry, paths }];
    hub();
    show("/clusters/cl-a/history?revert=ar-1");
    const d = await panel();
    expect(await within(d).findByRole("heading", { name: /^No longer set/ })).toBeTruthy();
    expect((within(d).getByRole("button", { name: "Make the new version" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("says in words why the settings before are not saved", async () => {
    dryAnswer = [409, { type: "about:blank", title: "Conflict", status: 409, revertRefusal: "otherMachines" }];
    hub();
    show("/clusters/cl-a/history?revert=ar-1");
    const d = await panel();
    expect((await within(d).findByRole("alert")).textContent).toContain("did not cover every machine this one does");
  });
});

describe("Revert… on an apply", () => {
  it("is offered on an ended apply only, and opens its panel with a dry run at the intent's etag", async () => {
    hub();
    show();
    const table = await screen.findByRole("table", { name: "Activity of alpha" });
    await waitFor(() => expect(table.querySelectorAll("tbody > tr.ev")).toHaveLength(2));
    // Each entry's actions are in its details, opened below its row.
    const details = (i: number) => {
      const row = table.querySelectorAll<HTMLElement>("tbody > tr.ev")[i]!;
      fireEvent.click(within(row).getByRole("button", { name: /^Details of / }));
      return row.nextElementSibling as HTMLElement;
    };
    const running = details(0);
    const ended = details(1);
    expect(within(running as HTMLElement).queryByRole("button", { name: "Revert…" })).toBeNull();
    fireEvent.click(within(ended as HTMLElement).getByRole("button", { name: "Revert…" }));
    const d = await panel();
    await within(d).findByText(/Makes the new version from version 2/);
    expect(sent).toEqual([{ body: { applyRequestId: "ar-1", dryRun: true }, ifMatch: '"e4"' }]);
    for (const h of ["Removed", "Restored", "Kept on machines", "Unknown"]) {
      expect(within(d).getByRole("heading", { name: new RegExp(`^${h}`) })).toBeTruthy();
    }
    expect(d.textContent).toContain("v1alpha1 machine.nodeLabels.team in layer ly-1");
    expect(d.textContent).toContain("remove it with talosctl");
  });

  it("holds Make until every unknown path is chosen, then sends the choices and goes to the Intent tab", async () => {
    hub();
    show("/clusters/cl-a/history?revert=ar-1");
    const d = await panel();
    const makeIt = await within(d).findByRole("button", { name: "Make the new version" });
    await within(d).findByText("Choose for 2 unknown paths.");
    expect((makeIt as HTMLButtonElement).disabled).toBe(true);
    const first = within(d).getByRole("radiogroup", { name: "For v1alpha1 machine.kubelet.extraArgs.max-pods" });
    fireEvent.click(within(first).getByLabelText("Leave as it is"));
    const second = within(d).getByRole("radiogroup", { name: "For v1alpha1 machine.sysctls.a" });
    fireEvent.click(within(second).getByLabelText("Write a value"));
    // A value chosen and not written is not a choice yet.
    expect((makeIt as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(within(d).getByLabelText("Value at v1alpha1 machine.sysctls.a"), { target: { value: '"1"' } });
    expect((makeIt as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(makeIt);
    await screen.findByText("The Intent tab");
    expect(sent[1]).toEqual({
      body: {
        applyRequestId: "ar-1",
        choices: [
          { document: "v1alpha1", path: "machine.kubelet.extraArgs.max-pods", action: "leave" },
          { layerId: "ly-1", document: "v1alpha1", path: "machine.sysctls.a", action: "value", value: '"1"' },
        ],
      },
      ifMatch: '"e4"',
    });
  });

  it("says a changed intent with a way to read it again, and a refusal in words with its path", async () => {
    hub();
    dryAnswer = [412, { title: "Precondition Failed", status: 412 }];
    show("/clusters/cl-a/history?revert=ar-1");
    const d = await panel();
    await within(d).findByText(/The intent changed meanwhile/);
    dryAnswer = [409, { title: "Conflict", status: 409, revertRefusal: "targetChanged", layerId: "ly-1" }];
    fireEvent.click(within(d).getByRole("button", { name: "Read it again" }));
    await within(d).findByText("Not made: the reverted version changed a patch's target: revert it by hand in layer ly-1.");
    expect(sent).toHaveLength(2);
  });
});
