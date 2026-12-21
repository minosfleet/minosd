// The Changes card of the fleet's overview counts changes, and the clusters
// they were observed in: never the clusters by their mode, which are not
// changes. Its recent changes show a kernel parameter's name and a
// registry's host as the hub's paths carry them.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import Overview from "./Overview";

const api = "/api/v1alpha1";
const now = new Date().toISOString();

function cluster(id: string, mode: "observe" | "manage") {
  return {
    id,
    name: `name-${id}`,
    labels: {},
    etag: "1",
    createdAt: now,
    attachment: { state: "connected", mode, attachedAt: now, lastSeenAt: now },
    observed: { observedAt: now, talosVersions: ["v1.14.7"], kubernetesVersion: "v1.37.1", health: "healthy", machines: { total: 1, controlPlane: 1, worker: 0, ready: 1 } },
  };
}

function change(n: number, clusterId: string, path: string) {
  return { id: `ch-${n}`, clusterId, machineId: `${clusterId}-m`, observedAt: now, path, kind: "added", after: { kind: "digest", digest: { algorithm: "hmac-sha256", hex: "ab".repeat(32) } } };
}

/** A hub with three clusters, two of them managed, and the changes given. */
function hub(changes: ReturnType<typeof change>[], nextCursor?: string) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const u = new URL(String(url), location.origin);
      let body: unknown = { items: [] };
      if (u.pathname === `${api}/clusters`) {
        body = { items: [cluster("cl-a", "manage"), cluster("cl-b", "manage"), cluster("cl-c", "observe")] };
      } else if (u.pathname === `${api}/changes`) {
        body = u.searchParams.has("since") ? { items: changes, ...(nextCursor ? { nextCursor } : {}) } : { items: changes.slice(0, 10) };
      }
      return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/"]}>
        <Routes>
          <Route path="/" element={<Overview />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("the overview of a hub that does not answer", () => {
  it("says so in the cards, and does not go on loading", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ title: "Service Unavailable", status: 503 }), { status: 503, headers: { "Content-Type": "application/problem+json" } })));
    show();
    await waitFor(() => expect(screen.getByRole("region", { name: "Alerts" }).textContent).toContain("The hub did not answer."));
    expect(screen.queryByText("Loading…")).toBeNull();
  });

  it("says the recent changes were not read, beside clusters that were", async () => {
    hub([]);
    const inner = globalThis.fetch;
    vi.stubGlobal("fetch", async (url: string | URL | Request, init?: RequestInit) =>
      new URL(String(url), location.origin).pathname === `${api}/changes` ? new Response(JSON.stringify({ title: "Service Unavailable", status: 503 }), { status: 503, headers: { "Content-Type": "application/problem+json" } }) : inner(url, init),
    );
    show();
    const table = await screen.findByRole("table", { name: "Recent changes" });
    await waitFor(() => expect(table.textContent).toContain("The hub did not answer."));
  });
});

describe("the Changes card of the overview", () => {
  it("counts the changes and the clusters they were seen in, not the clusters by mode", async () => {
    hub([change(1, "cl-a", "machine.sysctls{=net.core.somaxconn}"), change(2, "cl-a", "RegistryMirrorConfig[docker.io].name"), change(3, "cl-c", "machine.type")]);
    show();
    const card = screen.getByRole("region", { name: "Changes" });
    await waitFor(() => expect(card.textContent).toContain("in 2clusters"));
    expect(card.textContent).toContain("3");
    expect(card.textContent).not.toMatch(/manage|observe/);
  });

  it("says one cluster, and marks counts the page did not hold", async () => {
    hub([change(1, "cl-a", "machine.type")]);
    const { unmount } = show();
    await waitFor(() => expect(screen.getByRole("region", { name: "Changes" }).textContent).toContain("in 1cluster"));
    unmount();
    hub([change(1, "cl-a", "machine.type")], "next");
    show();
    await waitFor(() => expect(screen.getByRole("region", { name: "Changes" }).textContent).toContain("in 1+clusters"));
  });

  it("shows the names a path carries in clear among the recent changes", async () => {
    hub([change(1, "cl-a", "machine.sysctls{=net.core.somaxconn}"), change(2, "cl-a", "RegistryMirrorConfig[docker.io].name")]);
    show();
    const table = await screen.findByRole("table", { name: "Recent changes" });
    await waitFor(() => expect(within(table).getByText("machine.sysctls{=net.core.somaxconn}")).toBeTruthy());
    expect(within(table).getByText("RegistryMirrorConfig[docker.io].name")).toBeTruthy();
  });
});
