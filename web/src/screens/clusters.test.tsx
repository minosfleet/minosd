// The clusters list: the agent's mode is a column shown by default, and a
// click anywhere on a row opens its cluster, except on the row's own
// menu. Rendered against a stand-in for the hub with three clusters: one
// managed, one observed, one with no agent yet.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import Clusters from "./Clusters";

const at = "2026-11-26T10:00:00Z";

function cluster(id: string, state: "connected" | "pending", mode: "observe" | "manage") {
  return { id, name: id, labels: {}, etag: "1", createdAt: at, attachment: { state, mode, ...(state === "pending" ? {} : { attachedAt: at, lastSeenAt: at }) } };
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
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify({ items: clusters }), { status: 200, headers: { "Content-Type": "application/json" } })),
  );
});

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
    expect(managed?.textContent).toBe("Manage");
    expect(managed?.classList.contains("m")).toBe(true);
    const observed = cell("cl-observed", "Mode").querySelector(".mode");
    expect(observed?.textContent).toBe("Observe");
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
    // The menu of a cluster with no agent yet opens its attach steps.
    fireEvent.click(screen.getByRole("button", { name: "Attach steps", hidden: true }));
    expect(where()).toBe("/clusters?wizard=connect&cluster=cl-waiting");
    fireEvent.click(cell("cl-observed", "Mode"));
    await waitFor(() => expect(where()).toBe("/clusters/cl-observed"));
  });
});
