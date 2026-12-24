// The overview's etcd row counts the control planes whose etcd service Talos
// reports running and healthy: the etcd component. The hub reports no health
// of a member, so members without one must not read as unhealthy.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import ClusterSummary from "./ClusterSummary";
import { unasked } from "../test/answers";

const api = "/api/v1alpha1";

type Etcd = { ready: number; desired: number; state: string } | undefined;

function hub(etcd: Etcd) {
  const seen = new Date().toISOString();
  const cluster = {
    id: "cl-a",
    name: "alpha",
    labels: {},
    etag: "1",
    createdAt: seen,
    leadBy: "hub", attachment: { state: "connected", mode: "observe", attachedAt: seen, lastSeenAt: seen },
    observed: {
      observedAt: seen,
      talosVersions: ["v1.14.6"],
      kubernetesVersion: "v1.35.1",
      health: "healthy",
      machines: { total: 3, controlPlane: 3, worker: 0, ready: 3 },
    },
  };
  const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const p = new URL(String(url), location.origin).pathname;
      if (p === `${api}/clusters/cl-a`) return json(cluster);
      if (p === `${api}/clusters/cl-a/health`) {
        // As the hub sends them: no `healthy` on a member.
        return json({
          clusterId: "cl-a",
          status: "healthy",
          observedAt: seen,
          conditions: [],
          etcdMembers: ["58cf", "9508", "c397"].map((id) => ({ memberId: id, name: id, learner: false, peerUrls: [] })),
        });
      }
      if (p === `${api}/clusters/cl-a/components`) {
        return json({
          clusterId: "cl-a",
          kubernetes: "read",
          talosNotRead: etcd?.state === "unknown" ? ["services"] : [],
          observedAt: seen,
          components: etcd ? [{ name: "etcd", kind: "service", source: "talos", versions: ["3.6.5"], images: [], moreImages: false, ...etcd }] : [],
        });
      }
      return unasked(p);
    }),
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/clusters/cl-a"]}>
        <Routes>
          <Route path="/clusters/:id" element={<ClusterSummary />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** The value cell of the overview's "etcd" row. */
async function etcdRow() {
  await screen.findByRole("heading", { level: 1, name: "alpha" });
  const label = (await screen.findAllByText("etcd")).find((x) => x.tagName === "DT" || x.closest("dt"));
  expect(label).toBeTruthy();
  const dd = (label?.closest("dt") ?? label)?.nextElementSibling as HTMLElement;
  expect(dd).toBeTruthy();
  return dd;
}

beforeEach(() => {
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("the overview's etcd row", () => {
  it("is healthy when Talos says etcd is healthy on every control plane, though no member carries a health", async () => {
    hub({ ready: 3, desired: 3, state: "healthy" });
    show();
    const dd = await etcdRow();
    expect(dd.textContent).toBe("3 of 3 healthy");
    expect(dd.querySelector(".s")?.classList.contains("ok")).toBe(true);
  });

  it("is red when etcd is healthy on no control plane", async () => {
    hub({ ready: 0, desired: 3, state: "unhealthy" });
    show();
    const dd = await etcdRow();
    expect(dd.textContent).toBe("0 of 3 healthy");
    expect(dd.querySelector(".s")?.classList.contains("crit")).toBe(true);
  });

  it("says unknown when Talos did not answer for its services", async () => {
    hub({ ready: 0, desired: 3, state: "unknown" });
    show();
    const dd = await etcdRow();
    expect(dd.textContent).toBe("Unknown");
    expect(dd.querySelector(".s")?.classList.contains("crit")).toBe(false);
  });

  it("is a dash when there is no etcd component", async () => {
    hub(undefined);
    show();
    const dd = await etcdRow();
    expect(dd.textContent).toBe("—");
  });
});
