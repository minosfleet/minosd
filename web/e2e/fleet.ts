// The demo fleet's screens and how to wait for one, shared by the browser
// tests that walk every screen.

import { expect, type APIRequestContext, type Page } from "@playwright/test";

import { DEMO } from "./servers";

export const api = "/api/v1alpha1";

export async function json<T>(request: APIRequestContext, url: string): Promise<T> {
  const res = await request.get(url);
  expect(res.ok(), url).toBe(true);
  return (await res.json()) as T;
}

export async function clusterId(request: APIRequestContext, base: string, name: string): Promise<string> {
  const page = await json<{ items: { id: string }[] }>(request, `${base}${api}/clusters?name=${name}`);
  const id = page.items[0]?.id;
  expect(id, name).toBeTruthy();
  return id ?? "";
}

export async function machineId(request: APIRequestContext, base: string, hostname: string): Promise<string> {
  const page = await json<{ items: { id: string }[] }>(request, `${base}${api}/machines?hostname=${hostname}`);
  const id = page.items[0]?.id;
  expect(id, hostname).toBeTruthy();
  return id ?? "";
}

/** The screens, with what their heading says, for a cluster and a machine of the demo fleet. */
export async function screensOf(request: APIRequestContext): Promise<[string, string | RegExp][]> {
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  const mc = await machineId(request, DEMO, "prod-us-gw-w-019");
  const users = await json<{ items: { id: string; displayName?: string }[] }>(request, `${DEMO}${api}/users?pageSize=200`);
  const us = users.items.find((u) => u.displayName === "Ari Jensen")?.id ?? "";
  // prod-us-gw declares an intent with every state; prod-us-core declares none.
  const empty = await clusterId(request, DEMO, "prod-us-core");
  // stg-eu-data's configuration was saved in an old form: read-only.
  const old = await clusterId(request, DEMO, "stg-eu-data");
  // prod-us-gw's agent manages, and its history holds a rollout that failed and rolled back.
  const failed = await json<{ items: { id: string }[] }>(request, `${DEMO}${api}/clusters/${cl}/apply-requests?state=failed`);
  const ar = failed.items[0]?.id ?? "";
  // Its agent runs upgrades, and its one upgrade was rolled back by Talos.
  const upgrades = await json<{ items: { id: string }[] }>(request, `${DEMO}${api}/clusters/${cl}/upgrade-requests`);
  const ur = upgrades.items[0]?.id ?? "";
  return [
    [`/clusters/${cl}`, "prod-us-gw"],
    // A cluster's other pages are titled by the page, the cluster named in their crumbs.
    [`/clusters/${cl}/machines`, "Machines"],
    [`/clusters/${cl}/changes`, "Changes"],
    [`/clusters/${cl}/attachment`, "Attachment"],
    [`/clusters/${cl}/settings`, "Settings"],
    [`/clusters/${cl}/intent`, "Base and layers"],
    [`/clusters/${cl}/intent/edit`, /^Version \d+$/],
    [`/clusters/${cl}/intent/layers/new`, "Add a patch"],
    [`/clusters/${empty}/intent`, "Base and layers"],
    [`/clusters/${old}/intent`, "Base and layers"],
    [`/clusters/${empty}/intent/config-import`, "Import the configuration"],
    [`/clusters/${cl}/intent/requests`, "Apply requests"],
    [`/clusters/${cl}/intent/requests/${ar}`, /^Apply of v\d+$/],
    // The upgrades: the list, the wizard's first step, its checks and its review, the Kubernetes versions, and an upgrade.
    [`/clusters/${cl}/upgrades`, "Upgrades"],
    [`/clusters/${cl}/upgrades/new`, "Upgrade Talos"],
    [`/clusters/${cl}/upgrades/new?step=checks&to=v1.14.7`, "Upgrade Talos"],
    [`/clusters/${cl}/upgrades/new?step=review&to=v1.14.7`, "Upgrade Talos"],
    [`/clusters/${cl}/upgrades/new?kind=kubernetes&step=version`, "Upgrade Kubernetes"],
    [`/clusters/${cl}/upgrades/${ur}`, "Upgrade Talos to v1.14.7"],
    [`/clusters/${cl}/history`, "Activity"],
    ["/machines", "Machines"],
    [`/machines/${mc}`, "prod-us-gw-w-019"],
    [`/machines/${mc}/patches`, "prod-us-gw-w-019"],
    ["/changes", "Changes"],
    // The wizards' panel on the Clusters screen, opened from an address: adding, and removing a cluster.
    ["/clusters?wizard=add", "Clusters"],
    [`/clusters?wizard=remove&cluster=${cl}`, "Clusters"],
    ["/access", "Access"],
    ["/access/bindings", "Access"],
    ["/access/tokens", "Access"],
    ["/access/audit", "Access"],
    [`/access/users/${us}`, "Ari Jensen"],
    ["/settings", "Settings"],
  ];
}

/**
 * Waits until the screen is drawn: its heading says what it should (the
 * screen's code is loaded on demand, and a cluster's name comes with the
 * cluster), and nothing in the main area says it is loading. How fast is
 * measured elsewhere (make web-budget, the timing tests): here the wait is
 * bounded by the test's own time, so that a machine under load does not fail
 * it, and a failure says what the page showed instead.
 */
export async function settled(page: Page, title: string | RegExp) {
  const shown = async () => `${page.url()}: ${((await page.locator("body").textContent({ timeout: 1000 }).catch(() => "")) ?? "").slice(0, 300)}`;
  try {
    await expect(page.locator("main h1")).toHaveText(title, { timeout: 30_000 });
    await expect(page.locator("main")).not.toContainText("Loading", { timeout: 30_000 });
  } catch (e) {
    throw new Error(`the screen did not settle as "${title}"; the page shows ${await shown()}`, { cause: e });
  }
}
