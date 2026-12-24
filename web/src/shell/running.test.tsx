import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { getGetClusterQueryKey, getListFleetApplyRequestsQueryKey, getListFleetUpgradeRequestsQueryKey } from "../api/gen/minosd";
import type { ApplyRequest, ApplyRequestPage, Cluster, UpgradeRequest } from "../api/gen/minosd.schemas";
import { Running, RUNNING, UPGRADING } from "./running";

function request(id: string, clusterId: string, intentVersion: number, state: ApplyRequest["state"] = "running"): ApplyRequest {
  return {
    id,
    clusterId,
    intentVersion,
    state,
    cancelRequested: false,
    acknowledgedWarnings: [],
    requestedBy: { kind: "user" },
    createdAt: "2026-12-02T12:00:00Z",
    updatedAt: "2026-12-02T12:00:00Z",
    machines: [],
  };
}

const upgrade = (id: string, clusterId: string, kind: string, toVersion: string, state: string, createdAt = "2026-12-02T12:00:00Z") => ({ id, clusterId, kind, toVersion, state, createdAt }) as unknown as UpgradeRequest;

function setup(page?: ApplyRequestPage, names: Record<string, string> = {}, upgrades: UpgradeRequest[] = []) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
  if (page) {
    client.setQueryData(getListFleetApplyRequestsQueryKey(RUNNING), page);
  }
  client.setQueryData(getListFleetUpgradeRequestsQueryKey(UPGRADING), { items: upgrades });
  for (const [id, name] of Object.entries(names)) {
    client.setQueryData(getGetClusterQueryKey(id), { id, name } as Cluster);
  }
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <header>
          <Running />
        </header>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { client, view };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("the running applies in the top bar", () => {
  it("reads the requests the agent took, and shows nothing when none runs", () => {
    expect(RUNNING.state).toEqual(["sent", "running"]);
    const { view } = setup({ items: [] });
    expect(view.container.querySelector("header")?.textContent).toBe("");
  });

  it("names one request's version and cluster once the name is read, and opens it", async () => {
    let answer: (r: Response) => void = () => undefined;
    const asked: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string | URL | Request) => {
        asked.push(new URL(String(url), location.origin).pathname);
        return new Promise<Response>((resolve) => (answer = resolve));
      }),
    );
    const { view } = setup({ items: [request("ar-1", "cl-1", 8)] });
    // Not drawn before the name: it would grow when the name arrives.
    expect(view.container.querySelector("header")?.textContent).toBe("");
    expect(asked).toEqual(["/api/v1alpha1/clusters/cl-1"]);
    answer(new Response(JSON.stringify({ id: "cl-1", name: "prod-us-gw" }), { status: 200, headers: { "Content-Type": "application/json" } }));
    const link = await screen.findByRole("link", { name: /1 running/ });
    expect(link.textContent).toBe("1 running · Applying version 8 on prod-us-gw");
    expect(link.getAttribute("href")).toBe("/clusters/cl-1/intent/requests/ar-1");
  });

  it("counts several and lists each with its cluster and state", () => {
    setup(
      {
        items: [request("ar-1", "cl-1", 8), request("ar-2", "cl-2", 3, "sent"), request("ar-3", "cl-3", 12)],
      },
      { "cl-1": "prod-us-gw", "cl-2": "stage-eu", "cl-3": "edge" },
    );
    expect(screen.getByRole("button", { name: "3 running" })).toBeTruthy();
    const rows = Array.from(document.querySelectorAll("#ops-menu a")).map((a) => [a.textContent, a.getAttribute("href")]);
    expect(rows).toEqual([
      ["Applying version 8 on prod-us-gwIn progress", "/clusters/cl-1/intent/requests/ar-1"],
      ["Applying version 3 on stage-euStarting", "/clusters/cl-2/intent/requests/ar-2"],
      ["Applying version 12 on edgeIn progress", "/clusters/cl-3/intent/requests/ar-3"],
    ]);
  });

  it("says there are more than a page holds", () => {
    setup({ items: [request("ar-1", "cl-1", 8), request("ar-2", "cl-2", 3)], nextCursor: "c" }, { "cl-1": "a", "cl-2": "b" });
    expect(screen.getByRole("button", { name: "2+ running" })).toBeTruthy();
  });

  it("names an upgrade that runs, and one that waits on a pause", () => {
    expect(UPGRADING.state).toEqual(["sent", "running", "paused"]);
    const one = (u: UpgradeRequest) => {
      const { view } = setup({ items: [] }, { "cl-1": "prod" }, [u]);
      const link = screen.getByRole("link");
      const said = [link.textContent, link.getAttribute("href")];
      view.unmount();
      return said;
    };
    expect(one(upgrade("up-1", "cl-1", "talos", "v1.14.9", "running"))).toEqual(["1 running · Upgrading Talos to v1.14.9 on prod", "/clusters/cl-1/upgrades/up-1"]);
    expect(one(upgrade("up-2", "cl-1", "kubernetes", "v1.37.2", "paused"))).toEqual(["1 paused · Upgrading Kubernetes to v1.37.2 on prod", "/clusters/cl-1/upgrades/up-2"]);
  });

  it("counts applies and upgrades together, newest first, the paused apart", () => {
    setup({ items: [request("ar-1", "cl-1", 8)] }, { "cl-1": "prod", "cl-2": "edge", "cl-3": "lab" }, [
      upgrade("up-1", "cl-2", "talos", "v1.14.9", "running", "2026-12-02T13:00:00Z"),
      upgrade("up-2", "cl-3", "kubernetes", "v1.37.2", "paused", "2026-12-02T11:00:00Z"),
    ]);
    expect(screen.getByRole("button", { name: "2 running, 1 paused" })).toBeTruthy();
    expect(Array.from(document.querySelectorAll("#ops-menu a")).map((a) => a.textContent)).toEqual(["Upgrading Talos to v1.14.9 on edgeIn progress", "Applying version 8 on prodIn progress", "Upgrading Kubernetes to v1.37.2 on labPaused"]);
  });
});
