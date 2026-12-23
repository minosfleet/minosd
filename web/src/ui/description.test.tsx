// The description card's delete: an operator deletes the version shown,
// with that version's etag; a version saved since is said, and nothing is
// offered to a viewer or while a writer outside leads.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Cluster, ClusterDescription, ClusterIntent, Machine } from "../api/gen/minosd.schemas";
import { upgradeWaiting } from "../lib/described";
import DescriptionCard from "../screens/IntentDescription";
import { DownloadFiles } from "./description";

const api = "/api/v1alpha1";
const now = "2026-12-18T10:00:00Z";
const c = { id: "cl-a", name: "alpha", labels: {}, etag: "7", createdAt: now, attachment: { state: "connected", mode: "manage" } } as unknown as Cluster;
const d = {
  id: "cd-1",
  clusterId: "cl-a",
  name: "alpha",
  file: "cluster.yaml",
  files: [],
  versions: { talos: "v1.14.7", kubernetes: "v1.37.2", contract: "v1.14" },
  machines: [],
  layers: [],
  version: 3,
  savedBy: { kind: "user", id: "us-1", name: "Ann" },
  savedAt: now,
  createdAt: now,
  etag: "e3",
} as unknown as ClusterDescription;

interface Sent {
  method: string;
  path: string;
  ifMatch: string | null;
}

function hub(p: { lead: object; deleteStatus?: number }) {
  const sent: Sent[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const method = init?.method ?? "GET";
      if (method !== "GET") {
        sent.push({ method, path: u.pathname, ifMatch: new Headers(init?.headers).get("If-Match") });
        const status = p.deleteStatus ?? 204;
        return new Response(status === 204 ? null : JSON.stringify({ status, detail: "refused" }), { status, headers: { "Content-Type": "application/problem+json" } });
      }
      if (u.pathname === `${api}/clusters/cl-a/lead`) {
        return new Response(JSON.stringify(p.lead), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ items: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  return sent;
}

const imported = { form: "patches", version: 3 } as unknown as ClusterIntent;

function show(operator: boolean, machines: Machine[] = [], intent: ClusterIntent = imported, over: Partial<ClusterDescription> = {}, more = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DescriptionCard c={c} d={{ ...d, ...over }} intent={intent} machines={machines} more={more} operator={operator} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const hubLead = { clusterId: "cl-a", by: "hub", state: "active", etag: "hub" };

describe("deleting a cluster's description", () => {
  it("deletes the version shown, with its etag, after one confirmation", async () => {
    const sent = hub({ lead: hubLead });
    show(true);
    fireEvent.click(await screen.findByRole("button", { name: "Delete the description…" }));
    expect(screen.getByText(/Nothing in the cluster changes/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Delete version 3" }));
    await waitFor(() => expect(sent).toEqual([{ method: "DELETE", path: `${api}/clusters/cl-a/description`, ifMatch: '"e3"' }]));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  });

  it("says a version saved since, and keeps the dialog", async () => {
    hub({ lead: hubLead, deleteStatus: 412 });
    show(true);
    fireEvent.click(await screen.findByRole("button", { name: "Delete the description…" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete version 3" }));
    await screen.findByText(/a version after 3 was saved since this page read it; nothing deleted/);
  });

  it("offers nothing to a viewer, or while a writer outside leads", async () => {
    hub({ lead: hubLead });
    show(false);
    await screen.findByText(/version 3/);
    expect(screen.queryByRole("button", { name: "Delete the description…" })).toBeNull();
    cleanup();
    hub({ lead: { clusterId: "cl-a", by: "external", state: "active", source: "git: lab", etag: "e1" } });
    show(true);
    await screen.findByText(/led by git: lab/);
    expect(screen.queryByRole("button", { name: "Delete the description…" })).toBeNull();
  });
});

describe("an upgrade the description asks for", () => {
  const on = (kubelet: string) => ({ id: "m-1", versions: { talos: "v1.14.7", kubelet } }) as unknown as Machine;

  it("waits where a machine runs older, never where it runs the same or newer", () => {
    expect(upgradeWaiting("v1.37.2", ["v1.37.1", "v1.37.2"])).toBe(true);
    expect(upgradeWaiting("v1.37.2", ["v1.37.2"])).toBe(false);
    expect(upgradeWaiting("v1.37.2", ["v1.37.10"])).toBe(false);
    expect(upgradeWaiting("v1.37.2", [undefined])).toBe(false);
  });

  it("says it waits, and gives an operator the wizard at that version", async () => {
    hub({ lead: hubLead });
    show(true, [on("v1.37.1")]);
    const link = await screen.findByRole("link", { name: "Upgrade to v1.37.2…" });
    expect(link.getAttribute("href")).toBe("/clusters/cl-a/upgrades/new?kind=kubernetes&step=version&to=v1.37.2");
    expect(screen.queryByRole("link", { name: "Upgrade to v1.14.7…" })).toBeNull();
  });

  it("says it waits to a viewer, without the link", async () => {
    hub({ lead: hubLead });
    show(false, [on("v1.37.1")]);
    await screen.findAllByText("waits for a person");
    expect(screen.queryByRole("link", { name: /^Upgrade to/ })).toBeNull();
  });
});

describe("what a description is built on and which machines it reaches", () => {
  const ms = ["cp-1", "worker-1", "worker-3", "worker-4"].map((hostname, i) => ({ id: `mc-${i}`, hostname, versions: {} }) as unknown as Machine);
  const settings = (...ids: string[]) => ({ form: "settings", version: 3, machineIds: ids }) as unknown as ClusterIntent;
  const row = (name: string) => screen.getByRole("rowheader", { name }).parentElement?.querySelector("td")?.textContent;

  it("of base generated: Talos's defaults, the machines reached, the named one that matches none, and those left out", () => {
    hub({ lead: hubLead });
    show(false, ms, settings("mc-0", "mc-1"), { unmatched: [{ name: "worker-2", state: "none" }] });
    expect(row("Built on")).toBe("Talos 1.14 defaults. A line removed from the files returns to Talos's default at the next apply.");
    expect(row("Reaches")).toBe("2 of 4 machines. worker-2 of the files matches no machine. Not in the files, left as they are: worker-3, worker-4.");
  });

  it("says all of them in one short line when every one matches", () => {
    hub({ lead: hubLead });
    show(false, ms, settings("mc-0", "mc-1", "mc-2", "mc-3"), { unmatched: [] });
    expect(row("Reaches")).toBe("All 4 machines of the cluster.");
  });

  it("says why each named machine is not matched, in words for one and for many", () => {
    hub({ lead: hubLead });
    show(false, ms, settings(), {
      unmatched: [
        { name: "a", state: "unknown" },
        { name: "b", state: "several" },
        { name: "e", state: "unknown" },
        { name: "f", state: "otherRole" },
      ],
    });
    expect(row("Reaches")).toContain("0 of 4 machines. a, e of the files are not matched by the agent yet. b of the files matches more than one machine, so none. f of the files is of the other role than the files give.");
  });

  it("gives no total and no 'all' when the cluster has more machines than were read", () => {
    hub({ lead: hubLead });
    show(false, ms, settings("mc-0", "mc-1", "mc-2", "mc-3"), { unmatched: [] }, true);
    expect(row("Reaches")).toBe("4 machines.");
  });

  it("of base imported: a removed line changes nothing, and a role's file reaches every machine of the role", () => {
    hub({ lead: hubLead });
    show(false, ms);
    expect(row("Built on")).toBe("What each machine runs. A line removed from the files changes nothing on the machine.");
    expect(row("Reaches")).toBe("All machines of a role a file is for, named or not.");
  });
});

describe("downloading a configuration that has no description", () => {
  const save = vi.fn(() => "blob:x");
  const click = async (answer: object) => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(answer), { status: 200, headers: { "Content-Type": "application/json" } })));
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: save, revokeObjectURL: vi.fn() }));
    save.mockClear();
    render(<DownloadFiles c={c} described={false} />);
    fireEvent.click(screen.getByRole("button", { name: "Download as files" }));
    return (await screen.findByText(/^(Saved|Nothing|Not saved)/)).textContent;
  };

  it("saves no file when the export holds none of its settings, and says why", async () => {
    expect(await click({ file: "cluster.yaml", files: [{ path: "cluster.yaml", text: "kind: Cluster\n" }], omitted: [{ omission: "wholeForm", message: "nothing of it is exported" }] })).toBe(
      "Nothing to save: a description holds patches, and this configuration is in another form. Its text is under Configuration, Edit.",
    );
    expect(save).not.toHaveBeenCalled();
  });

  it("saves one with a part left out, and says so", async () => {
    const files = [{ path: "cluster.yaml", text: "kind: Cluster\n" }, { path: "layers/all.yaml", text: "machine: {}\n" }];
    expect(await click({ file: "cluster.yaml", files, omitted: [{ omission: "labelsLayer", layerId: "ly-1", message: "x" }] })).toMatch(/^Saved the export of the configuration; 1 part could not be exported/);
    expect(save).toHaveBeenCalledTimes(1);
  });
});
