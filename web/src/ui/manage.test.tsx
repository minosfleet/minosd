// The management slider of a cluster's frame and its panel: the slider's
// state from the agent's mode and the hub's setting `apply`, text only for a
// viewer, the owner's command with its fields kept per cluster, `apply` set
// to onRequest once the agent reports manage and to report first on the way
// off (each with If-Match), the panel closing only by its ✕ while the agent
// is awaited, and the pause of applying on the Attachment tab.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterAttachment from "../screens/ClusterAttachment";
import { loadWhere, manageCommand, slider, sliderWords } from "../lib/manage";

const api = "/api/v1alpha1";
const now = "2026-11-27T01:00:00Z";

const base = {
  id: "cl-a",
  name: "alpha",
  description: "edge",
  labels: { env: "prod" },
  apply: "report",
  etag: "7",
  createdAt: now,
  attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now },
  observed: { observedAt: now, talosVersions: ["v1.14.5"], kubernetesVersion: "v1.35.1", health: "healthy", machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 } },
};
const operator = { kind: "user", userId: "us-2", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: "2026-11-28T00:00:00Z" };
const viewer = { ...operator, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }] };

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}
let sent: Sent[] = [];
let cluster: Record<string, unknown> = base;
let me: object = operator;
const IMG = `registry.example.test/minosd/minosd-agent:v0.1.0@sha256:${"a".repeat(64)}`;
const MIMG = `registry.example.test/minosd/minosd-agent-manage:v0.1.0@sha256:${"b".repeat(64)}`;
/** The agent's images the hub was given. */
let images: object = { agentImage: IMG, agentManageImage: MIMG };
/** What a write answers; by default it takes the body's `apply` into the cluster, with a new version. */
let answer: (s: Sent) => Response = (s) => {
  cluster = { ...cluster, apply: (s.body as { apply: string }).apply, etag: String(Number(cluster.etag) + 1) };
  return json(200, cluster);
};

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
        return answer(s);
      }
      switch (u.pathname) {
        case `${api}/me`:
          return json(200, me);
        case `${api}/clusters/cl-a`:
          return json(200, cluster);
        case `${api}/agent-images`:
          return json(200, images);
      }
      return json(200, { items: [] });
    }),
  );
}

const seen = { where: "" };
function Where() {
  const l = useLocation();
  useEffect(() => {
    seen.where = l.pathname + l.search;
  });
  return null;
}

let client: QueryClient;
function show(at: string) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Where />
        <Routes>
          <Route path="/clusters/:id/attachment" element={<ClusterAttachment />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** The agent says a mode, and the live stream's event makes the console read the cluster again. */
async function agentSays(mode: "observe" | "manage") {
  cluster = { ...cluster, attachment: { ...(cluster.attachment as object), mode }, etag: String(Number(cluster.etag) + 1) };
  await act(async () => {
    await client.invalidateQueries();
  });
}

// jsdom gives every box the size 0 at 0,0: a click at 5,5 on the dialog element itself is on its backdrop.
const clickOutside = (d: HTMLElement) => {
  fireEvent.pointerDown(d, { clientX: 5, clientY: 5 });
  fireEvent.click(d, { clientX: 5, clientY: 5 });
};

const puts = () => sent.filter((s) => s.method === "PUT" && s.path === `${api}/clusters/cl-a`);

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
  sent = [];
  cluster = base;
  me = operator;
  images = { agentImage: IMG, agentManageImage: MIMG };
  answer = (s) => {
    cluster = { ...cluster, apply: (s.body as { apply: string }).apply, etag: String(Number(cluster.etag) + 1) };
    return json(200, cluster);
  };
});

describe("the slider's state", () => {
  it.each([
    ["observe", "report", "off", "off · observe"],
    ["observe", undefined, "off", "off · observe"],
    ["observe", "onRequest", "off", "off · observe"],
    ["manage", "onRequest", "on", "on · applies on request"],
    ["manage", "report", "paused", "on · applying paused"],
  ] as const)("%s with apply %s: %s", (mode, apply, want, words) => {
    const s = slider(mode, apply);
    expect(s).toBe(want);
    expect(sliderWords(s)).toBe(words);
  });
});

describe("the owner's command", () => {
  it("names the cluster's id, the kubeconfig and the context; placeholders until they are usable", () => {
    expect(manageCommand(true, "cl-a", { kubeconfig: "~/alpha/kubeconfig", context: "admin@alpha" })).toBe("minosctl manage on --cluster-id cl-a --kubeconfig ~/alpha/kubeconfig --kube-context admin@alpha --agent-manage-image IMAGE@sha256:DIGEST");
    expect(manageCommand(false, "cl-a", { kubeconfig: "", context: "a b" })).toBe("minosctl manage off --cluster-id cl-a --kubeconfig KUBECONFIG_FILE --kube-context KUBE_CONTEXT --agent-image IMAGE@sha256:DIGEST");
    expect(manageCommand(true, "cl-a", { kubeconfig: "~/my dir/k'c", context: "x" })).toBe(`minosctl manage on --cluster-id cl-a --kubeconfig ~/'my dir/k'\\''c' --kube-context x --agent-manage-image IMAGE@sha256:DIGEST`);
  });

  it("leaves the context empty until typed and survives blocked storage", () => {
    expect(loadWhere("cl-z")).toEqual({ kubeconfig: "", context: "" });
    const get = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    expect(loadWhere("cl-z")).toEqual({ kubeconfig: "", context: "" });
    get.mockRestore();
  });
});

describe("the management slider", () => {
  it("is text only for a viewer", async () => {
    me = viewer;
    hub();
    show("/clusters/cl-a/attachment");
    await screen.findByText("off · observe");
    expect(screen.queryByRole("switch")).toBeNull();
    // Nor does the panel open from its address.
    cleanup();
    show("/clusters/cl-a/attachment?manage=on");
    await screen.findByText("off · observe");
    expect(screen.queryByRole("heading", { name: "Turn management on" })).toBeNull();
  });

  it("is not there before an agent joined", async () => {
    cluster = { ...base, attachment: { state: "pending", mode: "observe" } };
    hub();
    show("/clusters/cl-a/attachment");
    await screen.findByRole("heading", { name: /^Added, no agent yet/ });
    expect(screen.queryByText(/Management/)).toBeNull();
    // Nothing is known to be in the cluster yet: the inventory is what attach will create.
    expect(screen.getByRole("heading", { name: "What attach creates in the cluster" })).toBeTruthy();
    expect(screen.queryByText(/What attach created/)).toBeNull();
  });

  it("turns on: the command, the wait for the agent, then apply onRequest with If-Match on a click", async () => {
    hub();
    show("/clusters/cl-a/attachment");
    const sw = await screen.findByRole("switch", { name: /Management off · observe/ });
    expect(sw.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(sw);
    const panel = (await screen.findByRole("heading", { name: "Turn management on" })).closest("dialog") as HTMLElement;
    expect(seen.where).toBe("/clusters/cl-a/attachment?manage=on");
    await within(panel).findByText(`minosctl manage on --cluster-id cl-a --kubeconfig KUBECONFIG_FILE --kube-context KUBE_CONTEXT --agent-manage-image ${MIMG} --agent-image ${IMG}`);
    // With the observe image minosctl also writes the way back, which owners who attached from the console had not.
    expect(within(panel).getByText("It also writes manage-off.yaml: the way back with kubectl alone.")).toBeTruthy();
    // Opening the panel moves nothing: the header says what the cluster says, not "switching".
    expect(screen.getByRole("switch").getAttribute("data-state")).toBe("off");
    expect(screen.getByRole("switch").textContent).toBe("Management off · observe");
    // The fields are kept for this cluster.
    fireEvent.change(within(panel).getByLabelText("Kubeconfig file"), { target: { value: "~/alpha/kc" } });
    expect(within(panel).getByText(/--kubeconfig ~\/alpha\/kc --kube-context KUBE_CONTEXT /)).toBeTruthy();
    expect(loadWhere("cl-a").kubeconfig).toBe("~/alpha/kc");
    // The context under the key the cluster's other commands share.
    fireEvent.change(within(panel).getByLabelText("Kube context"), { target: { value: "admin@alpha-2" } });
    expect(localStorage.getItem("minosd.kubeContext.cl-a")).toBe("admin@alpha-2");
    expect(localStorage.getItem("minosd.kubeconfig.cl-a")).toBe("~/alpha/kc");
    // Nothing is written while the agent observes: the hub cannot switch it.
    expect(sent).toEqual([]);

    await agentSays("manage");
    // As after minosctl manage on, the hub only reports until a person asks.
    const ask = await within(panel).findByRole("button", { name: "Apply on request" });
    expect(puts()).toEqual([]);
    expect(screen.getByRole("switch").getAttribute("data-state")).toBe("paused");
    fireEvent.click(ask);
    await waitFor(() => expect(puts()).toHaveLength(1));
    expect(puts()[0]?.body).toEqual({ name: "alpha", description: "edge", labels: { env: "prod" }, apply: "onRequest" });
    expect(puts()[0]?.headers.get("If-Match")).toBe('"8"');
    await within(panel).findByText("Management is on");
    expect(screen.getByRole("switch").getAttribute("data-state")).toBe("on");
    expect(puts()).toHaveLength(1);
  });

  it("turns off: apply report first on a click, then the command, then the wait", async () => {
    cluster = { ...base, apply: "onRequest", attachment: { ...base.attachment, mode: "manage" } };
    hub();
    show("/clusters/cl-a/attachment");
    fireEvent.click(await screen.findByRole("switch", { name: /Management on · applies on request/ }));
    const panel = (await screen.findByRole("heading", { name: "Turn management off" })).closest("dialog") as HTMLElement;
    // Opening the panel writes nothing: applying is paused only on a click.
    const stop = await within(panel).findByRole("button", { name: "Stop applying" });
    expect(puts()).toEqual([]);
    expect(within(panel).queryByText(/minosctl manage off/)).toBeNull();
    fireEvent.click(stop);
    await waitFor(() => expect(puts()).toHaveLength(1));
    expect(puts()[0]?.body).toMatchObject({ apply: "report" });
    expect(puts()[0]?.headers.get("If-Match")).toBe('"7"');
    await within(panel).findByText(`minosctl manage off --cluster-id cl-a --kubeconfig KUBECONFIG_FILE --kube-context KUBE_CONTEXT --agent-image ${IMG}`);
    await agentSays("observe");
    await within(panel).findByText("Management is off");
    expect(puts()).toHaveLength(1);
  });

  it("fills the image of the new mode from the hub, and says when the hub was given none", async () => {
    expect(manageCommand(true, "cl-a", { kubeconfig: "k", context: "c" }, "not; an image")).toMatch(/--agent-manage-image IMAGE@sha256:DIGEST$/);
    // The observe image goes into manage on only, and only in its form.
    expect(manageCommand(true, "cl-a", { kubeconfig: "k", context: "c" }, MIMG, "not; an image")).toMatch(new RegExp(`--agent-manage-image \\S+${"b".repeat(64)}$`));
    expect(manageCommand(false, "cl-a", { kubeconfig: "k", context: "c" }, IMG, IMG)).not.toMatch(/--agent-image .* --agent-image/);
    hub();
    show("/clusters/cl-a/attachment?manage=on");
    const panel = (await screen.findByRole("heading", { name: "Turn management on" })).closest("dialog") as HTMLElement;
    const esc = (x: string) => x.replace(/[\\^$.*+?()[\]{}|/]/g, "\\$&");
    await within(panel).findByText(new RegExp(`--agent-manage-image ${esc(MIMG)} --agent-image ${esc(IMG)}$`));
    expect(within(panel).queryByText(/started without/)).toBeNull();
    cleanup();
    images = { agentImage: IMG };
    show("/clusters/cl-a/attachment?manage=on");
    const bare = (await screen.findByRole("heading", { name: "Turn management on" })).closest("dialog") as HTMLElement;
    await within(bare).findByText("This hub was started without --agent-manage-image: write the image.");
    expect(within(bare).getByText(/--agent-manage-image IMAGE@sha256:DIGEST --agent-image /)).toBeTruthy();
  });

  it("while the agent is awaited closes only by its ✕; once done, Esc and a click outside close it", async () => {
    hub();
    show("/clusters/cl-a/attachment?manage=on");
    const panel = (await screen.findByRole("heading", { name: "Turn management on" })).closest("dialog") as HTMLElement;
    // Only the ✕ (named Close): the foot has no Close button then.
    expect(within(panel).getAllByRole("button", { name: "Close" })).toHaveLength(1);
    fireEvent.keyDown(panel, { key: "Escape" });
    clickOutside(panel);
    expect(seen.where).toBe("/clusters/cl-a/attachment?manage=on");
    expect(within(panel).getByText("The agent is awaited: close with ✕.")).toBeTruthy();
    fireEvent.click(within(panel).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/attachment"));

    // Done: nothing is lost by closing.
    cluster = { ...base, apply: "onRequest", attachment: { ...base.attachment, mode: "manage" } };
    cleanup();
    show("/clusters/cl-a/attachment?manage=on");
    const again = (await screen.findByText("Management is on")).closest("dialog") as HTMLElement;
    fireEvent.keyDown(again, { key: "Escape" });
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/attachment"));
    cleanup();
    show("/clusters/cl-a/attachment?manage=on");
    const third = (await screen.findByText("Management is on")).closest("dialog") as HTMLElement;
    clickOutside(third);
    await waitFor(() => expect(seen.where).toBe("/clusters/cl-a/attachment"));
    expect(sent).toEqual([]);
  });

  it("says a write refused for a change meanwhile, and tries again only on the button", async () => {
    cluster = { ...base, apply: "onRequest", attachment: { ...base.attachment, mode: "manage" } };
    answer = () => json(412, { title: "Precondition Failed", status: 412 });
    hub();
    show("/clusters/cl-a/attachment?manage=off");
    const panel = (await screen.findByRole("heading", { name: "Turn management off" })).closest("dialog") as HTMLElement;
    fireEvent.click(await within(panel).findByRole("button", { name: "Stop applying" }));
    await within(panel).findByText(/Changed meanwhile: try again\./);
    expect(puts()).toHaveLength(1);
    fireEvent.click(within(panel).getByRole("button", { name: "Stop applying" }));
    await waitFor(() => expect(puts()).toHaveLength(2));
  });
});

describe("a paused cluster's switch", () => {
  it("opens the panel of on, whose one step left resumes applying", async () => {
    cluster = { ...base, apply: "report", attachment: { ...base.attachment, mode: "manage" } };
    hub();
    show("/clusters/cl-a/attachment");
    const sw = await screen.findByRole("switch", { name: /Management on · applying paused/ });
    expect(sw.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(sw);
    const panel = (await screen.findByRole("heading", { name: "Turn management on" })).closest("dialog") as HTMLElement;
    expect(seen.where).toBe("/clusters/cl-a/attachment?manage=on");
    // The command and the wait are done: the agent manages already.
    expect(within(panel).queryByText(/^minosctl manage on --/)).toBeNull();
    expect(stepMarks(panel)).toEqual(["tick", "tick", "3"]);
    expect(puts()).toEqual([]);
    fireEvent.click(await within(panel).findByRole("button", { name: "Apply on request" }));
    await waitFor(() => expect(puts()).toHaveLength(1));
    expect(puts()[0]?.body).toMatchObject({ apply: "onRequest" });
    await within(panel).findByText("Management is on");
    expect(stepMarks(panel)).toEqual(["tick", "tick", "tick"]);
    expect(screen.getByRole("switch").getAttribute("aria-checked")).toBe("true");
  });
});

describe("pausing applying on the Attachment tab", () => {
  it("pauses and resumes with the agent left in the manage mode", async () => {
    cluster = { ...base, apply: "onRequest", attachment: { ...base.attachment, mode: "manage" } };
    hub();
    show("/clusters/cl-a/attachment");
    await screen.findByText("Applying on request.");
    fireEvent.click(await screen.findByRole("button", { name: "Pause applying" }));
    await waitFor(() => expect(puts()).toHaveLength(1));
    expect(puts()[0]?.body).toMatchObject({ apply: "report" });
    expect(puts()[0]?.headers.get("If-Match")).toBe('"7"');
    await screen.findByText("Applying paused: the hub gives the agent no apply request.");
    expect(screen.getByRole("switch").getAttribute("data-state")).toBe("paused");
    fireEvent.click(screen.getByRole("button", { name: "Resume applying" }));
    await waitFor(() => expect(puts()).toHaveLength(2));
    expect(puts()[1]?.body).toMatchObject({ apply: "onRequest" });
  });

  it("is a line without a button for a viewer, and absent while the agent observes", async () => {
    me = viewer;
    cluster = { ...base, apply: "report", attachment: { ...base.attachment, mode: "manage" } };
    hub();
    show("/clusters/cl-a/attachment");
    await screen.findByText("Applying paused: the hub gives the agent no apply request.");
    expect(screen.queryByRole("button", { name: /applying/ })).toBeNull();
    cleanup();
    cluster = base;
    show("/clusters/cl-a/attachment");
    await screen.findByText("off · observe");
    expect(screen.queryByText(/Applying/)).toBeNull();
  });
});

describe("the Attachment tab of a cluster that was detached", () => {
  const detached = { ...base, apply: "onRequest", attachment: { ...base.attachment, state: "detached", mode: "manage" } };

  it("says the agent is gone and offers the way back, and nothing that speaks to an agent", async () => {
    cluster = detached;
    hub();
    show("/clusters/cl-a/attachment");
    await screen.findByText(/^Its agent said goodbye as its Deployment was deleted\./);
    expect((await screen.findByRole("link", { name: "Attach again…" })).getAttribute("href")).toBe("/clusters?wizard=connect&cluster=cl-a");
    expect(screen.getByRole("heading", { name: "What attach creates in the cluster" })).toBeTruthy();
    expect(screen.queryByText("What attach created in the cluster")).toBeNull();
    for (const gone of [/applying/i, /^Manage · /, /^Update$/, /^Talos access$/, /^only from the cluster$/]) {
      expect(screen.queryByText(gone), String(gone)).toBeNull();
    }
    expect(screen.getByRole("link", { name: /^Remove alpha…/ })).toBeTruthy();
  });

  it("offers a viewer no way to attach", async () => {
    me = viewer;
    cluster = detached;
    hub();
    show("/clusters/cl-a/attachment");
    await screen.findByText(/^Its agent said goodbye as its Deployment was deleted\./);
    expect(screen.queryByRole("link", { name: "Attach again…" })).toBeNull();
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
