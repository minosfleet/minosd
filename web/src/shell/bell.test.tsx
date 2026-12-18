import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { getGetNotificationReadMarkQueryKey } from "../api/gen/minosd";
import type { Notification, NotificationReadMark } from "../api/gen/minosd.schemas";
import BellList, { BellItems, noteHref, noteWords } from "./bell";
import { Shell } from "./Shell";

const api = "/api/v1alpha1";

const notes: Notification[] = [
  { id: "7", sequence: 7, at: "2026-12-02T10:00:00Z", clusterId: "cl-a", kind: "applyEnded", outcome: "failed", applyRequestId: "ar-1" },
  { id: "5", sequence: 5, at: "2026-12-02T09:00:00Z", clusterId: "cl-b", kind: "disconnected" },
  { id: "3", sequence: 3, at: "2026-12-02T08:00:00Z", clusterId: "cl-gone", kind: "goodbye" },
];

function wrap(children: ReactNode, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("the bell in the top bar", () => {
  it("says how many are unread, and keeps the place of the count when none is", () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
    client.setQueryData<NotificationReadMark>(getGetNotificationReadMarkQueryKey(), { readThrough: 2, unread: 3, etag: "m2" });
    const { container, unmount } = wrap(<Shell>{null}</Shell>, client);
    expect(screen.getByRole("button", { name: "Notifications, 3 unread" })).toBeTruthy();
    expect(container.querySelector(".bell .cnt")?.textContent).toBe("3");
    unmount();
    const empty = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } });
    const again = wrap(<Shell>{null}</Shell>, empty);
    const cnt = again.container.querySelector(".bell .cnt");
    expect(screen.getByRole("button", { name: "Notifications" })).toBeTruthy();
    expect(cnt).not.toBeNull();
    expect(cnt?.hasAttribute("data-zero")).toBe(true);
  });
});

describe("the list of the bell", () => {
  it("names each cluster from the clusters, marks what is unread and links to the request or the cluster", () => {
    const names = new Map([
      ["cl-a", "prod-eu"],
      ["cl-b", "lab"],
    ]);
    const { container } = wrap(
      <BellItems items={notes} names={names} readThrough={5} now={Date.parse("2026-12-02T10:05:00Z")} failed={false} busy={false} onMarkAll={() => {}} onPick={() => {}} />,
    );
    const links = [...container.querySelectorAll("a.note")];
    expect(links.map((a) => a.textContent)).toEqual(["prod-eu Apply failed, unread5m", "lab Disconnected1h 5m", "cl-gone Agent said goodbye2h 5m"]);
    expect(links.map((a) => a.getAttribute("href"))).toEqual(["/clusters/cl-a/intent/requests/ar-1", "/clusters/cl-b/attachment", "/clusters/cl-gone/attachment"]);
    expect(links.map((a) => a.classList.contains("unread"))).toEqual([true, false, false]);
    expect(screen.getByRole("button", { name: "Mark all read" }).hasAttribute("disabled")).toBe(false);
  });

  it("has nothing to mark when everything is read", () => {
    wrap(<BellItems items={notes} names={new Map()} readThrough={7} now={0} failed={false} busy={false} onMarkAll={() => {}} onPick={() => {}} />);
    expect(screen.getByRole("button", { name: "Mark all read" }).hasAttribute("disabled")).toBe(true);
  });

  it("shows a kind or an outcome a later hub adds as it is", () => {
    expect(noteWords({ ...notes[1]!, kind: "upgraded" as Notification["kind"] })).toBe("upgraded");
    expect(noteWords({ ...notes[0]!, outcome: "paused" as Notification["outcome"] })).toBe("Apply paused");
    expect(noteHref({ ...notes[1]!, kind: "upgraded" as Notification["kind"] })).toBe("/clusters/cl-b");
    const held: Notification = { id: "9", sequence: 9, at: "2026-12-02T11:00:00Z", clusterId: "cl-a", kind: "upgradeHeld", upgradeRequestId: "up-1" };
    expect(noteWords(held)).toBe("Upgrade paused: a disruption budget holds pods");
    expect(noteHref(held)).toBe("/clusters/cl-a/upgrades/up-1");
  });

  it("says a control plane joining or leaving and a join on an older Talos, and leads to Activity", () => {
    const base: Notification = { id: "10", sequence: 10, at: "2026-12-12T11:00:00Z", clusterId: "cl-a", kind: "controlPlaneLeft" };
    expect(noteWords(base)).toBe("Control plane left");
    expect(noteWords({ ...base, kind: "controlPlaneJoined" })).toBe("Control plane joined");
    expect(noteWords({ ...base, kind: "joinedOnOlderTalos" })).toBe("Machine joined on an older Talos");
    for (const kind of ["controlPlaneLeft", "controlPlaneJoined", "joinedOnOlderTalos"] as const) {
      expect(noteHref({ ...base, kind })).toBe("/clusters/cl-a/history");
    }
  });

  it("says a cluster went back and leads to the cluster, where the band says from what", () => {
    const n: Notification = { id: "11", sequence: 11, at: "2026-12-18T11:00:00Z", clusterId: "cl-a", kind: "wentBack", upgradeRequestId: "up-1" };
    expect(noteWords(n)).toBe("Went back from the last upgrade");
    expect(noteHref(n)).toBe("/clusters/cl-a");
  });

  it("says a description asks for an upgrade and leads to its card, where the upgrade is started", () => {
    const n: Notification = { id: "12", sequence: 12, at: "2026-12-18T12:00:00Z", clusterId: "cl-a", kind: "upgradeWaits" };
    expect(noteWords(n)).toBe("Description asks for an upgrade; it waits for you");
    expect(noteHref(n)).toBe("/clusters/cl-a/intent");
  });

  it("marks all read up to the newest one shown", async () => {
    const sent: { path: string; ifMatch: string | null; body: unknown }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
        const u = new URL(String(url), location.origin);
        const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
        if ((init?.method ?? "GET") === "PUT") {
          sent.push({ path: u.pathname, ifMatch: new Headers(init?.headers).get("If-Match"), body: JSON.parse(String(init?.body)) });
          return json({ readThrough: 7, unread: 0, etag: "m7" });
        }
        switch (u.pathname) {
          case `${api}/notifications`:
            return json({ items: notes });
          case `${api}/notifications/read-mark`:
            return json({ readThrough: 2, unread: 3, etag: "m2" });
        }
        return json({ items: [] });
      }),
    );
    wrap(<BellList onPick={() => {}} />);
    const button = await screen.findByRole("button", { name: "Mark all read" });
    await waitFor(() => expect(button.hasAttribute("disabled")).toBe(false));
    fireEvent.click(button);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({ path: `${api}/notifications/read-mark`, ifMatch: "*", body: { readThrough: 7 } });
    await waitFor(() => expect(button.hasAttribute("disabled")).toBe(true));
  });
});
