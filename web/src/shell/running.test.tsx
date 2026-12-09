import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { getGetClusterQueryKey, getListFleetApplyRequestsQueryKey } from "../api/gen/minosd";
import type { ApplyRequest, ApplyRequestPage, Cluster } from "../api/gen/minosd.schemas";
import { Running, RUNNING } from "./running";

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

function setup(page?: ApplyRequestPage, names: Record<string, string> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
  if (page) {
    client.setQueryData(getListFleetApplyRequestsQueryKey(RUNNING), page);
  }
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
    expect(link.textContent).toBe("1 running · v8 on prod-us-gw");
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
      ["v8 on prod-us-gwrunning", "/clusters/cl-1/intent/requests/ar-1"],
      ["v3 on stage-eutaken", "/clusters/cl-2/intent/requests/ar-2"],
      ["v12 on edgerunning", "/clusters/cl-3/intent/requests/ar-3"],
    ]);
  });

  it("says there are more than a page holds", () => {
    setup({ items: [request("ar-1", "cl-1", 8), request("ar-2", "cl-2", 3)], nextCursor: "c" }, { "cl-1": "a", "cl-2": "b" });
    expect(screen.getByRole("button", { name: "2+ running" })).toBeTruthy();
  });
});
