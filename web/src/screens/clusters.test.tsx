// The clusters list: the agent's mode is a column shown by default, and a
// click anywhere on a row opens its cluster, except on the row's own
// menu. Rendered against a stand-in for the hub with three clusters: one
// managed, one observed, one with no agent yet.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import Clusters from "./Clusters";
import { json, unasked } from "../test/answers";

const at = "2026-11-26T10:00:00Z";

function cluster(id: string, state: "connected" | "pending", mode: "observe" | "manage") {
  return { id, name: id, labels: {}, etag: "1", createdAt: at, leadBy: "hub", attachment: { state, mode, ...(state === "pending" ? {} : { attachedAt: at, lastSeenAt: at }) } };
}

const clusters = [cluster("cl-managed", "connected", "manage"), cluster("cl-observed", "connected", "observe"), cluster("cl-waiting", "pending", "observe")];

function Where() {
  const l = useLocation();
  return <output data-testid="where">{l.pathname + l.search}</output>;
}

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/clusters"]}>
        <Routes>
          <Route path="/clusters" element={<Clusters />} />
          <Route path="/clusters/:id" element={<p>a cluster</p>} />
        </Routes>
        <Where />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const where = () => screen.getByTestId("where").textContent;

/** The cell of the column headed `header` in the row of cluster `name`. */
function cell(name: string, header: string): HTMLElement {
  const heads = [...document.querySelectorAll("thead th")].map((th) => th.getAttribute("aria-label") ?? th.textContent?.trim());
  const col = heads.indexOf(header);
  const row = screen.getByRole("link", { name }).closest("tr");
  const td = row?.querySelectorAll("td")[col];
  if (col < 0 || !td) {
    throw new Error(`no ${header} cell for ${name} in ${heads.join(", ")}`);
  }
  return td as HTMLElement;
}

beforeEach(() => {
  localStorage.clear();
  // jsdom has no layout: the list's scroller gets a size, so that its virtual rows are drawn.
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
  me = { kind: "user", userId: "us-1", grants: [{ role: "operator", scope: "fleet", clusterIds: [] }], expiresAt: at };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), location.origin).pathname;
      if (path.endsWith("/me")) return json(200, me);
      return path.endsWith("/clusters") ? json(200, { items: clusters }) : unasked(path);
    }),
  );
});

let me: unknown;

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("the clusters list", () => {
  it("shows the agent's mode by default as a boxed word: manage stands out, observe is quiet, no agent yet has none", async () => {
    setup();
    await screen.findByRole("link", { name: "cl-managed" });
    expect(screen.getByRole("columnheader", { name: "Mode" })).toBeTruthy();
    const managed = cell("cl-managed", "Mode").querySelector(".mode");
    expect(managed?.textContent).toBe("On");
    expect(managed?.classList.contains("m")).toBe(true);
    const observed = cell("cl-observed", "Mode").querySelector(".mode");
    expect(observed?.textContent).toBe("Off");
    expect(observed?.classList.contains("m")).toBe(false);
    expect(cell("cl-waiting", "Mode").textContent).toBe("—");
    expect(cell("cl-waiting", "Mode").querySelector(".mode")).toBeNull();
    // Added made room for it: offered under Columns, not shown at first.
    expect(screen.queryByRole("columnheader", { name: "Added" })).toBeNull();
  });

  it("opens a cluster from a click anywhere on its row, but not from the row's menu", async () => {
    setup();
    await screen.findByRole("link", { name: "cl-observed" });
    fireEvent.click(screen.getByRole("button", { name: "Actions for cl-waiting" }));
    expect(where()).toBe("/clusters");
    // The menu of a cluster with no agent yet opens the attach panel.
    fireEvent.click(screen.getByRole("button", { name: "Attach…", hidden: true }));
    expect(where()).toBe("/clusters?wizard=connect&cluster=cl-waiting");
    fireEvent.click(cell("cl-observed", "Mode"));
    await waitFor(() => expect(where()).toBe("/clusters/cl-observed"));
  });
});

describe("what a role cannot do", () => {
  it("is greyed with the reason: a viewer neither attaches nor removes, and the n key opens nothing", async () => {
    me = { kind: "user", userId: "us-2", grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }], expiresAt: at };
    setup();
    await screen.findByRole("link", { name: "cl-managed" });
    const attach = await screen.findByRole("button", { name: "Attach cluster" });
    expect((attach as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Requires the operator role on all clusters")).toBeTruthy();
    fireEvent.keyDown(document.body, { key: "n" });
    expect(screen.queryByRole("dialog")).toBeNull();
    const remove = screen.getAllByRole("button", { name: /^(Detach|Delete record)…/, hidden: true })[0] as HTMLButtonElement;
    expect(remove.disabled).toBe(true);
    expect(remove.textContent).toContain("Requires the operator role");
  });

  it("an operator scoped to one cluster removes that one only, and does not attach", async () => {
    me = { kind: "user", userId: "us-3", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-observed"] }], expiresAt: at };
    setup();
    await screen.findByRole("link", { name: "cl-managed" });
    expect(((await screen.findByRole("button", { name: "Attach cluster" })) as HTMLButtonElement).disabled).toBe(true);
    const removes = screen.getAllByRole("button", { name: /^(Detach|Delete record)…/, hidden: true }) as HTMLButtonElement[];
    expect(removes.map((b) => b.disabled)).toEqual([true, false, true]);
  });

  it("a fleet operator attaches", async () => {
    setup();
    await screen.findByRole("link", { name: "cl-managed" });
    expect(((await screen.findByRole("button", { name: /Attach cluster/ })) as HTMLButtonElement).disabled).toBe(false);
  });
});

describe("long names with one prefix", () => {
  it("keep their ends in sight: the start gives way, the full name is the link's name and the title", async () => {
    const names = ["01", "02", "03"].map((n) => `lab-eu-central-staging-observability-workers-${n}`);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = new URL(String(input), location.origin).pathname;
        if (!path.endsWith("/clusters")) return path.endsWith("/me") ? json(200, me) : unasked(path);
        const body = { items: names.map((n, i) => ({ ...cluster(`cl-${i}`, "connected", "observe"), name: n })) };
        return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );
    setup();
    const tails = [];
    for (const n of names) {
      await screen.findByRole("link", { name: n });
      const shown = cell(n, "Name").querySelector(".mid");
      expect(shown?.getAttribute("title")).toBe(n);
      expect(shown?.textContent).toBe(n);
      tails.push(shown?.querySelector(".tail")?.textContent);
    }
    expect(tails).toEqual(["y-workers-01", "y-workers-02", "y-workers-03"]);
  });
});

describe("a cluster whose agent the hub has a newer release for", () => {
  it("leads to its update from beneath the mode, once the hub said its release after the list", async () => {
    const image = `registry.example.test/minosd/minosd-agent:v0.3.0@sha256:${"d".repeat(64)}`;
    const old = { ...cluster("cl-old", "connected", "observe"), leadBy: "hub", attachment: { state: "connected", mode: "observe", attachedAt: at, lastSeenAt: at, agentVersion: "v0.2.0" } };
    let say = () => {};
    const said = new Promise<void>((r) => (say = r));
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const p = new URL(String(input), location.origin).pathname;
        if (p.endsWith("/hub")) {
          await said;
        }
        const body = p.endsWith("/me") ? me : p.endsWith("/hub") ? { version: "v0.3.0" } : p.endsWith("/agent-images") ? { agentImage: image } : { items: [old, clusters[1]] };
        return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );
    setup();
    await screen.findByRole("link", { name: "cl-old" });
    expect(cell("cl-old", "Mode").textContent).toBe("Off");
    say();
    const link = await screen.findByRole("link", { name: "update agent of cl-old" });
    expect(cell("cl-old", "Mode").contains(link)).toBe(true);
    expect(cell("cl-observed", "Mode").textContent).toBe("Off");
    fireEvent.click(link);
    expect(where()).toBe("/clusters/cl-old/attachment");
  });
});
