// Who changes the configuration, on a cluster's Settings tab: the three ways
// with the current one marked, the move to Git as a wizard (a token limited
// to the description, the CI steps, the wait), a version from Git that
// differs shown with its differences and taken with the etag read, the way
// back as one confirmation, and nothing to change for a viewer.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterSettings from "../screens/ClusterSettings";
import { ciSteps, leadLine, ledElsewhere } from "../lib/lead";

const api = "/api/v1alpha1";
const now = "2026-12-18T10:00:00Z";
const cluster = {
  id: "cl-a",
  name: "alpha",
  description: "",
  labels: {},
  apply: "report",
  etag: "7",
  createdAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now },
};
const operator = { kind: "user", userId: "us-2", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: "2026-12-19T00:00:00Z" };
const viewer = { ...operator, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }] };
const hubLead = { clusterId: "cl-a", by: "hub", state: "active", etag: "hub" };
const pending = { clusterId: "cl-a", by: "external", state: "pending", source: "git: lab", writerId: "tk-1", writerLive: true, etag: "e1" };

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}
let sent: Sent[] = [];
let lead: object = hubLead;
let me: object = operator;

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        const s = { method, path: u.pathname, headers: new Headers(init?.headers), body: init?.body ? JSON.parse(String(init.body)) : undefined };
        sent.push(s);
        if (u.pathname === `${api}/tokens`) {
          return json(201, { id: "tk-9", kind: "api", description: "CI", role: "operator", scope: "clusters", clusterIds: ["cl-a"], limit: "description", createdAt: now, expiresAt: now, secret: "minosd_token_secret" });
        }
        return json(200, lead);
      }
      switch (u.pathname) {
        case `${api}/me`:
          return json(200, me);
        case `${api}/clusters/cl-a`:
          return json(200, cluster);
        case `${api}/clusters/cl-a/lead`:
          return json(200, lead);
        case `${api}/clusters/cl-a/settings`:
          return json(200, { read: "notReported", machines: 0, observedAt: now, sections: [], notRead: [], tooMany: false });
        case `${api}/clusters/cl-a/intent`:
          return json(404, { type: "about:blank", title: "Not Found", status: 404 });
      }
      return json(200, { items: [] });
    }),
  );
}

let client: QueryClient;
function show(at: string) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Routes>
          <Route path="/clusters/:id/settings" element={<ClusterSettings />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const leadPuts = () => sent.filter((s) => s.method === "PUT" && s.path === `${api}/clusters/cl-a/lead`);

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  sent = [];
  lead = hubLead;
  me = operator;
});

describe("the lead's words", () => {
  it("names who leads and whether the console's edits are closed", () => {
    expect(leadLine(hubLead as never)).toBe("this hub");
    expect(leadLine(pending as never)).toBe("this hub, moving to git: lab");
    expect(leadLine({ ...pending, state: "active", writerLive: false } as never)).toBe("git: lab · its token is gone");
    expect(ledElsewhere(pending as never)).toBe(false);
    expect(ledElsewhere({ ...pending, state: "active" } as never)).toBe(true);
  });
  it("gives the CI a plan and a push with the token as a file", () => {
    const s = ciSteps("cl-a", location.origin, "clusters/alpha/");
    expect(s.plan[1]).toBe(`minosctl describe plan -f clusters/alpha/cluster.yaml --cluster-id cl-a --hub-url ${location.origin} --token-file "$MINOSD_TOKEN_FILE" --detailed-exitcode`);
    expect(s.push[1]).toContain("--force --replace-intent");
  });
});

describe("who changes the configuration", () => {
  it("marks the hub and moves the lead to Git through the wizard", async () => {
    hub();
    show("/clusters/cl-a/settings");
    const panel = await screen.findByRole("region", { name: "Who changes the configuration" });
    expect(await within(panel).findAllByText("current")).toHaveLength(1);
    fireEvent.click(await within(panel).findByRole("link", { name: "Lead from Git…" }));
    const wizard = await screen.findByRole("dialog", { name: "Lead alpha from Git" });
    fireEvent.change(within(wizard).getByLabelText("Where it is kept"), { target: { value: "git: lab" } });
    fireEvent.click(within(wizard).getByRole("button", { name: "Create the token" }));
    const shown = await screen.findByRole("alertdialog", { name: "The CI token" });
    expect(within(shown).getByText("minosd_token_secret")).toBeTruthy();
    fireEvent.click(within(shown).getByRole("button", { name: "I have copied it" }));
    const created = sent.find((s) => s.path === `${api}/tokens`);
    expect(created?.body).toMatchObject({ role: "operator", scope: "clusters", clusterIds: ["cl-a"], limit: "description" });
    fireEvent.click(within(wizard).getByRole("button", { name: "Wait for Git" }));
    await waitFor(() => expect(leadPuts()).toHaveLength(1));
    expect(leadPuts()[0]?.body).toEqual({ by: "external", source: "git: lab", writerId: "tk-9" });
    expect(leadPuts()[0]?.headers.get("If-Match")).toBe('"hub"');
  });

  it("shows a version from Git that differs and takes it with the etag read", async () => {
    lead = { ...pending, offer: { at: now, count: 2, differences: ["layer 1 (role controlplane) has another text", "versions.kubernetes is v1.36.3 in the hub, v1.35.1 in the version sent"], taken: false } };
    hub();
    show("/clusters/cl-a/settings?lead=git");
    const wizard = await screen.findByRole("dialog", { name: "Lead alpha from Git" });
    expect(within(wizard).getByText(/v1\.35\.1 in the version sent/)).toBeTruthy();
    expect(stepMarks(wizard)).toContain("tick");
    expect(stepMarks(wizard).filter((m) => m !== "tick" && !/^\d+$/.test(m))).toEqual([]);
    fireEvent.click(within(wizard).getByRole("button", { name: "Take it" }));
    await waitFor(() => expect(leadPuts()).toHaveLength(1));
    expect(leadPuts()[0]?.body).toEqual({ by: "external", source: "git: lab", writerId: "tk-1", takeOffer: true });
    expect(leadPuts()[0]?.headers.get("If-Match")).toBe('"e1"');
  });

  it("takes the lead back to the hub with one confirmation", async () => {
    lead = { ...pending, state: "active", etag: "e5" };
    hub();
    show("/clusters/cl-a/settings");
    const panel = await screen.findByRole("region", { name: "Who changes the configuration" });
    fireEvent.click(await within(panel).findByRole("button", { name: "Take the lead back…" }));
    const confirm = await screen.findByRole("alertdialog", { name: "Take the lead back to this hub?" });
    expect(within(confirm).getByText("tk-1")).toBeTruthy();
    await act(async () => {
      fireEvent.click(within(confirm).getByRole("button", { name: "Take the lead" }));
    });
    await waitFor(() => expect(leadPuts()).toHaveLength(1));
    expect(leadPuts()[0]?.body).toEqual({ by: "hub" });
    expect(leadPuts()[0]?.headers.get("If-Match")).toBe('"e5"');
  });

  it("gives a viewer nothing to change", async () => {
    me = viewer;
    lead = { ...pending, state: "active" };
    hub();
    show("/clusters/cl-a/settings?lead=git");
    const panel = await screen.findByRole("region", { name: "Who changes the configuration" });
    await screen.findByText("git: lab");
    expect(within(panel).queryByRole("button")).toBeNull();
    expect(within(panel).queryByRole("link")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

/** Each step's mark: a done step's is the drawn tick with no text, the others' their number as text. */
function stepMarks(root: ParentNode): string[] {
  return [...root.querySelectorAll("ol.vst > li")].map((li) => {
    const n = li.querySelector(".sh > .n");
    if (li.classList.contains("done")) {
      return n?.querySelector("svg.mk") && n.textContent === "" ? "tick" : `not drawn: "${n?.textContent ?? ""}"`;
    }
    return n?.querySelector(":scope > .nb")?.textContent ?? `no number: "${n?.textContent ?? ""}"`;
  });
}
