// The Access screen's two views, the Give access panel and a cluster's
// Access tab: what each shows of the hub's answers and what Give access
// sends.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import Access from "./Access";
import ClusterAccess from "./ClusterAccess";
import type { Caller } from "../api/gen/minosd.schemas";
import { grantSentence, parseLabels } from "../ui/access";

const api = "/api/v1alpha1";
const now = "2026-11-29T10:00:00Z";
const admin: Caller = { kind: "user", userId: "us-9", grants: [{ role: "admin", scope: "fleet", clusterIds: [] }], expiresAt: now };
const viewer: Caller = { ...admin, grants: [{ role: "viewer", scope: "clusters", clusterIds: ["cl-a"] }] };
let me: Caller = admin;

const clusters = [
  { id: "cl-a", name: "prod-eu-1", labels: { env: "prod" } },
  { id: "cl-b", name: "prod-eu-2", labels: { env: "prod", team: "pay" } },
  { id: "cl-c", name: "lab-3", labels: { env: "dev" } },
];
const access = {
  items: [
    { subject: { kind: "group", id: "platform" }, role: "admin", from: [{ source: "group", role: "admin", scope: "fleet", roleBindingId: "rb-1" }] },
    { subject: { kind: "user", id: "us-9" }, name: "Robin", role: "admin", from: [{ source: "bootstrap", role: "admin", scope: "fleet" }] },
    { subject: { kind: "group", id: "oncall" }, role: "operator", from: [{ source: "group", role: "operator", scope: "labels", clusterLabels: { env: "prod" }, roleBindingId: "rb-2" }] },
  ],
};

interface Sent {
  method: string;
  path: string;
  query: URLSearchParams;
  body: unknown;
}
let sent: Sent[] = [];

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const s: Sent = { method: init?.method ?? "GET", path: u.pathname, query: u.searchParams, body: init?.body ? JSON.parse(String(init.body)) : undefined };
      sent.push(s);
      if (s.method === "POST" && s.path === `${api}/role-bindings`) return json(201, { id: "rb-new", ...(s.body as object), createdAt: now, etag: "e" });
      if (s.path === `${api}/me`) return json(200, me);
      if (s.path === `${api}/clusters`) {
        // The server's label filter: every key=value must hold.
        const want = (u.searchParams.get("label") ?? "").split(",").filter(Boolean).map((r) => r.split("="));
        const items = clusters.filter((c) => want.every(([k, v]) => (c.labels as Record<string, string>)[k ?? ""] === v));
        return json(200, { items });
      }
      if (s.path === `${api}/clusters/cl-a/access`) return json(200, access);
      if (s.path === `${api}/clusters/cl-a`) return json(200, { ...clusters[0], etag: "e", createdAt: now, attachment: { state: "connected" }, apply: "report" });
      if (s.path === `${api}/groups`) return json(200, { items: [{ name: "oncall", users: 3, lastSignInAt: now }] });
      return json(200, { items: [] });
    }),
  );
}

function show(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/access" element={<Access />} />
          <Route path="/clusters/:id/access" element={<ClusterAccess />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  sent = [];
  me = admin;
});

describe("by cluster", () => {
  it("shows who reaches the chosen cluster and from where, the bootstrap admin and a grant by labels included", async () => {
    hub();
    show("/access?cluster=cl-a");
    const table = await screen.findByRole("table", { name: "Who reaches this cluster" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(4));
    expect(within(table).getByText("oncall").closest("tr")?.textContent).toContain("operator on env=prod");
    expect(within(table).getByText("Robin").closest("tr")?.textContent).toContain("bootstrap admin of this hub");
    expect(within(table).getByText("platform").closest("tr")?.textContent).toContain("admin on all clusters");
  });

  it("gives access by labels from the panel, says what it gives first, and sends the labels", async () => {
    hub();
    show("/access?cluster=cl-a");
    fireEvent.click(await screen.findByRole("button", { name: "Give access here" }));
    const form = await screen.findByRole("form", { name: "Give access" });
    fireEvent.change(within(form).getByRole("combobox", { name: "Group, as the provider sends it" }), { target: { value: "oncall" } });
    fireEvent.click(within(form).getByRole("radio", { name: /operator/ }));
    fireEvent.click(within(form).getByRole("radio", { name: "Clusters with labels" }));
    fireEvent.change(within(form).getByRole("textbox", { name: "Labels, as key=value" }), { target: { value: "env=prod" } });
    await waitFor(() => expect(form.textContent).toContain("Matches 2 clusters now: prod-eu-1, prod-eu-2"));
    expect(form.textContent).toContain("Group oncall gets operator");
    expect(form.textContent).toContain("on clusters with env=prod (2 now).");
    fireEvent.click(within(form).getByRole("button", { name: "Give access" }));
    await waitFor(() => expect(sent.some((s) => s.method === "POST")).toBe(true));
    expect(sent.find((s) => s.method === "POST")?.body).toEqual({
      subject: { kind: "group", id: "oncall" },
      role: "operator",
      scope: "labels",
      clusterIds: [],
      clusterLabels: { env: "prod" },
    });
  });

  it("starts the panel on the chosen cluster, and gives admin on all clusters only", async () => {
    hub();
    show("/access?cluster=cl-a");
    fireEvent.click(await screen.findByRole("button", { name: "Give access here" }));
    const form = await screen.findByRole("form", { name: "Give access" });
    expect((within(form).getByRole("radio", { name: "Chosen clusters" }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(within(form).getByRole("radio", { name: /admin/ }));
    expect(within(form).queryByRole("radio", { name: "Clusters with labels" })).toBeNull();
    fireEvent.change(within(form).getByRole("combobox", { name: "Group, as the provider sends it" }), { target: { value: "platform" } });
    expect(form.textContent).toContain("Group platform gets admin");
    expect(form.textContent).toContain("on all clusters, also those attached later.");
  });
});

describe("a cluster's Access tab", () => {
  it("shows a viewer who reaches the cluster, with no way to give access", async () => {
    me = viewer;
    hub();
    show("/clusters/cl-a/access");
    const table = await screen.findByRole("table", { name: "Who reaches this cluster" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(4));
    expect(screen.queryByRole("button", { name: "Give access here" })).toBeNull();
    expect(within(table).queryAllByRole("link")).toHaveLength(0);
  });
});

describe("the panel's words", () => {
  it("reads labels strictly and says what a grant gives", () => {
    expect(parseLabels("env=prod, team=pay")).toEqual({ labels: { env: "prod", team: "pay" } });
    expect(parseLabels("env")).toHaveProperty("error");
    expect(parseLabels("")).toHaveProperty("error");
    expect(parseLabels("-env=prod")).toHaveProperty("error");
    expect(grantSentence("Group ops", "viewer", { scope: "clusters", ids: ["cl-a", "cl-b"], labels: "" }, undefined, new Map([["cl-a", "alpha"]]))).toBe(
      "Group ops gets viewer (reading) on alpha, cl-b.",
    );
  });
});
