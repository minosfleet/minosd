// The agent's update on the Attachment tab: offered only in the manage mode
// when the agent says an image of the hub's repository with another digest,
// to an operator, by a button that names the image; a state line while it
// runs; the owner's command with an explicit --kube-context when it failed
// without the agent coming back; and a line for an agent that observes.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import ClusterAttachment from "../screens/ClusterAttachment";
import { observeLine } from "./AgentUpdate";
import { agentBehind, before, digest, repository, rollbackCommand, shortImage, updatable } from "../lib/agentupdate";
import type { AgentUpdate } from "../api/gen/minosd.schemas";

const api = "/api/v1alpha1";
const now = "2026-12-02T23:00:00Z";
const REPO = "registry.example.test/minosd/minosd-agent-manage";
const OLD = `${REPO}:v0.1.0@sha256:${"a".repeat(64)}`;
const NEW = `${REPO}:v0.2.0@sha256:${"b".repeat(64)}`;
const OTHER = `registry.example.test/else/agent:v1@sha256:${"c".repeat(64)}`;
const OBSERVE = `registry.example.test/minosd/minosd-agent:v0.2.0@sha256:${"d".repeat(64)}`;

const base = {
  id: "cl-a",
  name: "alpha",
  apply: "onRequest",
  etag: "7",
  createdAt: now,
  attachment: { state: "connected", mode: "manage", attachedAt: now, lastSeenAt: now, agentImage: OLD },
};
const operator = { kind: "user", userId: "us-2", grants: [{ role: "operator", scope: "clusters", clusterIds: ["cl-a"] }], expiresAt: "2026-12-03T00:00:00Z" };
const viewer = { ...operator, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }] };

let cluster: Record<string, unknown> = base;
let me: object = operator;
let updates: AgentUpdate[] = [];
let posts: string[] = [];
let olderSettings: string[] | undefined;

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" } });
}

function update(over: Partial<AgentUpdate>): AgentUpdate {
  return { id: "au-1", clusterId: "cl-a", fromImage: OLD, toImage: NEW, state: "requested", requestedBy: { kind: "user" }, createdAt: now, updatedAt: now, ...over };
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      if ((init?.method ?? "GET") === "POST") {
        posts.push(u.pathname);
        const made = update({});
        updates = [made];
        return json(201, made);
      }
      switch (u.pathname) {
        case `${api}/me`:
          return json(200, me);
        case `${api}/clusters/cl-a`:
          return json(200, cluster);
        case `${api}/agent-images`:
          return json(200, { agentImage: OBSERVE, agentManageImage: NEW, ...(olderSettings ? { olderSettings } : {}) });
        case `${api}/clusters/cl-a/agent-updates`:
          return json(200, { items: updates });
      }
      return json(200, { items: [] });
    }),
  );
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/clusters/cl-a/attachment"]}>
        <Routes>
          <Route path="/clusters/:id/attachment" element={<ClusterAttachment />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  cluster = base;
  me = operator;
  updates = [];
  posts = [];
  olderSettings = undefined;
});

describe("the forms of an image", () => {
  it("reads the repository and the digest, and offers only another digest of the same repository", () => {
    expect(repository(NEW)).toBe(REPO);
    expect(repository(`localhost:5000/a/b@sha256:${"d".repeat(64)}`)).toBe("localhost:5000/a/b");
    expect(digest(NEW)).toBe(`sha256:${"b".repeat(64)}`);
    expect(shortImage(NEW)).toBe("minosd-agent-manage:v0.2.0");
    expect(updatable(OLD, NEW)).toBe(true);
    expect(updatable(NEW, NEW)).toBe(false);
    expect(updatable(OTHER, NEW)).toBe(false);
    expect(updatable(undefined, NEW)).toBe(false);
    expect(updatable(OLD, undefined)).toBe(false);
  });

  it("gives the command that puts the previous image back when no agent of the new image came back, whatever the attachment", () => {
    const where = { kubeconfig: "~/.kube/config", context: "admin@alpha" };
    const at = "2026-12-03T00:00:00Z";
    const failed = update({ state: "failed", reason: "notBack", patchedAt: at });
    // The old pods run on and report the old image: the cluster is
    // connected, and the way back is shown.
    // kubectl's own way back: minosctl of the hub's release takes only
    // that release's image.
    const undo = "kubectl --kubeconfig ~/.kube/config --context admin@alpha -n minosd-system rollout undo deployment/minosd-agent";
    expect(rollbackCommand(failed, where, OLD)).toBe(undo);
    // The report of the change can be lost with the old pod: no patchedAt is needed.
    expect(rollbackCommand(update({ state: "failed", reason: "notBack" }), where, OLD)).toBe(undo);
    // No image said (no agent reports, or one that says none).
    expect(rollbackCommand(failed, where)).toBe(undo);
    // A context that is not a plain name is not put in the command.
    expect(rollbackCommand(failed, { ...where, context: "a b" }, OLD)).toContain("--context KUBE_CONTEXT ");
    // The new pod came back after all.
    expect(rollbackCommand(failed, where, NEW)).toBeUndefined();
    // A third image the owner put on another way: the way back is obsolete.
    expect(rollbackCommand(failed, where, OTHER)).toBeUndefined();
    expect(rollbackCommand(update({ state: "failed", reason: "notTaken" }), where, OLD)).toBeUndefined();
    expect(rollbackCommand(update({ state: "failed", reason: "noSignature" }), where, OLD)).toBeUndefined();
    expect(rollbackCommand(update({ state: "refused", reason: "noRight" }), where, OLD)).toBeUndefined();
    expect(rollbackCommand(update({ state: "done" }), where, OLD)).toBeUndefined();
  });
});

describe("an agent behind the hub, as the lists of clusters say it", () => {
  const images = { agentImage: OBSERVE, agentManageImage: NEW };
  const a = { state: "connected", mode: "observe", agentVersion: "v0.2.0-alpha.9" } as const;
  const words = "Agent v0.2.0-alpha.9, minosd v0.2.0-alpha.21";

  it("orders releases by their numbers, a pre-release before its release", () => {
    const up = ["v0.1.9", "v0.2.0-alpha.9", "v0.2.0-alpha.21", "v0.2.0-alpha.21-89-g36d44d68", "v0.2.0-alpha.22", "v0.2.0-rc.1", "v0.2.0", "v0.10.0"];
    for (const [i, x] of up.entries()) {
      expect(up.map((y) => before(x, y)), x).toEqual(up.map((_, j) => i < j));
    }
    expect(before("0.1.0", "v0.2.0")).toBe(true);
    expect(before("dev", "v0.2.0")).toBe(false);
    expect(before("v0.2.0", "dev")).toBe(false);
  });

  it("is said of a connected agent of an older release, in either mode", () => {
    expect(agentBehind(a, images, "v0.2.0-alpha.21")).toBe(words);
    expect(agentBehind({ ...a, mode: "manage", agentImage: OLD }, images, "v0.2.0-alpha.21")).toBe(words);
    // One that says no image is judged by its version.
    expect(agentBehind({ ...a, mode: "manage" }, images, "v0.2.0-alpha.21")).toBe(words);
  });

  it("is not said where there is nothing to update to, or another trouble comes first", () => {
    const none = (over: object, imgs: object | undefined = images, hub: string | undefined = "v0.2.0-alpha.21") => expect(agentBehind({ ...a, ...over }, imgs, hub)).toBe("");
    none({ agentVersion: "v0.2.0-alpha.21" });
    none({ agentVersion: "v0.2.0-alpha.22" });
    none({ agentVersion: undefined });
    for (const state of ["pending", "stale", "disconnected", "detached"]) {
      none({ state });
    }
    none({ mode: "manage", agentImage: NEW });
    none({ mode: "manage", agentImage: OTHER });
    none({}, {});
    none({ mode: "manage" }, { agentImage: OBSERVE });
    expect(agentBehind(a, undefined, "v0.2.0-alpha.21")).toBe("");
    expect(agentBehind(a, images, undefined)).toBe("");
  });
});

describe("the Attachment tab", () => {
  it("offers an operator the update that names the hub's image, and asks the hub", async () => {
    hub();
    show();
    const b = await screen.findByRole("button", { name: "Update to minosd-agent-manage:v0.2.0" });
    expect(b.getAttribute("title")).toBe(NEW);
    fireEvent.click(b);
    await waitFor(() => expect(posts).toEqual([`${api}/clusters/cl-a/agent-updates`]));
    expect(await screen.findByText("Update to minosd-agent-manage:v0.2.0 pending")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Update to / })).toBeNull();
  });

  it("offers no press the hub would refuse: while applying is paused it says so and leads to the switch", async () => {
    // No setting at all is the default, which is paused.
    for (const apply of ["report", undefined]) {
      cluster = { ...base, apply };
      hub();
      const v = show();
      const b = (await screen.findByRole("button", { name: "Update to minosd-agent-manage:v0.2.0" })) as HTMLButtonElement;
      expect(b.disabled).toBe(true);
      const why = document.getElementById(b.getAttribute("aria-describedby") ?? "");
      expect(why?.textContent).toBe("Applying is paused. Resume it to update the agent.");
      const to = screen.getByRole("link", { name: "Resume it" }).getAttribute("href") ?? "";
      expect(document.querySelector(to)?.textContent).toBe("Resume applying");
      v.unmount();
    }
    expect(posts).toEqual([]);
  });

  it("offers nothing to a viewer, for the hub's image, or for another repository", async () => {
    me = viewer;
    hub();
    const { unmount } = show();
    expect(await screen.findByText("minosd-agent-manage:v0.2.0 available")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Update to / })).toBeNull();
    unmount();
    me = operator;
    const cases: [string | undefined, string][] = [
      [NEW, "Up to date"],
      [OTHER, "Image from another repository. Update with minosctl manage on."],
      // An agent before updates from the hub says no image: what to do, not only what is missing.
      [undefined, "Agent too old to update from here. Run minosctl manage on once."],
    ];
    for (const [image, line] of cases) {
      cluster = { ...base, attachment: { ...base.attachment, agentImage: image } };
      const v = show();
      expect(await screen.findByText(line)).toBeTruthy();
      expect(screen.queryByRole("button", { name: /^Update to / })).toBeNull();
      v.unmount();
    }
  });

  it("shows a failed update with the command that puts the previous image back", async () => {
    // The new pod did not start: the cluster is disconnected, and the hub
    // still shows the image the old pod said, as it does.
    cluster = { ...base, attachment: { ...base.attachment, state: "disconnected" } };
    updates = [update({ state: "failed", reason: "notBack", patchedAt: now, endedAt: now })];
    hub();
    show();
    expect(await screen.findByText(/Update to minosd-agent-manage:v0\.2\.0 failed: /)).toBeTruthy();
    const cmds = screen.getByRole("list", { name: "Roll back the agent image" });
    expect(cmds.textContent).toContain("--context KUBE_CONTEXT -n minosd-system rollout undo deployment/minosd-agent");
    expect(screen.getByText(/the next update needs minosctl manage on/)).toBeTruthy();
  });

  it("shows the way back also when the old pods run on and report", async () => {
    // The new image never started: the rollout stopped, the old pods run
    // and report the old image, and the update failed all the same.
    cluster = { ...base, attachment: { ...base.attachment, state: "connected", agentImage: OLD } };
    updates = [update({ state: "failed", reason: "notBack", patchedAt: now, endedAt: now })];
    hub();
    show();
    expect(await screen.findByText(/Update to minosd-agent-manage:v0\.2\.0 failed: /)).toBeTruthy();
    const cmds = screen.getByRole("list", { name: "Roll back the agent image" });
    expect(cmds.textContent).toContain("rollout undo deployment/minosd-agent");
  });

  it("says that the right is missing when the agent refused for it", async () => {
    updates = [update({ state: "refused", reason: "noRight", endedAt: now })];
    hub();
    show();
    expect(await screen.findByText(/no permission to update\. Run minosctl manage on again/)).toBeTruthy();
  });

  it("says why the agent refused a signature, and shows no way back when nothing changed", async () => {
    updates = [update({ state: "refused", reason: "notNewer", endedAt: now })];
    hub();
    show();
    expect(await screen.findByText(/the image is not newer than the current one/)).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Roll back the agent image" })).toBeNull();
  });

  it("tells an observe cluster to run attach again, and asks nothing of updates", async () => {
    cluster = { ...base, attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now } };
    hub();
    show();
    expect(await screen.findByText("Attach again to update the agent.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Update to / })).toBeNull();
  });

  it("offers an observe agent on the hub's own image nothing (night test, n2)", async () => {
    cluster = { ...base, attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now, agentImage: OBSERVE } };
    hub();
    show();
    expect(await screen.findByText("Up to date")).toBeTruthy();
    expect(screen.queryByText(/Attach again/)).toBeNull();
  });

  it("says an observe agent's update by case", () => {
    const older = `registry.example.test/minosd/minosd-agent:v0.1.0@sha256:${"e".repeat(64)}`;
    expect(observeLine(OBSERVE, OBSERVE, true)).toBe("Up to date");
    expect(observeLine(older, OBSERVE, true)).toBe("minosd-agent:v0.2.0 available. Attach again to update.");
    expect(observeLine(OTHER, OBSERVE, true)).toBe("Image from another repository. Attach again to use the image configured in minosd.");
    expect(observeLine(undefined, OBSERVE, true)).toBe("Attach again to update the agent.");
    expect(observeLine(undefined, OBSERVE, false)).toBe("—");
    expect(observeLine(OBSERVE, undefined, true)).toBe("No agent image is configured in minosd");
    // Without digests, by the whole reference.
    expect(observeLine("r/minosd-agent:v1", "r/minosd-agent:v1", true)).toBe("Up to date");
    expect(observeLine("r/minosd-agent:v1", "r/minosd-agent:v2", true)).toBe("Attach again to update the agent.");
  });

  it("says a setting of the hub that names an older release, in either mode, and nothing when there is none", async () => {
    hub();
    const plain = show();
    await screen.findByRole("button", { name: /^Update to / });
    expect(screen.queryByText(/older release/)).toBeNull();
    plain.unmount();
    olderSettings = ["agent-manage-image"];
    const v = show();
    expect(await screen.findByText("The minosd setting agent-manage-image points to an older release. Clear it.")).toBeTruthy();
    v.unmount();
    olderSettings = ["agent-image", "agent-manage-image"];
    cluster = { ...base, attachment: { state: "connected", mode: "observe", attachedAt: now, lastSeenAt: now } };
    show();
    expect(await screen.findByText("The minosd settings agent-image and agent-manage-image point to an older release. Clear them.")).toBeTruthy();
    expect(screen.getByText("Attach again to update the agent.")).toBeTruthy();
  });
});
