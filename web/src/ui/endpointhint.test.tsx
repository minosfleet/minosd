// The hint for machines listed while Talos holds no API server's address
// shows only when the cluster's conditions carry that code.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { EndpointHint } from "./endpointhint";

const api = "/api/v1alpha1";

function hub(reasons: string[]) {
  const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  const fetched = vi.fn(async (url: string | URL | Request) => {
    const p = new URL(String(url), location.origin).pathname;
    if (p === `${api}/clusters/cl-a/health`) {
      return json({
        clusterId: "cl-a",
        status: "degraded",
        observedAt: new Date().toISOString(),
        conditions: reasons.map((reason) => ({ source: "talos", type: "observed", status: "false", reason, message: "talos/member" })),
        etcdMembers: [],
      });
    }
    return json({});
  });
  vi.stubGlobal("fetch", fetched);
  return fetched;
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <EndpointHint clusterId="cl-a" />
    </QueryClientProvider>,
  );
}

describe("the hint for the API servers' addresses", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("names the cluster endpoint and the commands when the conditions carry the code", async () => {
    hub(["no-api-server-addresses"]);
    show();
    expect(await screen.findByText(/Talos holds no address of an API server/)).toBeTruthy();
    expect(screen.getByText(/apply and upgrade refuse that list/)).toBeTruthy();
    expect(document.body.textContent).toContain("get endpoints kube-apiserver");
  });

  it("says nothing for another problem", async () => {
    const fetched = hub(["read-failed"]);
    const { container } = show();
    await waitFor(() => expect(fetched).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 20));
    expect(container.textContent).toBe("");
  });
});
