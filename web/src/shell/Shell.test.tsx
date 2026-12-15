import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { beforeAll, describe, expect, it } from "vitest";

import { getGetClusterQueryKey, getGetHubQueryKey } from "../api/gen/minosd";
import { useTabKeys } from "./keys";
import { listedKeys } from "./keylist";
import { screens } from "./screens";
import { Shell } from "./Shell";

function Where() {
  return <output data-testid="where">{useLocation().pathname}</output>;
}

function setup(path = "/") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Shell>
          <Routes>
            <Route path="*" element={<input data-filter aria-label="filter" />} />
          </Routes>
          <Where />
        </Shell>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// The dialogs are loaded on demand. Their module is loaded before the tests,
// so that a slow machine does not turn the wait for a dialog into a timeout.
beforeAll(async () => {
  await import("./overlays");
});
const DIALOG = { timeout: 5000 };

const key = (k: string, init: KeyboardEventInit = {}) => fireEvent.keyDown(document.body, { key: k, ...init });

describe("the keyboard layer", () => {
  it("jumps to a screen with g and its letter", () => {
    setup();
    act(() => {
      key("g");
      key("c");
    });
    expect(screen.getByTestId("where").textContent).toBe("/clusters");
    act(() => {
      key("g");
      key("h");
    });
    expect(screen.getByTestId("where").textContent).toBe("/");
  });

  it("forgets a g that no letter follows", () => {
    setup();
    act(() => {
      key("g");
      key("x");
      key("c");
    });
    expect(screen.getByTestId("where").textContent).toBe("/");
  });

  it("focuses the filter with /, and leaves keys to the field while typing", () => {
    setup();
    act(() => void key("/"));
    const filter = screen.getByLabelText("filter");
    expect(document.activeElement).toBe(filter);
    act(() => {
      fireEvent.keyDown(filter, { key: "g" });
      fireEvent.keyDown(filter, { key: "c" });
    });
    expect(screen.getByTestId("where").textContent).toBe("/");
    act(() => void fireEvent.keyDown(filter, { key: "Escape" }));
    expect(document.activeElement).not.toBe(filter);
  });

  it("opens the keys with ? and the palette with Ctrl K", async () => {
    setup();
    act(() => void key("?"));
    expect(await screen.findByRole("dialog", { name: "Keyboard" }, DIALOG)).toBeTruthy();
    // Escape reaches the dialog where the focus is, as in a browser.
    act(() => void fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Keyboard" })).toBeNull(), DIALOG);
    act(() => void key("k", { ctrlKey: true }));
    expect(await screen.findByRole("dialog", { name: "Search and commands" }, DIALOG)).toBeTruthy();
  });

  it("marks the current section", () => {
    setup("/clusters");
    expect(screen.getByRole("link", { name: /Clusters/ }).getAttribute("aria-current")).toBe("page");
    expect(screen.getByRole("link", { name: /Machines/ }).getAttribute("aria-current")).toBeNull();
  });

  it("shows a section's keys in its tooltip and in the keys dialog, not as a badge beside it", () => {
    setup();
    const nav = screen.getByRole("navigation", { name: "Sections" });
    expect(nav.querySelectorAll("kbd")).toHaveLength(0);
    const help = listedKeys();
    for (const s of screens) {
      const link = within(nav).getByRole("link", { name: s.title });
      expect(link.textContent).toBe(s.title);
      expect(link.getAttribute("title")).toBe(`Press g, then ${s.key}`);
      expect(help.has(`g ${s.key}`), s.title).toBe(true);
    }
  });

  it("switches the tabs of a screen with the digits and [ ]", () => {
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { enabled: false } } })}>
        <MemoryRouter initialEntries={["/t"]}>
          <Shell>
            <Routes>
              <Route path="*" element={<Tabs />} />
            </Routes>
            <Where />
          </Shell>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    act(() => void key("3"));
    expect(screen.getByTestId("where").textContent).toBe("/t/c");
    act(() => void key("["));
    expect(screen.getByTestId("where").textContent).toBe("/t/b");
    act(() => void key("]"));
    expect(screen.getByTestId("where").textContent).toBe("/t/c");
    act(() => void key("9"));
    expect(screen.getByTestId("where").textContent).toBe("/t/c");
  });

  it("leaves the keyboard to a dialog of a screen while it is open", () => {
    setup();
    const d = document.createElement("dialog");
    d.setAttribute("open", "");
    document.body.append(d);
    act(() => {
      key("g");
      key("c");
    });
    d.remove();
    expect(screen.getByTestId("where").textContent).toBe("/");
  });
});

describe("a cluster's tree", () => {
  const cluster = (mode: string, intent?: object) => ({
    id: "cl-a",
    name: "alpha",
    etag: "1",
    createdAt: "2026-11-21T10:00:00Z",
    attachment: { state: "connected", mode, lastSeenAt: new Date().toISOString() },
    observed: { health: "degraded", talosVersions: ["v1.14.5"], machines: { total: 3, controlPlane: 1, worker: 2, ready: 2 }, ...(intent ? { intent } : {}) },
  });
  function tree(path: string, mode = "observe", intent?: object) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false, staleTime: Infinity } } });
    client.setQueryData(getGetClusterQueryKey("cl-a"), cluster(mode, intent));
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[path]}>
          <Shell>
            <Routes>
              <Route path="*" element={null} />
            </Routes>
          </Shell>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    return screen.getByRole("navigation", { name: "Cluster sections" });
  }

  it("takes the place of the fleet's sections, with the cluster's state, mode and machines", () => {
    const nav = tree("/clusters/cl-a/machines");
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    expect(within(nav).getByRole("link", { name: "All clusters" }).getAttribute("href")).toBe("/clusters");
    const card = nav.querySelector(".ctx")!;
    expect(card.textContent).toContain("alpha");
    expect(card.querySelector(".st.warn")?.textContent).toBe("degraded");
    expect(card.textContent).toContain("Observe");
    expect(card.textContent).toContain("3 machines");
    const machines = within(nav).getByRole("link", { name: /^Machines/ });
    expect(machines.getAttribute("aria-current")).toBe("page");
    expect(machines.textContent).toBe("Machines2/3");
  });

  it("counts on Configuration the machines its page leads with, and nothing when none", () => {
    const counts = { matches: 1, differs: 1, absent: 1, invalid: 0, notCompared: 4, notImported: 1 };
    let nav = tree("/clusters/cl-a", "observe", counts);
    const item = within(nav).getByRole("link", { name: /^Configuration/ });
    expect(item.textContent).toBe("Configuration3");
    expect(item.querySelector(".n.att")).toBeTruthy();
    cleanup();
    nav = tree("/clusters/cl-a", "observe", { ...counts, differs: 0, absent: 0, notImported: 0 });
    expect(within(nav).getByRole("link", { name: /^Configuration/ }).textContent).toBe("Configuration");
    cleanup();
    nav = tree("/clusters/cl-a");
    expect(within(nav).getByRole("link", { name: /^Configuration/ }).textContent).toBe("Configuration");
  });

  it("names its pages in the order of the digits, in a tooltip and the keys dialog, never as a badge", () => {
    const help = listedKeys();
    for (const [mode, titles] of [
      ["observe", ["Overview", "Machines", "Configuration", "Activity", "Changes", "Settings", "Access", "Attachment"]],
      ["manage", ["Overview", "Machines", "Configuration", "Apply requests", "Upgrades", "Activity", "Changes", "Settings", "Access", "Attachment"]],
    ] as const) {
      const nav = tree("/clusters/cl-a", mode);
      const links = [...nav.querySelectorAll("a.item")];
      expect(links.map((a) => a.querySelector("span")?.textContent)).toEqual(titles);
      expect(nav.querySelectorAll("kbd")).toHaveLength(0);
      links.forEach((a, i) => {
        // The digits reach nine pages; a tenth (Attachment, where the cluster manages) is reached by ] and the tree.
        if (i >= 9) {
          expect(a.getAttribute("aria-keyshortcuts")).toBeNull();
          expect(a.getAttribute("title")).toBeNull();
          return;
        }
        expect(a.getAttribute("aria-keyshortcuts")).toBe(String(i + 1));
        expect(a.getAttribute("title")).toBe(`Press ${i + 1}`);
        expect(help.has(String(i + 1)), String(i + 1)).toBe(true);
      });
      cleanup();
    }
  });

  it("marks Configuration on the intent's edit mode and its layers", () => {
    for (const path of ["/clusters/cl-a/intent", "/clusters/cl-a/intent/edit", "/clusters/cl-a/intent/layers/ly-1"]) {
      const nav = tree(path);
      expect(nav.querySelector("[aria-current='page']")?.textContent, path).toBe("Configuration");
      cleanup();
    }
  });
});

const tabPaths = ["/t", "/t/b", "/t/c"];

function Tabs() {
  const { pathname } = useLocation();
  useTabKeys(tabPaths, Math.max(0, tabPaths.indexOf(pathname)));
  return null;
}

describe("the sidebar's foot", () => {
  it("names the hub's version under the API's, once the hub has said it", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
    const view = (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <Shell>{null}</Shell>
        </MemoryRouter>
      </QueryClientProvider>
    );
    const { rerender } = render(view);
    expect(screen.getByTestId("hub-version").textContent).toBe("\u00a0");
    act(() => void client.setQueryData(getGetHubQueryKey(), { version: "v0.2.0-alpha.12" }));
    rerender(view);
    expect((await screen.findByTestId("hub-version")).textContent).toBe("hub v0.2.0-alpha.12");
    expect(screen.getByTestId("hub-version").parentElement?.textContent).toContain("API v1alpha1");
  });
});
