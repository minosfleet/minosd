// The ⋮ menu of a machine's row: opened by the mouse and from the keyboard
// on its row, each item doing what it says, the copies giving the exact
// text, and nothing copied that is not an IP address. Rendered on the
// fleet's machine list against a stand-in for the hub.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Machine } from "../api/gen/minosd.schemas";
import Machines from "../screens/Machines";
import { machineAddress } from "./machineMenu";

const at = "2026-12-02T10:00:00Z";

function machine(id: string, hostname: string, addresses: string[]) {
  return { id, clusterId: "cl-a", hostname, addresses, role: "worker", stage: "running", ready: true, versions: { talos: "v1.14.5", kubelet: "v1.34.1" }, lastSeenAt: at };
}

const machines = [
  // Shown by its address, with an IPv6 address first among the reported ones.
  machine("mc-1", "10.0.0.7", ["fd00::7", "10.0.0.7"]),
  // Shown by a name: its first IP address is the one to copy.
  machine("mc-2", "worker-2", ["10.0.0.8"]),
  // Nothing reported is an IP address: nothing to copy.
  machine("mc-3", "worker-3", ["10.0.0.9; rm -rf /"]),
];

const cluster = { id: "cl-a", name: "prod", labels: {}, etag: "1", createdAt: at, attachment: { state: "connected", mode: "observe", attachedAt: at, lastSeenAt: at } };

function Where() {
  const l = useLocation();
  return <output data-testid="where">{l.pathname + l.search}</output>;
}

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/machines"]}>
        <Routes>
          <Route path="/machines" element={<Machines />} />
          <Route path="*" element={<p>elsewhere</p>} />
        </Routes>
        <Where />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const where = () => screen.getByTestId("where").textContent;
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
let copied: string[];

beforeEach(() => {
  localStorage.clear();
  copied = [];
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input instanceof Request ? input.url : input), location.href).pathname;
      return path.endsWith("/machines") ? json({ items: machines }) : path.endsWith("/clusters") ? json({ items: [cluster] }) : json(cluster);
    }),
  );
  // jsdom has no popovers and draws a closed one as display: none, where
  // nothing takes the focus; the browser tests open the real one.
  const shown = document.createElement("style");
  shown.textContent = "[popover] { display: block; }";
  document.head.append(shown);
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: vi.fn(async (t: string) => void copied.push(t)) },
  });
});

afterEach(() => {
  document.head.querySelectorAll("style").forEach((e) => e.remove());
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

/** The items of the menu of the machine shown as `name`, in order, as their text. */
function items(name: string): HTMLElement[] {
  const row = screen.getByRole("link", { name }).closest("tr");
  const menu = row?.querySelector("button.kebab")?.nextElementSibling;
  return [...(menu?.querySelectorAll<HTMLElement>(":scope > a, :scope > button, :scope > hr") ?? [])];
}

function item(name: string, label: string): HTMLElement {
  const it = items(name).find((e) => e.textContent === label);
  if (!it) {
    throw new Error(`no ${label} in the menu of ${name}`);
  }
  return it;
}

describe("a machine's row menu", () => {
  it("holds the reference's items in its order, a line before the copies", async () => {
    setup();
    await screen.findByRole("link", { name: "10.0.0.7" });
    expect(items("10.0.0.7").map((e) => (e.tagName === "HR" ? "—" : e.textContent))).toEqual([
      "Open",
      "Patch this machine",
      "Changes in Activity",
      "—",
      "Copy address",
      "Copy talosctl command",
    ]);
    expect(screen.getByRole("button", { name: "Actions for 10.0.0.7" }).getAttribute("aria-keyshortcuts")).toBe("Shift+F10 ContextMenu");
  });

  it("opens by the mouse without opening the machine, and its links go where they say", async () => {
    setup();
    await screen.findByRole("link", { name: "10.0.0.7" });
    fireEvent.click(screen.getByRole("button", { name: "Actions for 10.0.0.7" }));
    expect(where()).toBe("/machines");
    fireEvent.click(item("10.0.0.7", "Open"));
    expect(where()).toBe("/machines/mc-1");
  });

  it.each([
    ["Patch this machine", "/machines/mc-2/patches?patch"],
    ["Changes in Activity", "/clusters/cl-a/history"],
  ])("%s goes to %s", async (label, to) => {
    setup();
    await screen.findByRole("link", { name: "worker-2" });
    fireEvent.click(item("worker-2", label));
    expect(where()).toBe(to);
  });

  it("copies the address the machine is shown by, and a talosctl command that names no context", async () => {
    setup();
    await screen.findByRole("link", { name: "10.0.0.7" });
    fireEvent.click(item("10.0.0.7", "Copy address"));
    fireEvent.click(item("10.0.0.7", "Copy talosctl command"));
    fireEvent.click(item("worker-2", "Copy address"));
    fireEvent.click(item("worker-2", "Copy talosctl command"));
    await waitFor(() => expect(copied).toEqual(["10.0.0.7", "talosctl -n 10.0.0.7 version", "10.0.0.8", "talosctl -n 10.0.0.8 version"]));
    expect(where()).toBe("/machines");
  });

  it("offers nothing to copy when no reported address is an IP address", async () => {
    setup();
    await screen.findByRole("link", { name: "worker-3" });
    expect(items("worker-3").map((e) => e.textContent)).toEqual(["Open", "Patch this machine", "Changes in Activity"]);
  });

  it.each([
    ["the context-menu key", { key: "ContextMenu" }],
    ["Shift F10", { key: "F10", shiftKey: true }],
  ])("opens from the keyboard on its row by %s, and the arrows move between its items", async (_name, key) => {
    setup();
    const link = await screen.findByRole("link", { name: "worker-2" });
    link.focus();
    const sent = fireEvent.keyDown(link, key);
    // The key is taken, so that the browser's own menu does not open on it.
    expect(sent).toBe(false);
    expect(document.activeElement).toBe(item("worker-2", "Open"));
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: "ArrowDown" });
    expect(document.activeElement).toBe(item("worker-2", "Patch this machine"));
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: "j" });
    expect(document.activeElement).toBe(item("worker-2", "Changes in Activity"));
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: "k" });
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: "ArrowUp" });
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: "ArrowUp" });
    // From the first item up is the last.
    expect(document.activeElement).toBe(item("worker-2", "Copy talosctl command"));
    expect(where()).toBe("/machines");
  });
});

// A host name that looks like an address is never copied as the machine's
// address: it could be another machine's.
it("the address copied is a reported address, never the host name", () => {
  expect(machineAddress({ hostname: "10.0.0.2", addresses: ["10.0.0.1"] } as Machine)).toBe("10.0.0.1");
  expect(machineAddress({ hostname: "10.0.0.2", addresses: [] } as unknown as Machine)).toBeUndefined();
});
