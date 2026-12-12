// A control plane on two versions needs attention: an upgrade does this for
// minutes, one that failed or stopped leaves it so (night test, n4: the
// overview said "Nothing needs attention" while one control plane alone ran
// the new API server and controller manager). The helper judges only the
// control plane's static pods, and never ones Talos did not answer for.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ClusterComponents } from "../api/gen/minosd.schemas";
import { mixedControlPlane } from "../lib/components";
import ClusterSummary from "./ClusterSummary";

const api = "/api/v1alpha1";

const comp = (kind: string, name: string, versions: string[]) => ({ name, kind, source: "talos", versions, images: [], moreImages: false, ready: 3, desired: 3, state: "healthy" });
const read = (cs: ReturnType<typeof comp>[], talosNotRead: string[] = []) => ({ clusterId: "cl-a", kubernetes: "read", talosNotRead, observedAt: new Date().toISOString(), components: cs }) as ClusterComponents;
const n4 = [
  comp("staticPod", "kube-apiserver", ["v1.37.4", "v1.36.3"]),
  comp("staticPod", "kube-controller-manager", ["v1.36.3", "v1.37.4"]),
  comp("staticPod", "kube-scheduler", ["v1.36.3"]),
  comp("service", "kubelet", ["v1.36.3"]),
];
const even = [comp("staticPod", "kube-apiserver", ["v1.36.3"]), comp("staticPod", "kube-scheduler", ["v1.36.3"]), comp("service", "kubelet", ["v1.36.3", "v1.37.4"])];

describe("mixedControlPlane", () => {
  it("names the rows, sorted by version, and the highest version of the control plane", () => {
    const m = mixedControlPlane(read(n4));
    expect(m?.highest).toBe("v1.37.4");
    expect(m?.rows).toEqual([
      { name: "API server", versions: ["v1.36.3", "v1.37.4"], mixed: true },
      { name: "Controller manager", versions: ["v1.36.3", "v1.37.4"], mixed: true },
      { name: "Scheduler", versions: ["v1.36.3"], mixed: false },
      { name: "Kubelet", versions: ["v1.36.3"], mixed: false },
    ]);
  });

  it("sorts versions as numbers, a pre-release before its release", () => {
    const m = mixedControlPlane(read([comp("staticPod", "kube-apiserver", ["v1.37.10", "v1.37.9", "v1.37.10-rc.1"])]));
    expect(m?.rows[0]?.versions).toEqual(["v1.37.9", "v1.37.10-rc.1", "v1.37.10"]);
    expect(m?.highest).toBe("v1.37.10");
  });

  it("is not mixed when only kubelets differ, nor when Talos did not answer for the static pods", () => {
    expect(mixedControlPlane(read(even))).toBeUndefined();
    expect(mixedControlPlane(read(n4, ["staticPods"]))).toBeUndefined();
    expect(mixedControlPlane(undefined)).toBeUndefined();
  });
});

function hub(components: ClusterComponents, state = "connected") {
  const seen = new Date().toISOString();
  const cluster = {
    id: "cl-a",
    name: "alpha",
    labels: {},
    etag: "1",
    createdAt: seen,
    attachment: { state, mode: "manage", attachedAt: seen, lastSeenAt: seen },
    observed: { observedAt: seen, talosVersions: ["v1.14.6"], kubernetesVersion: "v1.37.4", health: "healthy", machines: { total: 3, controlPlane: 3, worker: 0, ready: 3 } },
  };
  const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const p = new URL(String(url), location.origin).pathname;
      if (p === `${api}/clusters/cl-a`) return json(cluster);
      if (p === `${api}/clusters/cl-a/health`) return json({ clusterId: "cl-a", status: "healthy", observedAt: seen, conditions: [], etcdMembers: [] });
      if (p === `${api}/clusters/cl-a/components`) return json(components);
      return json({ items: [] });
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

beforeEach(() => {
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1400);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("the cluster's overview", () => {
  it("says a mixed control plane needs attention, with its versions and the command", async () => {
    hub(read(n4));
    show();
    const title = await screen.findByText("The control plane is mixed");
    const alert = title.closest(".alert") as HTMLElement;
    expect(alert.textContent).toContain("API server v1.36.3, v1.37.4; Controller manager v1.36.3, v1.37.4.");
    expect(alert.textContent).toContain("If none runs, finish it with talosctl upgrade-k8s --to v1.37.4.");
    expect(screen.queryByText("Nothing needs attention in the last report.")).toBeNull();
  });

  it("says nothing of kubelets on two versions alone", async () => {
    hub(read(even));
    show();
    await screen.findByText("Nothing needs attention in the last report.");
    expect(screen.queryByText("The control plane is mixed")).toBeNull();
  });
});
