// What the lists of the fleet say when they are empty, on the real screens
// against a stand-in for the hub: why they are empty when the hub shows why
// (no cluster at all, or no agent has reported), and never a reason the hub
// does not show.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import Changes from "./Changes";
import ClusterSummary from "./ClusterSummary";
import Machines from "./Machines";
import Overview from "./Overview";

const api = "/api/v1alpha1";
const now = "2026-11-21T10:00:00Z";

const NO_CLUSTER = "No cluster is attached yet.";
const NOT_OBSERVED = "Nothing is observed until the agent reports.";

/**
 * The fleets the hub can show: no cluster, clusters no agent has reported,
 * one cluster that was observed, and more clusters than one page holds:
 * "large" has an observed cluster in its first page and another past it,
 * "far" has its only observed cluster past it.
 */
type Fleet = "none" | "pending" | "observed" | "large" | "far";

function cluster(id: string, name: string, observed: boolean) {
  return {
    id,
    name,
    labels: {},
    etag: "1",
    createdAt: now,
    attachment: observed ? { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now } : { state: "pending", mode: "observe" },
    ...(observed
      ? {
          observed: {
            observedAt: now,
            talosVersions: ["v1.14.5"],
            kubernetesVersion: "v1.37.1",
            health: "healthy",
            machines: { total: 3, controlPlane: 3, worker: 0, ready: 3 },
          },
        }
      : {}),
  };
}

function fleetOf(f: Fleet) {
  if (f === "none") return [];
  if (f === "pending") return [cluster("cl-a", "alpha", false), cluster("cl-b", "beta", false)];
  if (f === "large" || f === "far") {
    const n = (i: number) => String(i).padStart(3, "0");
    return [
      cluster("cl-000", "c000", f === "large"),
      ...Array.from({ length: 199 }, (_, i) => cluster(`cl-${n(i + 1)}`, `c${n(i + 1)}`, false)),
      cluster("cl-200", "c200", true),
    ];
  }
  return [cluster("cl-a", "alpha", false), cluster("cl-b", "beta", true)];
}

/**
 * A stand-in for the hub with a fleet whose lists of machines and changes
 * are empty. The list of clusters takes the filter by attachment state and
 * the page size, as the hub does; with `hold`, it answers only when released.
 * A cluster is read by its id; its health is what the hub answers before an
 * agent has reported: unknown, with no condition and no etcd member.
 */
function hub(f: Fleet, hold?: Promise<void>) {
  const clusters = fleetOf(f);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const u = new URL(String(url), location.origin);
      let body: unknown = { items: [] };
      if (u.pathname === `${api}/clusters`) {
        await hold;
        const states = u.searchParams.getAll("attachmentState");
        const size = Number(u.searchParams.get("pageSize") ?? "50");
        const items = clusters.filter((c) => !states.length || states.includes(c.attachment.state));
        body = { items: items.slice(0, size), ...(items.length > size ? { nextCursor: "next" } : {}) };
      }
      const parts = /^\/api\/v1alpha1\/clusters\/([^/]+)\/components$/.exec(u.pathname);
      if (parts) {
        return new Response(JSON.stringify({ clusterId: parts[1], kubernetes: "notReported", talosNotRead: [], components: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      const one = /^\/api\/v1alpha1\/clusters\/([^/]+)(\/health)?$/.exec(u.pathname);
      if (one) {
        const c = clusters.find((x) => x.id === one[1]);
        if (!c) return new Response(JSON.stringify({ status: 404 }), { status: 404, headers: { "Content-Type": "application/problem+json" } });
        body = one[2] ? { clusterId: c.id, status: "unknown", conditions: [], etcdMembers: [] } : c;
      }
      return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
}

function show(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/" element={<Overview />} />
          <Route path="/machines" element={<Machines />} />
          <Route path="/changes" element={<Changes />} />
          <Route path="/clusters/:id" element={<ClusterSummary />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** The sentence of the empty list in the main table, once nothing loads. */
async function emptySentence(table: string): Promise<string> {
  const cell = await waitFor(() => {
    const td = screen.getByRole("table", { name: table }).querySelector("td.empty");
    expect(td).toBeTruthy();
    expect(td?.textContent).not.toContain("Loading");
    return td;
  });
  return cell?.textContent ?? "";
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("the empty list of the fleet's machines", () => {
  it.each([
    ["none", NO_CLUSTER],
    ["pending", NOT_OBSERVED],
    ["observed", "No machine observed yet."],
  ] as const)("with a fleet of %s clusters says %j", async (f, sentence) => {
    hub(f);
    show("/machines");
    expect(await emptySentence("Machines")).toBe(sentence);
  });

  it("says nothing it cannot know while the clusters are read", async () => {
    let release = () => {};
    hub("pending", new Promise<void>((r) => (release = r)));
    show("/machines");
    await waitFor(() => expect(screen.getByRole("table", { name: "Machines" }).querySelector("td.empty")).toBeTruthy());
    expect(screen.getByRole("table", { name: "Machines" }).querySelector("td.empty")?.textContent).toBe("Loading…");
    release();
    expect(await emptySentence("Machines")).toBe(NOT_OBSERVED);
  });

  it("names the filter when one is set", async () => {
    hub("pending");
    show("/machines?q=role%3Aworker");
    expect(await emptySentence("Machines")).toBe(`No machines match "role:worker". Clear`);
  });
});

describe("the empty timeline of the fleet's changes", () => {
  it.each([
    ["none", NO_CLUSTER],
    ["pending", NOT_OBSERVED],
    ["observed", "No change observed yet."],
  ] as const)("with a fleet of %s clusters says %j", async (f, sentence) => {
    hub(f);
    show("/changes");
    expect(await emptySentence("Changes")).toBe(sentence);
  });
});

describe("a cluster's summary before its agent reports", () => {
  it("says nothing is observed in its conditions and its etcd members", async () => {
    hub("pending");
    show("/clusters/cl-a");
    expect(await emptySentence("Health conditions")).toBe(NOT_OBSERVED);
    expect(await emptySentence("etcd members")).toBe(NOT_OBSERVED);
  });
});

describe("the overview", () => {
  it.each([
    ["none", NO_CLUSTER],
    ["pending", NOT_OBSERVED],
    ["observed", "No change observed yet."],
  ] as const)("with a fleet of %s clusters and no change says %j under recent changes", async (f, sentence) => {
    hub(f);
    show("/");
    expect(await emptySentence("Recent changes")).toBe(sentence);
  });

  /** A summary card by its title: its figure and its lines. */
  const card = (container: HTMLElement, title: string) => container.querySelector(`section.sum[aria-label="${title}"]`);

  // No cluster is counted as none of anything, as the Clusters card counts it;
  // clusters no agent has reported leave their machines and versions uncounted.
  it.each([
    ["none", NO_CLUSTER, "0"],
    ["pending", NOT_OBSERVED, "—"],
  ] as const)("with a fleet of %s clusters states no count of what was not observed", async (f, sentence, fig) => {
    hub(f);
    const { container } = show("/");
    await waitFor(() => expect(card(container, "Versions")?.querySelector("li.why")?.textContent).toBe(sentence));
    for (const title of ["Clusters", "Machines", "Versions"]) {
      if (title === "Clusters") {
        expect(card(container, title)?.querySelector(".fig b")?.textContent, title).toBe(f === "none" ? "0" : "2");
        continue;
      }
      expect(card(container, title)?.querySelector(".fig b")?.textContent, title).toBe(fig);
      expect(card(container, title)?.querySelector("li.why")?.textContent, title).toBe(sentence);
      expect(card(container, title)?.querySelectorAll("li"), title).toHaveLength(1);
    }
  });

  it("says which clusters it looked at when none of the first page was observed", async () => {
    hub("far");
    const { container } = show("/");
    const sentence = "Nothing observed in the first 200 clusters by name.";
    await waitFor(() => expect(card(container, "Versions")?.querySelector("li.why")?.textContent).toBe(sentence));
    for (const title of ["Machines", "Versions"]) {
      expect(card(container, title)?.querySelector(".fig b")?.textContent, title).toBe("—");
      expect(card(container, title)?.querySelector("li.why")?.textContent, title).toBe(sentence);
    }
  });

  it("keeps its counts, marked as partial, when the first page holds an observed cluster", async () => {
    hub("large");
    const { container } = show("/");
    await waitFor(() => expect(card(container, "Clusters")?.querySelector(".fig b")?.textContent).toBe("200+"));
    expect(card(container, "Machines")?.querySelector(".fig b")?.textContent).toBe("3+");
  });

  it("states no count in its cards before the clusters are read", async () => {
    let release = () => {};
    hub("observed", new Promise<void>((r) => (release = r)));
    const { container } = show("/");
    // The cards whose lines are made of counts.
    for (const title of ["Clusters", "Machines", "Versions"]) {
      expect(card(container, title), title).toBeTruthy();
      expect(card(container, title)?.querySelectorAll("li"), title).toHaveLength(0);
      expect(card(container, title)?.querySelector(".fig b")?.textContent, title).toBe("…");
    }
    release();
    await waitFor(() => expect([...(card(container, "Clusters")?.querySelectorAll("li") ?? [])].map((li) => li.textContent)).toEqual(["1 healthy", "1 waiting for an agent"]));
  });
});
