// The add and remove wizards against a stand-in for the hub: the link's
// address is a secret kept nowhere but the panel, the one minosctl command
// follows the fields, the steps tick on what the hub says, and removal
// waits for the goodbye or a typed name.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { isHeld, releaseReads } from "../api/live";
import inventoryData from "../lib/attach-inventory.gen.json";
import AddPanel from "../screens/ClustersAdd";
import RemovePanel from "../screens/ClustersRemove";

const api = "/api/v1alpha1";

type WizardOpen = { kind: "add" } | { kind: "connect" | "remove"; id: string };

/** The panel the Clusters screen shows for an address. */
function Wizard({ open, onClose, onRemoved }: { open: WizardOpen; onClose(): void; onRemoved(name: string): void }) {
  return open.kind === "remove" ? <RemovePanel id={open.id} onClose={onClose} onRemoved={onRemoved} /> : <AddPanel id={open.kind === "connect" ? open.id : undefined} onClose={onClose} />;
}
const VALUE = "minosd_attach_0123456789SECRETVALUE";
const URL_ = ["https:", "", "hub.example:8443", "attach", VALUE].join("/");
const PIN = `sha256//${"q".repeat(43)}=`;
const ago = (m: number) => new Date(Date.now() - m * 60_000).toISOString();

const pending = { id: "cl-n", name: "edge", labels: {}, etag: "1", createdAt: ago(1), attachment: { state: "pending", mode: "observe" } };
const connected = {
  ...pending,
  id: "cl-a",
  name: "alpha",
  attachment: { state: "connected", mode: "observe", agentVersion: "v0.2.0", attachedAt: ago(60), lastSeenAt: ago(0) },
  observed: { observedAt: ago(0), talosVersions: ["v1.13.12"], kubernetesVersion: "v1.36.2", health: "healthy", machines: { total: 3, controlPlane: 3, worker: 0, ready: 3 } },
};
const patches = {
  lines: [
    { line: "1.13", attach: "machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: true\n", detach: "machine:\n  features:\n    kubernetesTalosAPIAccess:\n      $patch: delete\n" },
    { line: "1.14", attach: "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n", detach: "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n$patch: delete\n" },
  ],
};

interface Call {
  method: string;
  path: string;
  key: string | null;
  body: string;
}

interface Stand {
  cluster: Record<string, unknown> & { id: string };
  linkState?: "active" | "claimed" | "used" | "expired";
  /** What the link says of its run: the claim and the steps. */
  run?: Record<string, unknown>;
  /** The hub's version, as its read says it. */
  version?: string;
  /** Minutes since the link was used. */
  usedAgo?: number;
  links?: unknown[];
  tokens?: unknown[];
  trust?: { publiclyTrusted: boolean; pin?: string };
  /** The link on the agents' address the hub gives beside the public one. */
  viaAgents?: { secretUrl: string; caSha256: string; scriptSha256: string };
  /** Why the hub gives no link on its agents' address. */
  notOffered?: string;
  createLink?: number;
  /** The status the hub answers a delete with; 204 when not given. */
  deleteStatus?: number;
}

function json(status: number, body: unknown): Response {
  return new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function hub(stand: Stand) {
  const calls: Call[] = [];
  let made = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const path = new URL(String(url), location.origin).pathname;
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" ? init.body : "";
      calls.push({ method, path, key: new Headers(init?.headers).get("Idempotency-Key"), body });
      const cid = stand.cluster.id;
      if (method === "POST" && path === `${api}/clusters`) return json(201, stand.cluster);
      if (method === "POST" && path === `${api}/clusters/${cid}/attach-links`) {
        if (stand.createLink) return json(stand.createLink, { status: stand.createLink, detail: "refused" });
        made++;
        const secs = (JSON.parse(body) as { expiresInSeconds: number }).expiresInSeconds;
        return json(201, {
          id: `al-${made}`,
          clusterId: cid,
          createdAt: ago(0),
          expiresAt: new Date(Date.now() + secs * 1000).toISOString(),
          state: "active",
          secretUrl: URL_,
          fetchTrust: stand.trust ?? { publiclyTrusted: false, pin: PIN },
          agentImage: "ghcr.io/minosfleet/minosd-agent:v0.2.0@sha256:" + "0".repeat(64),
          talosPatches: patches.lines.map((l) => ({ line: l.line, patch: l.attach })),
          clusterState: "pending",
          talosVersions: [],
          ...(stand.viaAgents ? { viaAgents: stand.viaAgents } : {}),
          ...(stand.notOffered ? { viaAgentsNotOffered: stand.notOffered } : {}),
        });
      }
      if (method === "DELETE") return stand.deleteStatus ? json(stand.deleteStatus, { status: stand.deleteStatus, detail: "refused" }) : json(204, null);
      if (path === `${api}/clusters/${cid}`) return json(200, stand.cluster);
      const m = new RegExp(`^${api}/clusters/${cid}/attach-links/(al-\\d+)$`).exec(path);
      if (m) return json(200, { id: m[1], clusterId: cid, createdAt: ago(0), expiresAt: new Date(Date.now() + 3_600_000).toISOString(), state: stand.linkState ?? "active", ...(stand.linkState === "used" ? { usedAt: ago(stand.usedAgo ?? 0) } : {}), ...stand.run });
      if (path === `${api}/hub`) return json(200, { version: stand.version ?? "v0.2.0-alpha.16", apiVersion: "v1alpha1" });
      if (path === `${api}/clusters/${cid}/attach-links`) return json(200, { items: stand.links ?? [] });
      if (path === `${api}/clusters/${cid}/join-tokens`) return json(200, { items: stand.tokens ?? [] });
      if (path === `${api}/clusters/${cid}/machines`) return json(200, { items: [{ id: "mc-1", clusterId: cid, hostname: "cp-1", addresses: ["10.0.0.7"], role: "controlplane", stage: "running", ready: true, lastSeenAt: ago(0), versions: { talos: "v1.13.12", extensions: [] } }] });
      if (path === `${api}/talos-access-patches`) return json(200, patches);
      if (path.endsWith("attach-inventory.gen.json")) return json(200, inventoryData);
      return json(200, { items: [] });
    }),
  );
  return calls;
}

let client: QueryClient;

/** The text of a command block, found by its label. */
function cmdText(label: string): string {
  return screen.getByRole("group", { name: label }).querySelector("pre")?.textContent ?? "";
}

/** The wizard with an owner that closes it, as the Clusters screen does. */
function Owner({ open, onRemoved }: { open: WizardOpen; onRemoved?(name: string): void }) {
  const [shown, setShown] = useState(true);
  return shown ? <Wizard open={open} onClose={() => setShown(false)} onRemoved={(n) => { onRemoved?.(n); setShown(false); }} /> : <p>closed</p>;
}

function show(open: WizardOpen, onRemoved?: (name: string) => void) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Owner open={open} onRemoved={onRemoved} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function add() {
  fireEvent.change(await screen.findByLabelText("Name"), { target: { value: "edge" } });
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  await screen.findByText("Link unused");
  // "Link unused" shows from the create's answer, before the first read of the
  // link has answered. A test that then changes the stand and invalidates
  // would get that first read's older answer: the query library does not
  // cancel a read that has no data yet, it waits for it. Wait for every read
  // to answer before the test changes the stand.
  await waitFor(() => expect(client.isFetching()).toBe(0));
}

/** Whether a value holds the text anywhere inside it. */
function holds(v: unknown, text: string, seen = new Set<unknown>()): boolean {
  if (typeof v === "string") return v.includes(text);
  if (!v || typeof v !== "object" || seen.has(v) || v instanceof Node) return false;
  seen.add(v);
  return Object.values(v as Record<string, unknown>).some((x) => holds(x, text, seen));
}

function keptOutsideThePage(secret: string): string[] {
  const where: string[] = [];
  if (client.getQueryCache().getAll().some((q) => holds([q.state, q.queryKey], secret))) where.push("query cache");
  if (client.getMutationCache().getAll().some((m) => holds(m.state, secret))) where.push("mutation cache");
  if (holds(history.state, secret) || location.href.includes(secret)) where.push("history or address");
  for (const s of [localStorage, sessionStorage]) {
    for (let i = 0; i < s.length; i++) if ((s.getItem(s.key(i) ?? "") ?? "").includes(secret)) where.push("storage");
  }
  return where;
}

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("the add wizard", () => {
  it("starts in the name under the Talos version, makes the link on entering the command, and puts the focus on the first field", async () => {
    const calls = hub({ cluster: pending });
    show({ kind: "add" });
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Name")));
    // The Talos version is the first thing in the panel, on a row of its own.
    const version = await screen.findByRole("radiogroup", { name: "Talos version of the cluster" });
    expect(version.compareDocumentPosition(screen.getByLabelText("Name")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect((within(version).getByRole("radio", { name: "1.14" }) as HTMLInputElement).checked).toBe(true);
    // "How it works" says exactly what leaves the cluster.
    expect(document.body.textContent).toContain("Only versions, health, addresses and names leave the cluster in clear; other values leave as keyed digests. No secrets, no application data.");
    await add();
    expect(calls.filter((c) => c.method === "POST").map((c) => c.path)).toEqual([`${api}/clusters`, `${api}/clusters/cl-n/attach-links`]);
    expect(JSON.parse(calls.filter((c) => c.method === "POST").at(-1)?.body ?? "{}")).toEqual({ expiresInSeconds: 3600 });
    await waitFor(() => expect(document.activeElement).toBe(within(screen.getByRole("group", { name: "the line" })).getByRole("button")));
    // Once the record is made the version is part of the step's summary, no longer a choice.
    expect(screen.queryByRole("radiogroup", { name: "Talos version of the cluster" })).toBeNull();
    expect(screen.getByText("Talos 1.14").closest(".asum")?.textContent).toContain("edge");
  });

  it("reads nothing of the inventory: minosctl prints what it installs before it asks", async () => {
    const calls = hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    expect(calls.some((c) => c.path.endsWith("attach-inventory.gen.json"))).toBe(false);
    expect(screen.queryByText("What will be installed")).toBeNull();
  });

  it("keeps the link's address in the panel only, outside every live region and every storage, and drops it when closed", async () => {
    const calls = hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    fireEvent.change(screen.getByLabelText("Kubeconfig"), { target: { value: "~/edge/kubeconfig" } });
    const cmd = screen.getByRole("group", { name: "the link" });
    expect(cmd.textContent).toContain(VALUE);
    expect(cmd.closest("[aria-live], [role=status], [role=alert]")).toBeNull();
    expect(keptOutsideThePage(VALUE)).toEqual([]);
    expect(calls.find((c) => c.path.endsWith("/attach-links") && c.method === "POST")?.key).toMatch(/^[0-9a-f-]{36}$/);
    // The footer's Close; the panel's own close button is the first.
    fireEvent.click(screen.getAllByRole("button", { name: "Close" }).at(-1) as HTMLElement);
    await screen.findByText("closed");
    expect(document.body.innerHTML).not.toContain(VALUE);
    expect(keptOutsideThePage(VALUE)).toEqual([]);
  });

  it("drops the address when the page is left", async () => {
    hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    act(() => void window.dispatchEvent(new Event("pagehide")));
    await screen.findByText("closed");
    expect(document.body.innerHTML).not.toContain(VALUE);
  });

  it("gives one minosctl command that asks for the link, with the pin, the cluster id and the four fields, placeholders first", async () => {
    hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    expect(cmdText("the command")).toBe(
      [
        "minosctl attach --link - \\",
        `  --pin '${PIN}' --cluster-id cl-n \\`,
        "  --kubeconfig KUBECONFIG_FILE --kube-context KUBE_CONTEXT \\",
        "  --talosconfig TALOSCONFIG_FILE --talos-context TALOS_CONTEXT",
      ].join("\n"),
    );
    // The link is copied on its own, for minosctl's question: never on the command line.
    expect(cmdText("the link")).toBe(URL_);
    fireEvent.change(screen.getByLabelText("Kubeconfig"), { target: { value: "~/my files/kc" } });
    fireEvent.change(screen.getByLabelText("Kube context"), { target: { value: "ops@edge" } });
    fireEvent.change(screen.getByLabelText("Talosconfig"), { target: { value: "/etc/talos/config" } });
    fireEvent.change(screen.getByLabelText("Talos context"), { target: { value: "edge; reboot" } });
    const text = cmdText("the command");
    expect(text).toContain("--kubeconfig ~/'my files/kc' --kube-context ops@edge \\");
    expect(text).toContain("--talosconfig /etc/talos/config --talos-context 'edge; reboot'");
    // No talosctl and no kubectl in sight: they are one fold away, in the documentation. The line, the command and the link.
    expect(document.querySelectorAll("pre[data-cmd]")).toHaveLength(3);
    expect((screen.getByText("minosctl with flags, for scripts").closest("details") as HTMLDetailsElement).open).toBe(false);
    expect(document.body.textContent).not.toMatch(/talosctl -n|kubectl apply/);
    const byHand = screen.getByText("Without minosctl").closest("details") as HTMLDetailsElement;
    expect(byHand.open).toBe(false);
    expect(byHand.textContent).toContain("docs/attach.md, “From the console: a one-time link”");
    expect(byHand.textContent).toContain("“The inventory, Talos 1.14”");
  });

  it("gives one line with the link inside: the release's script for a released hub, the hub's own with a warning otherwise", async () => {
    hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    await waitFor(() =>
      expect(cmdText("the line")).toBe([`sh -c "$(curl -fsSL https://github.com/minosfleet/minosd/releases/download/v0.2.0-alpha.16/attach.sh)" \\`, `  attach '${URL_}' --pin '${PIN}'`].join("\n")),
    );
    expect(screen.getByText(/On a machine with the cluster's admin kubeconfig and talosconfig/)).toBeTruthy();
    expect(document.body.textContent).toContain("docs/attach.md, “The attach line”");
    expect(document.body.textContent).not.toContain("compares minosctl with the hub only");
  });

  it("asks which address the machine reaches where the hub serves the attach on its agents' address, and gives that line", async () => {
    const agentsUrl = ["https:", "", "link.example:8443", "attach", "minosd_attach_x"].join("/");
    const sum = "ab".repeat(32);
    hub({ cluster: pending, version: "v0.2.0-alpha.19", viaAgents: { secretUrl: agentsUrl, caSha256: sum, scriptSha256: "cd".repeat(32) } });
    show({ kind: "add" });
    await add();
    await waitFor(() => expect(cmdText("the line")).toContain(`attach '${URL_}' --pin '${PIN}'`));
    const pick = screen.getByRole("radiogroup", { name: "Reachable from there" });
    fireEvent.click(within(pick).getByLabelText(/only the agents' address, link\.example:8443/));
    await waitFor(() => expect(cmdText("the line")).toBe([`sh -c "$(curl -fsSL https://github.com/minosfleet/minosd/releases/download/v0.2.0-alpha.19/attach.sh)" \\`, `  attach '${agentsUrl}' --ca-sha256 ${sum}`].join("\n")));
    expect(screen.queryByText("minosctl with flags, for scripts")).toBeNull();
    expect(screen.getByText("No internet from there")).toBeTruthy();
    fireEvent.click(within(pick).getByLabelText(/the console/));
    await waitFor(() => expect(cmdText("the line")).toContain("--pin"));
  });

  it("asks nothing where the hub gives no link on its agents' address", async () => {
    hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    await waitFor(() => expect(cmdText("the line")).toContain("--pin"));
    expect(screen.queryByRole("radiogroup", { name: "Reachable from there" })).toBeNull();
  });

  it("gives no line where the hub serves no minosctl, and says how to give it one", async () => {
    hub({ cluster: pending, version: "v0.2.0-alpha.19", notOffered: "noMinosctl" });
    show({ kind: "add" });
    await add();
    await waitFor(() => expect(cmdText("the command")).toContain("minosctl attach --link -"));
    expect(screen.queryByRole("group", { name: "the line" })).toBeNull();
    expect(screen.queryByText("minosctl with flags, for scripts")).toBeNull();
    expect(document.body.textContent).toContain("This hub serves no minosctl, so there is no one-line attach.");
    expect(document.body.textContent).toContain("docs/install.md, “One machine”");
    expect(screen.queryByRole("radiogroup", { name: "Reachable from there" })).toBeNull();
  });

  it("says why the agents' address serves no attach where the hub's API runs apart from its link", async () => {
    hub({ cluster: pending, notOffered: "otherProcess" });
    show({ kind: "add" });
    await add();
    await waitFor(() => expect(cmdText("the line")).toContain("--pin"));
    expect(screen.queryByRole("radiogroup", { name: "Reachable from there" })).toBeNull();
    expect(document.body.textContent).toContain("Here the hub's API and agent link run apart, so that address serves no attach: use a join token");
  });

  it("says nothing it does not know of a reason the hub gives", async () => {
    hub({ cluster: pending, notOffered: "somethingNew" });
    show({ kind: "add" });
    await add();
    await waitFor(() => expect(cmdText("the line")).toContain("--pin"));
    expect(document.body.textContent).not.toContain("run apart");
    expect(document.body.textContent).not.toContain("serves no minosctl");
  });

  it("gives a hub that runs no release its own script, pinned, and says so", async () => {
    hub({ cluster: pending, version: "v0.2.0-alpha.15-12-gabcdef0" });
    show({ kind: "add" });
    await add();
    await waitFor(() => expect(cmdText("the line")).toContain(`curl -fsSL --pinnedpubkey '${PIN}' -k ${new URL(URL_).origin}/attach.sh`));
    expect(document.body.textContent).toContain("its own script compares minosctl with the hub only");
  });

  it("fetches with no pin where the hub's certificate is publicly trusted", async () => {
    hub({ cluster: pending, trust: { publiclyTrusted: true } });
    show({ kind: "add" });
    await add();
    expect(cmdText("the command")).toContain("minosctl attach --link - \\\n  --cluster-id cl-n \\");
    expect(cmdText("the command")).not.toContain("--pin");
    await waitFor(() => expect(cmdText("the line")).toContain(`attach '${URL_}'`));
    expect(cmdText("the line")).not.toContain("pin");
  });

  it("remembers the four fields per cluster, the kube context under the key the cluster's other commands share", async () => {
    hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    fireEvent.change(screen.getByLabelText("Kubeconfig"), { target: { value: "~/edge/kc" } });
    fireEvent.change(screen.getByLabelText("Kube context"), { target: { value: "ops@edge" } });
    fireEvent.change(screen.getByLabelText("Talosconfig"), { target: { value: "~/edge/tc" } });
    fireEvent.change(screen.getByLabelText("Talos context"), { target: { value: "edge-ops" } });
    expect(localStorage.getItem("minosd.kubeContext.cl-n")).toBe("ops@edge");
    expect(localStorage.getItem("minosd.kubeconfig.cl-n")).toBe("~/edge/kc");
    expect(localStorage.getItem("minosd.talosconfig.cl-n")).toBe("~/edge/tc");
    expect(localStorage.getItem("minosd.talosContext.cl-n")).toBe("edge-ops");
    cleanup();
    // Opened again for the same cluster: the fields come back as typed.
    hub({ cluster: pending });
    show({ kind: "connect", id: "cl-n" });
    await screen.findByText("Link unused");
    expect((screen.getByLabelText("Kubeconfig") as HTMLInputElement).value).toBe("~/edge/kc");
    expect(cmdText("the command")).toContain("--kubeconfig ~/edge/kc --kube-context ops@edge \\");
    expect(cmdText("the command")).toContain("--talosconfig ~/edge/tc --talos-context edge-ops");
  });

  it("keeps the Talos version picked before the record is made, and points the by-hand fold at that line's inventory", async () => {
    const calls = hub({ cluster: pending });
    show({ kind: "add" });
    fireEvent.click(await screen.findByRole("radio", { name: "1.13" }));
    await add();
    expect(calls.filter((c) => c.method === "POST" && c.path.endsWith("/attach-links"))).toHaveLength(1);
    expect(screen.getByText("Talos 1.13")).toBeTruthy();
    expect(screen.queryByRole("radio", { name: "1.14" })).toBeNull();
    const byHand = screen.getByText("Without minosctl").closest("details") as HTMLDetailsElement;
    // One whole sentence per place in the documentation.
    expect([...byHand.querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "talosctl and kubectl by hand: docs/attach.md, “From the console: a one-time link”",
      "What it creates: docs/attach.md, “The inventory, Talos 1.13”",
    ]);
  });

  it("makes a new link for a new expiry, set next to the command", async () => {
    const calls = hub({ cluster: pending });
    show({ kind: "add" });
    await add();
    const exp = screen.getByRole("radiogroup", { name: "Link expires in" });
    expect(screen.getByRole("group", { name: "the command" }).compareDocumentPosition(exp) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    fireEvent.click(within(exp).getByRole("radio", { name: "15 min" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "POST" && c.path.endsWith("/attach-links"))).toHaveLength(2));
    expect(JSON.parse(calls.filter((c) => c.method === "POST").at(-1)?.body ?? "{}")).toEqual({ expiresInSeconds: 900 });
    await waitFor(() => expect(screen.getByText(/^00:1[45]:/)).toBeTruthy());
  });

  it("ticks each step only on what the hub says: the run's claim and reports, the agent joined, the mode", async () => {
    const stand: Stand = { cluster: pending };
    hub(stand);
    show({ kind: "add" });
    await add();
    const ticked = () =>
      [...document.querySelectorAll("ol.vst > li")].map((li) => `${li.querySelector(".sh")?.textContent?.replace(/^[\d✓]/, "").replace(", done", "")}:${li.classList.contains("done") ? "done" : li.getAttribute("aria-current") ? "now" : "later"}`);
    expect(ticked()).toEqual(["Link claimed by a run:now", "Cluster checked:later", "Your yes in the terminal:later", "Talos access switched on:later", "Agent connected:later", "Mode, as chosen there:later"]);
    // The run claimed the link and checked the cluster; it waits for the yes.
    stand.linkState = "claimed";
    stand.run = {
      claimedAt: ago(0),
      claimedBy: { host: "bastion-1", sourceAddress: "192.0.2.7" },
      progress: [
        { step: "clusterChecked", at: ago(0), machines: 4, talosVersion: "v1.14.7" },
        { step: "awaitingYes", at: ago(0) },
      ],
    };
    await act(() => client.invalidateQueries());
    await screen.findByText("Link claimed");
    expect(ticked()).toEqual(["Link claimed by a run on bastion-1:done", "Cluster checked: 4 machines, Talos 1.14.7:done", "Waiting for your yes in the terminal:now", "Talos access switched on:later", "Agent connected:later", "Mode, as chosen there:later"]);
    expect(stepMarks(document)).toEqual(["tick", "tick", "3", "4", "5", "6"]);
    expect(document.body.textContent).toContain("a copy of the line is worthless now");
    // The yes, the fetch, Talos access on, the manifest applied.
    stand.linkState = "used";
    stand.run = { ...stand.run, progress: [...(stand.run.progress as unknown[]), { step: "talosAccessOn", at: ago(0) }, { step: "manifestApplied", at: ago(0) }] };
    await act(() => client.invalidateQueries());
    await waitFor(() => expect(ticked()).toEqual(["Link claimed by a run on bastion-1:done", "Cluster checked: 4 machines, Talos 1.14.7:done", "Your yes in the terminal:done", "Talos access switched on:done", "Agent connected:now", "Mode, as chosen there:later"]));
    // The agent reports; the run sets the mode.
    stand.cluster = { ...connected, id: "cl-n", name: "edge" };
    stand.run = { ...stand.run, progress: [...(stand.run.progress as unknown[]), { step: "modeSet", at: ago(0), mode: "observe" }] };
    await act(() => client.invalidateQueries());
    await screen.findByText("Connected ✓");
    expect(ticked()).toEqual(["Link claimed by a run on bastion-1:done", "Cluster checked: 4 machines, Talos 1.14.7:done", "Your yes in the terminal:done", "Talos access switched on:done", "Agent connected:done", "Mode: observe:done"]);
    expect(stepMarks(document)).toEqual(["tick", "tick", "tick", "tick", "tick", "tick"]);
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Open edge"));
  });

  it("says when the run stopped before it changed the cluster, and offers a new link", async () => {
    const stand: Stand = { cluster: pending };
    const calls = hub(stand);
    show({ kind: "add" });
    await add();
    stand.linkState = "claimed";
    stand.run = { claimedAt: ago(0), claimedBy: { host: "laptop", sourceAddress: "192.0.2.7" }, progress: [{ step: "clusterChecked", at: ago(0) }, { step: "stopped", at: ago(0) }] };
    await act(() => client.invalidateQueries());
    const alert = await screen.findByText("The run stopped");
    fireEvent.click(within(alert.closest("[role=alert]") as HTMLElement).getByRole("button", { name: "New link" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "POST" && c.path.endsWith("/attach-links"))).toHaveLength(2));
  });

  it("does not tick Talos for a report that carries no Talos version, when the run said nothing of it", async () => {
    const stand: Stand = { cluster: { ...connected, id: "cl-n", name: "edge", observed: { ...connected.observed, talosVersions: [] } }, linkState: "used" };
    hub(stand);
    show({ kind: "add" });
    fireEvent.change(await screen.findByLabelText("Name"), { target: { value: "edge" } });
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    await screen.findByText("Connected ✓");
    const talos = [...document.querySelectorAll("ol.vst > li")].find((li) => li.textContent?.includes("Talos access switched on")) as HTMLElement;
    expect(talos.classList.contains("done")).toBe(false);
  });

  it("names the registry of the agent's image when no agent came after the fetch, and the checks name the cluster's context", async () => {
    const stand: Stand = { cluster: pending };
    hub(stand);
    show({ kind: "add" });
    await add();
    fireEvent.change(screen.getByLabelText("Kubeconfig"), { target: { value: "~/edge/kc" } });
    stand.linkState = "used";
    stand.usedAgo = 3;
    await act(() => client.invalidateQueries());
    const row = (await screen.findByText("ImagePullBackOff")).closest("li") as HTMLElement;
    expect(row.querySelector("code.data")?.textContent).toBe("ghcr.io/minosfleet");
    expect(row.textContent).toContain("kubectl --kubeconfig ~/edge/kc --context KUBE_CONTEXT -n minosd-system get pods");
  });

  it("says why there is no link for a cluster whose agent is bound", async () => {
    hub({ cluster: { ...connected, attachment: { ...connected.attachment, state: "detached" } }, createLink: 409 });
    show({ kind: "connect", id: "cl-a" });
    expect((await screen.findByRole("alert")).textContent).toContain("Its agent is bound to the hub: detach it first.");
  });

  it("makes a link for a detached cluster, whose agent said goodbye", async () => {
    const calls = hub({ cluster: { ...connected, attachment: { ...connected.attachment, state: "detached" } } });
    show({ kind: "connect", id: "cl-a" });
    await screen.findByText("Link unused");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
  });

  it("does not take the link of the attachment that ended for one of this attach", async () => {
    const link = (min: number) => [{ id: "al-0", clusterId: "cl-a", createdAt: ago(min + 1), expiresAt: ago(min - 59), state: "used" as const, usedAt: ago(min) }];
    const detached = { ...connected, attachment: { ...connected.attachment, state: "detached" as const, lastSeenAt: ago(10) } };
    const calls = hub({ cluster: detached, links: link(50) });
    const { unmount } = show({ kind: "connect", id: "cl-a" });
    await screen.findByText("Link unused");
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
    unmount();
    // Fetched since the goodbye: it is of this attach, and is shown as spent.
    hub({ cluster: detached, links: link(4) });
    show({ kind: "connect", id: "cl-a" });
    await screen.findByText("This link is spent.");
  });

  it("shows a link fetched before as spent when opened again, and makes a new one on request", async () => {
    const calls = hub({ cluster: pending, links: [{ id: "al-0", clusterId: "cl-n", createdAt: ago(5), expiresAt: ago(-55), state: "used", usedAt: ago(4) }] });
    show({ kind: "connect", id: "cl-n" });
    const spentNote = await screen.findByText("This link is spent.");
    expect(spentNote.closest("[role=status]")).toBeTruthy();
    expect(calls.filter((c) => c.method === "POST")).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "New link" }));
    await screen.findByText("Link unused");
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
  });
});

describe("the add wizard's panel", () => {
  it("does not close on Esc while it holds a link nothing has fetched, and does once the link is used", async () => {
    const stand: Stand = { cluster: pending };
    hub(stand);
    show({ kind: "add" });
    await add();
    const dialog = screen.getByRole("dialog");
    // The panel learns it holds the link in the render after the link arrives.
    await waitFor(() => expect(dialog.getAttribute("closedby")).toBe("none"));
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByText("closed")).toBeNull();
    stand.linkState = "used";
    await act(() => client.invalidateQueries());
    await screen.findByText("Waiting for the agent…");
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    await screen.findByText("closed");
  });

  it("says a cluster whose agent is bound gets no link, and asks the hub for none", async () => {
    const calls = hub({ cluster: connected });
    show({ kind: "connect", id: "cl-a" });
    expect((await screen.findByRole("alert")).textContent).toContain("Its agent is bound to the hub: detach it first.");
    expect(screen.queryByRole("button", { name: "New link" })).toBeNull();
    expect(calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it("reads the fetch's join token again while it waits for the agent", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const calls = hub({ cluster: pending, linkState: "used" });
      show({ kind: "add" });
      fireEvent.change(await screen.findByLabelText("Name"), { target: { value: "edge" } });
      fireEvent.click(screen.getByRole("button", { name: "Next" }));
      await screen.findByText("Waiting for the agent…");
      const reads = () => calls.filter((c) => c.method === "GET" && c.path.endsWith("/join-tokens")).length;
      const before = reads();
      expect(before).toBeGreaterThan(0);
      await act(() => vi.advanceTimersByTimeAsync(31_000));
      expect(reads()).toBeGreaterThanOrEqual(before + 2);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("the remove wizard", () => {
  it("gives one minosctl detach command, the by-hand way folded into the documentation, and says the namespace goes only when nothing of yours is in it", async () => {
    hub({ cluster: connected });
    show({ kind: "remove", id: "cl-a" });
    await screen.findByText("Waiting for the goodbye…");
    await waitFor(() => expect(document.activeElement?.getAttribute("aria-label")).toBe("Copy the command"));
    expect(cmdText("the command")).toBe(
      ["minosctl detach --cluster-id cl-a \\", "  --kubeconfig KUBECONFIG_FILE --kube-context KUBE_CONTEXT \\", "  --talosconfig TALOSCONFIG_FILE --talos-context TALOS_CONTEXT"].join("\n"),
    );
    expect(document.querySelectorAll("pre[data-cmd]")).toHaveLength(1);
    const byHand = screen.getByText("Without minosctl").closest("details") as HTMLDetailsElement;
    expect(byHand.open).toBe(false);
    expect(byHand.textContent).toContain("docs/attach.md, “Detach by hand”");
    const text = document.body.textContent ?? "";
    expect(text).toContain("The namespace goes last, if nothing of yours is in it.");
    expect(text).not.toContain("goes whole");
    expect(text).toContain("attached by hand: drop --cluster-id, apply its patch.");
    expect(text).not.toMatch(/talosctl -n|kubectl --context/);
    expect(screen.queryByRole("radio")).toBeNull();
  });

  it("quotes the fields typed and keeps them for the cluster, as the add wizard does", async () => {
    hub({ cluster: connected });
    show({ kind: "remove", id: "cl-a" });
    await screen.findByText("Waiting for the goodbye…");
    fireEvent.change(screen.getByLabelText("Kube context"), { target: { value: "admin@my alpha" } });
    fireEvent.change(screen.getByLabelText("Talosconfig"), { target: { value: "~/alpha/talosconfig" } });
    expect(cmdText("the command")).toContain("--kube-context 'admin@my alpha' \\");
    expect(cmdText("the command")).toContain("--talosconfig ~/alpha/talosconfig --talos-context TALOS_CONTEXT");
    expect(localStorage.getItem("minosd.kubeContext.cl-a")).toBe("admin@my alpha");
    expect(localStorage.getItem("minosd.talosconfig.cl-a")).toBe("~/alpha/talosconfig");
  });

  it("gives the fields an example, and keeps the state line pinned at the panel's foot", async () => {
    hub({ cluster: { ...connected, attachment: { ...connected.attachment, state: "detached" } } });
    show({ kind: "remove", id: "cl-a" });
    const ok = await screen.findByText("The agent disconnected ✓");
    expect((screen.getByLabelText("Kube context") as HTMLInputElement).placeholder).toBe("admin@my-cluster");
    expect((screen.getByLabelText("Talos context") as HTMLInputElement).placeholder).toBe("my-cluster");
    expect(ok.closest(".live-s")?.classList.contains("pin")).toBe(true);
  });

  // The review: "Detached ✓" in green while the command still failed and
  // left the namespace with an object of the owner's in it.
  it("says the agent's goodbye apart from the clean-up, which it never shows as done", async () => {
    hub({ cluster: { ...connected, attachment: { ...connected.attachment, state: "detached" } } });
    show({ kind: "remove", id: "cl-a" });
    await screen.findByText("The agent disconnected ✓");
    expect(screen.queryByText(/Detached ✓/)).toBeNull();
    const cleanUp = screen.getByText("Clean-up:").closest(".live-s");
    expect(cleanUp?.classList.contains("ok")).toBe(false);
    expect(cleanUp?.textContent).toContain("see the command's output");
  });

  it("says one control plane in the singular", async () => {
    const one = { ...connected, observed: { ...connected.observed, machines: { total: 2, controlPlane: 1, worker: 1, ready: 2 } } };
    hub({ cluster: { ...one, attachment: { ...one.attachment, state: "detached" } } });
    show({ kind: "remove", id: "cl-a" });
    await screen.findByText("The agent disconnected ✓");
    expect(document.body.textContent).toContain("1 control plane");
    expect(document.body.textContent).not.toContain("1 control planes");
  });

  it("says when the inventory could not be read", async () => {
    hub({ cluster: connected });
    vi.stubGlobal(
      "fetch",
      ((orig: typeof fetch) => async (url: string | URL | Request, init?: RequestInit) =>
        String(url).endsWith("attach-inventory.gen.json") ? new Response("no", { status: 500 }) : orig(url, init))(globalThis.fetch),
    );
    show({ kind: "remove", id: "cl-a" });
    await screen.findByText("The list of what attach made could not be read: see docs/attach.md.");
  });

  it("offers removal from the hub after the goodbye, without moving the focus, and deletes the cluster", async () => {
    const stand: Stand = { cluster: connected };
    const calls = hub(stand);
    const removed: string[] = [];
    show({ kind: "remove", id: "cl-a" }, (n) => removed.push(n));
    await screen.findByText("Waiting for the goodbye…");
    const button = screen.getByRole("button", { name: "Remove from the hub" });
    expect((button as HTMLButtonElement).disabled).toBe(true);
    await waitFor(() => expect(document.activeElement?.getAttribute("aria-label")).toBe("Copy the command"));
    stand.cluster = { ...connected, attachment: { ...connected.attachment, state: "detached" } };
    await act(() => client.invalidateQueries());
    await screen.findByText("The agent disconnected ✓");
    expect((button as HTMLButtonElement).disabled).toBe(false);
    expect(document.activeElement).not.toBe(button);
    fireEvent.click(button);
    await waitFor(() => expect(removed).toEqual(["alpha"]));
    expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual([`${api}/clusters/cl-a`]);
  });

  it("asks for the name of a cluster whose agent is silent, and keeps its command", async () => {
    hub({ cluster: { ...connected, attachment: { ...connected.attachment, state: "disconnected", lastSeenAt: ago(3) } } });
    show({ kind: "remove", id: "cl-a" });
    await screen.findByText("No goodbye;");
    const button = screen.getByRole("button", { name: "Remove from the hub" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(cmdText("the command")).toMatch(/^minosctl detach --cluster-id cl-a /);
    fireEvent.change(screen.getByLabelText(/to remove it without a goodbye/), { target: { value: "alpha" } });
    expect(button.disabled).toBe(false);
  });

  it("removes a cluster that is gone only with its name typed", async () => {
    const calls = hub({ cluster: connected });
    show({ kind: "remove", id: "cl-a" });
    fireEvent.click(await screen.findByRole("button", { name: "The cluster is gone?" }));
    const panel = screen.getByRole("dialog");
    const remove = within(panel).getByRole("button", { name: "Remove from the hub" });
    const field = within(panel).getByLabelText(/to confirm/);
    await waitFor(() => expect(document.activeElement).toBe(field));
    expect((remove as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(field, { target: { value: "alph" } });
    expect((remove as HTMLButtonElement).disabled).toBe(true);
    fireEvent.submit(field.closest("form") as HTMLFormElement);
    expect(calls.filter((c) => c.method === "DELETE")).toEqual([]);
    fireEvent.change(field, { target: { value: "alpha" } });
    fireEvent.click(remove);
    await waitFor(() => expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual([`${api}/clusters/cl-a`]));
    // From the delete on, live updates do not read the cluster again (a 404).
    expect(isHeld([`${api}/clusters/cl-a`])).toBe(true);
    releaseReads(`${api}/clusters/cl-a`);
  });

  it("reads the cluster again on live updates once the hub refused its delete", async () => {
    const calls = hub({ cluster: connected, deleteStatus: 409 });
    show({ kind: "remove", id: "cl-a" });
    fireEvent.click(await screen.findByRole("button", { name: "The cluster is gone?" }));
    const panel = screen.getByRole("dialog");
    fireEvent.change(within(panel).getByLabelText(/to confirm/), { target: { value: "alpha" } });
    fireEvent.click(within(panel).getByRole("button", { name: "Remove from the hub" }));
    await within(panel).findByText(/^Not removed:/);
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
    expect(isHeld([`${api}/clusters/cl-a`])).toBe(false);
  });

  it("gives a cluster no agent joined the typed name, and the undo by hand one fold away in the documentation", async () => {
    hub({ cluster: pending });
    show({ kind: "remove", id: "cl-n" });
    await screen.findByText(/No agent has joined it/);
    expect(screen.queryByRole("group", { name: "the command" })).toBeNull();
    const undo = screen.getByText("Ran the command of Add? Undo it:").closest("details") as HTMLDetailsElement;
    expect(undo.open).toBe(false);
    expect(undo.textContent).toContain("docs/attach.md, “Detach by hand”");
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
