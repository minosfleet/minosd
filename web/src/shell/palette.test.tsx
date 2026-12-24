// The palette finds a machine by the host name a person knows: the whole
// host name, or a part of it such as the name without its prefix.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, expect, it, vi } from "vitest";

import { Palette } from "./overlays";
import { someMachine } from "../test/answers";

const machine = (id: string, hostname: string) => someMachine({ id, hostname, clusterId: "cl-c" });

/** A hub with three machines; the list takes an exact host name, or `q` as a part of any field. */
function hub(delay = 0) {
  const all = [machine("m-1", "minosd-hc-worker-2"), machine("m-2", "minosd-hc-worker-12"), machine("m-3", "minosd-hc-controlplane-1")];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      if (delay) {
        await new Promise((r) => setTimeout(r, delay));
      }
      const u = new URL(String(url), location.origin);
      let items: unknown[] = [];
      if (u.pathname === "/api/v1alpha1/machines") {
        const host = u.searchParams.getAll("hostname");
        const q = u.searchParams.get("q");
        items = all.filter((m) => (!host.length || host.includes(m.hostname)) && (!q || m.hostname.includes(q) || m.clusterId.includes(q)));
      }
      return new Response(JSON.stringify({ items }), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
});

function Where() {
  return <p data-testid="where">{useLocation().pathname}</p>;
}

function open(typed: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Palette onClose={() => {}} onKeys={() => {}} typed={() => typed} />
        <Where />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

it("offers a machine whose host name holds what was typed, before the filters", async () => {
  hub();
  open("hc-worker-2");
  const first = await screen.findByRole("menuitem", { name: /^minosd-hc-worker-2/ }, { timeout: 2000 });
  const items = screen.getAllByRole("menuitem").map((i) => i.textContent ?? "");
  expect(items[0]).toBe(first.textContent);
  expect(items.some((i) => i.includes("minosd-hc-worker-12"))).toBe(false);
  expect(items.some((i) => i.includes("minosd-hc-controlplane-1"))).toBe(false);
});

it("offers a machine by its whole host name first", async () => {
  hub();
  open("minosd-hc-worker-2");
  await screen.findByRole("menuitem", { name: /^minosd-hc-worker-2/ }, { timeout: 2000 });
  const items = screen.getAllByRole("menuitem").map((i) => i.textContent ?? "");
  expect(items[0]).toMatch(/^minosd-hc-worker-2/);
  // Found by both lookups, offered once.
  expect(items.filter((i) => i.startsWith("minosd-hc-worker-2"))).toHaveLength(1);
});

// Ctrl K, a name, Enter at once: the hub has not answered yet, and the
// one Enter must still open the machine once it has (the review found the
// first Enter lost every time when it came within 100 ms of the typing).
it("opens the first result on one Enter pressed before the hub answered", async () => {
  hub(500);
  open("");
  await screen.findAllByRole("menuitem", { name: /^Go to/ });
  const field = screen.getByRole("searchbox");
  act(() => {
    fireEvent.change(field, { target: { value: "hc-worker-2" } });
  });
  fireEvent.keyDown(field, { key: "Enter" });
  await waitFor(() => expect(screen.getByTestId("where").textContent).toBe("/machines/m-1"), { timeout: 3000 });
});

it("drops a waiting Enter when the text changes before the answer", async () => {
  hub(500);
  open("");
  await screen.findAllByRole("menuitem", { name: /^Go to/ });
  const field = screen.getByRole("searchbox");
  act(() => {
    fireEvent.change(field, { target: { value: "hc-worker-2" } });
  });
  fireEvent.keyDown(field, { key: "Enter" });
  act(() => {
    fireEvent.change(field, { target: { value: "hc-worker-1" } });
  });
  await screen.findByRole("menuitem", { name: /^minosd-hc-worker-12/ }, { timeout: 3000 });
  expect(screen.getByTestId("where").textContent).toBe("/");
});
