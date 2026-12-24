// A machine is named by its host name, with its addresses beside it. The
// hub's "hostname" holds the host name when the agent sent it, and the
// address the machine is read at when it did not (an older agent, or a host
// name out of the form of a DNS name): such a machine is named by that
// address, and its other addresses stand beside it.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useParams } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import MachineDetail from "./MachineDetail";
import Machines from "./Machines";
import { MachineLink } from "../ui/names";
import { unasked } from "../test/answers";

const api = "/api/v1alpha1";
const seen = new Date().toISOString();

function machine(id: string, hostname: string, addresses: string[]) {
  return {
    id,
    clusterId: "cl-1",
    hostname,
    role: "controlplane",
    stage: "running",
    ready: true,
    versions: { talos: "v1.14.5", kubelet: "v1.35.1", extensions: [] },
    addresses,
    lastSeenAt: seen,
  };
}

const machines = [machine("mc-named", "cp-1.example.com", ["10.0.0.1", "10.1.0.1"]), machine("mc-old", "10.0.0.9", ["10.0.0.9", "10.1.0.9"])];

function json(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
}

function Linked() {
  return <MachineLink id={useParams().id ?? ""} />;
}

function show(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  const page = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/machines" element={<Machines />} />
          <Route path="/link/:id" element={<Linked />} />
          <Route path="/machines/:id" element={<MachineDetail />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...page, client };
}

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const p = new URL(String(url), location.origin).pathname;
      if (p === `${api}/clusters`) {
        return json({ items: [{ id: "cl-1", name: "one", labels: {}, etag: "1", createdAt: seen, leadBy: "hub", attachment: { state: "connected", mode: "observe", attachedAt: seen, lastSeenAt: seen } }] });
      }
      if (p === `${api}/machines`) return json({ items: machines });
      let m = /^\/api\/v1alpha1\/machines\/([^/]+)\/intent-report$/.exec(p);
      if (m) return json({ machineId: m[1], clusterId: "cl-1", hostname: "", comparison: "none", paths: [] });
      m = /^\/api\/v1alpha1\/machines\/([^/]+)$/.exec(p);
      const failed = { "mc-removed": 404, "mc-unread": 503 }[m?.[1] ?? ""];
      if (failed) return new Response(JSON.stringify({ title: "Failed", status: failed }), { status: failed, headers: { "Content-Type": "application/problem+json" } });
      if (m) return json(machines.find((x) => x.id === m?.[1]));
      return unasked(p);
    }),
  );
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

/** The cells of the list's row that holds text, by their column's header. */
async function rowOf(text: string): Promise<Record<string, string>> {
  return waitFor(() => {
    const table = screen.getByRole("table", { name: "Machines" });
    const heads = [...table.querySelectorAll("thead th")].map((th) => th.getAttribute("aria-label") ?? th.textContent ?? "");
    const row = [...table.querySelectorAll<HTMLElement>("tbody tr[data-index]")].find((r) => r.textContent?.includes(text));
    expect(row).toBeTruthy();
    const cells = [...(row as HTMLElement).querySelectorAll("td")].map((td) => td.textContent ?? "");
    return Object.fromEntries(heads.map((h, i) => [h, cells[i] ?? ""]));
  });
}

describe("machines are named by their host names", () => {
  it("the list: the name, and the addresses in the column beside it", async () => {
    show("/machines");
    const named = await rowOf("cp-1.example.com");
    expect(named["Name"]).toBe("cp-1.example.com");
    expect(named["Addresses"]).toBe("10.0.0.1, 10.1.0.1");
    // A machine whose agent sent no host name is named by its address,
    // which is not said twice.
    const old = await rowOf("10.0.0.9");
    expect(old["Name"]).toBe("10.0.0.9");
    expect(old["Addresses"]).toBe("10.1.0.9");
  });

  it("a link to one: gone when the hub no longer has it, its id when it was not read", async () => {
    const removed = show("/link/mc-removed");
    expect(await screen.findByText("gone")).toBeTruthy();
    removed.unmount();
    const { client } = show("/link/mc-unread");
    await waitFor(() => expect(client.getQueryCache().getAll()[0]?.state.status).toBe("error"));
    expect(screen.getByRole("link").textContent).toBe("mc-unread");
  });

  it("the machine's page: its name and its addresses", async () => {
    show("/machines/mc-named");
    const name = await screen.findByText("Name");
    expect(name.nextElementSibling?.textContent).toBe("cp-1.example.com");
    const addresses = screen.getByText("Addresses");
    expect(addresses.nextElementSibling?.textContent).toBe("10.0.0.1, 10.1.0.1");
  });
});
