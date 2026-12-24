// Every screen of the first release in a real browser, on the production
// build, against the in-memory server of the contract: each opens from a
// direct link without an error, passes axe in both themes, does not move
// when data arrives, and does what it promises: long lists paged by the
// server, digests never shown as values, secrets shown once, the keyboard.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type APIRequestContext, type Locator, type Page } from "@playwright/test";

import { DEMO, LARGE, WRITE } from "./servers";
import { api, clusterId, json, machineId, screensOf, settled } from "./fleet";
import { rows, watch } from "./watch";

/** Every digest in every page of a list of the hub, wherever it sits in an item. */
async function digestsOf(request: APIRequestContext, list: string): Promise<string[]> {
  const out = new Set<string>();
  const walk = (v: unknown) => {
    if (Array.isArray(v)) v.forEach(walk);
    else if (v && typeof v === "object") {
      const o = v as Record<string, unknown>;
      const d = o.digest as { hex?: unknown } | undefined;
      if (d && typeof d.hex === "string") out.add(d.hex);
      Object.values(o).forEach(walk);
    }
  };
  let cursor: string | undefined;
  do {
    const url = `${list}?pageSize=200${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`;
    const page = await json<{ items: unknown[]; nextCursor?: string }>(request, url);
    walk(page.items);
    cursor = page.nextCursor;
  } while (cursor);
  return [...out];
}

/** Fails when the page holds a digest or any eight consecutive characters of one. */
function noDigestIn(html: string, hexes: string[], where: string) {
  for (const hex of hexes) {
    for (let i = 0; i + 8 <= hex.length; i++) {
      const part = hex.slice(i, i + 8);
      expect(html.includes(part), `${where}: digest fragment ${part}`).toBe(false);
    }
  }
}

/**
 * Fails when a secret that was shown once is still anywhere the page keeps
 * things: the page, its address, its title, its history entry, or browser
 * storage. The caches of the interface are walked by its unit tests
 * (src/screens/secrets.test.tsx), which see them from inside.
 */
async function notKept(page: Page, secret: string) {
  expect(await page.content(), "the page").not.toContain(secret);
  const kept = await page.evaluate(() => {
    const dump = (s: Storage) => Array.from({ length: s.length }, (_, i) => `${s.key(i)}=${s.getItem(s.key(i) ?? "")}`).join("\n");
    return { local: dump(localStorage), session: dump(sessionStorage), href: location.href, title: document.title, history: JSON.stringify(history.state) ?? "" };
  });
  expect(kept.history, "history.state").not.toContain(secret);
  expect(kept.local, "localStorage").not.toContain(secret);
  expect(kept.session, "sessionStorage").not.toContain(secret);
  expect(kept.href, "the address").not.toContain(secret);
  expect(kept.title, "the title").not.toContain(secret);
}



test("every screen of the first release opens from a direct link, asks only its own origin, and has no error", async ({ page, request }) => {
  test.setTimeout(120_000);
  const w = watch(page, DEMO);
  for (const [path, title] of await screensOf(request)) {
    await page.goto(DEMO + path);
    await settled(page, title);
  }
  expect(w.problems).toEqual([]);
});

for (const scheme of ["light", "dark"] as const) {
  test(`axe finds no violation on any screen in the ${scheme} theme`, async ({ page, request }) => {
    test.setTimeout(120_000);
    await page.emulateMedia({ colorScheme: scheme });
    const found: string[] = [];
    let checked = 0;
    for (const [path, title] of await screensOf(request)) {
      await page.goto(DEMO + path);
      await settled(page, title);
      checked++;
      const result = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      found.push(...result.violations.map((v) => `${path} ${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`));
    }
    expect(found).toEqual([]);
    expect(checked).toBe(31);
  });
}

/**
 * Records every layout shift of each document the page opens. A source
 * whose two boxes are equal is text that moved inside its block: Chromium
 * reports the block's box, not the text's.
 */
async function recordShifts(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as { shift: number; moved: string[] };
    w.shift = 0;
    w.moved = [];
    type Shift = { value: number; sources: { node?: Node; previousRect: DOMRectReadOnly; currentRect: DOMRectReadOnly }[] };
    new PerformanceObserver((list) => {
      for (const e of list.getEntries() as unknown as Shift[]) {
        w.shift += e.value;
        for (const s of e.sources) {
          const el = s.node instanceof Element ? s.node : s.node?.parentElement;
          w.moved.push(`${el?.tagName}.${el?.className} "${el?.textContent?.slice(0, 30)}" ${JSON.stringify(s.previousRect)} -> ${JSON.stringify(s.currentRect)}`);
        }
      }
    }).observe({ type: "layout-shift", buffered: true });
  });
}

/** Fails when anything on the current document has moved since it opened. */
async function nothingMoved(page: Page, path: string) {
  const { shift, moved } = await page.evaluate(() => {
    const w = window as unknown as { shift: number; moved: string[] };
    return { shift: w.shift, moved: w.moved };
  });
  expect(shift, `${path}: ${moved.join("; ")}`).toBe(0);
}

test("nothing moves on the new screens when data arrives", async ({ page, request }) => {
  test.setTimeout(90_000);
  await recordShifts(page);
  for (const [path, title] of await screensOf(request)) {
    await page.goto(DEMO + path);
    await settled(page, title);
    await page.waitForTimeout(800);
    await nothingMoved(page, path);
  }
});

test("nothing moves on a machine's screen when its cluster is read after its changes", async ({ page, request }) => {
  // The screen reads the machine, then its cluster and its changes side by
  // side; either may answer first. Here the cluster always answers last.
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  const mc = await machineId(request, DEMO, "prod-us-gw-w-019");
  const changes = page.waitForResponse((r) => r.url().includes(`${api}/changes?`));
  await page.route(`${DEMO}${api}/clusters/${cl}`, async (route) => {
    await changes;
    await page.waitForTimeout(300);
    await route.continue();
  });
  await recordShifts(page);
  const path = `/machines/${mc}`;
  await page.goto(DEMO + path);
  await settled(page, "prod-us-gw-w-019");
  await expect(page.locator("main .phead a.cl")).toHaveText("prod-us-gw");
  await page.waitForTimeout(500);
  await nothingMoved(page, path);
});

for (const last of ["paths", "reports", "layers"]) {
  test(`nothing moves on a cluster's intent tab when its ${last} answer last`, async ({ page, request }) => {
    // The tab reads the paths, the reports and the layers side by side; any may answer last.
    const cl = await clusterId(request, DEMO, "prod-us-gw");
    const others = ["paths", "reports", "layers"]
      .filter((r) => r !== last)
      .map((r) => page.waitForResponse((res) => new URL(res.url()).pathname === `${api}/clusters/${cl}/intent/${r}`));
    await page.route(
      (url) => url.pathname === `${api}/clusters/${cl}/intent/${last}`,
      async (route) => {
        await Promise.all(others);
        await page.waitForTimeout(300);
        await route.continue();
      },
    );
    await recordShifts(page);
    const path = `/clusters/${cl}/intent?view=differences`;
    await page.goto(DEMO + path);
    await settled(page, "Base and layers");
    await expect(page.locator("main h2", { hasText: "What reaches each machine" })).toBeVisible();
    await expect(page.locator("main h2", { hasText: "against the machines" })).toBeVisible();
    await page.waitForTimeout(500);
    await nothingMoved(page, path);
  });
}

for (const last of ["components", "health", "machines"]) {
  test(`nothing moves on a cluster's overview when its ${last} answer last`, async ({ page, request }) => {
    // The overview reads the components, the health and the machines side
    // by side (the intent's counts come with the cluster); any may answer last. Each card's rows push
    // the cards under it down, and the hostnames of the machines widen the
    // conditions and the etcd members. A tall window keeps every card in
    // sight: a shift below the window is not counted.
    const cl = await clusterId(request, DEMO, "prod-us-gw");
    await page.setViewportSize({ width: 1440, height: 2400 });
    const others = ["components", "health", "machines"]
      .filter((r) => r !== last)
      .map((r) => page.waitForResponse((res) => new URL(res.url()).pathname === `${api}/clusters/${cl}/${r}`));
    await page.route(
      (url) => url.pathname === `${api}/clusters/${cl}/${last}`,
      async (route) => {
        await Promise.all(others);
        await page.waitForTimeout(300);
        await route.continue();
      },
    );
    await recordShifts(page);
    const path = `/clusters/${cl}`;
    await page.goto(DEMO + path);
    await settled(page, "prod-us-gw");
    for (const table of ["Health conditions", "Components", "etcd members", "Versions on the machines"]) {
      await expect(page.locator(`main table[aria-label='${table}'] tbody tr[data-row]`).first()).toBeVisible();
    }
    await expect(page.locator("main table[aria-label^='Machines of'] tbody tr[data-row]").first()).toBeVisible();
    await page.waitForTimeout(500);
    await nothingMoved(page, path);
  });
}

test("nothing moves on a cluster's attachment tab when its join tokens answer after the page is drawn", async ({ page, request }) => {
  // The list of tokens is held until the page is drawn without it.
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route(
    (url) => url.pathname === `${api}/clusters/${cl}/join-tokens`,
    async (route) => {
      await held;
      await route.continue();
    },
  );
  await recordShifts(page);
  const path = `/clusters/${cl}/attachment`;
  await page.goto(DEMO + path);
  await expect(page.locator("main h1")).toHaveText("Attachment", { timeout: 10_000 });
  await expect(page.locator("main .crumbs")).toContainText("prod-us-gw");
  await expect(page.locator("main table.t[aria-label='Join tokens'] td.load")).toHaveText("Loading…");
  await page.waitForTimeout(300);
  release();
  await expect(page.locator("main table.t[aria-label='Join tokens'] tr[data-row]")).toHaveCount(1);
  await page.waitForTimeout(500);
  await nothingMoved(page, path);
});

test("nothing moves on the role bindings when the names of the clusters answer after the bindings", async ({ page }) => {
  // A card on some clusters names them in its heading; their ids are longer
  // than their names. Here the clusters answer only after the bindings did.
  const bindings = page.waitForResponse((r) => new URL(r.url()).pathname === `${api}/role-bindings`);
  await page.route(
    (url) => url.pathname === `${api}/clusters`,
    async (route) => {
      await bindings;
      await page.waitForTimeout(300);
      await route.continue();
    },
  );
  await recordShifts(page);
  const path = "/access/bindings";
  await page.goto(DEMO + path);
  await expect(page.locator("main section.gcard h2", { hasText: "prod-eu-core, prod-us-core" })).toHaveCount(1, { timeout: 10_000 });
  await page.waitForTimeout(500);
  await nothingMoved(page, path);
});

/** The page of the demo's user Ari Jensen, who has access of their own and through groups. */
async function ariPath(request: APIRequestContext): Promise<string> {
  const users = await json<{ items: { id: string; displayName?: string }[] }>(request, `${DEMO}${api}/users?pageSize=200`);
  const id = users.items.find((u) => u.displayName === "Ari Jensen")?.id;
  expect(id, "Ari Jensen").toBeTruthy();
  return `/access/users/${id}`;
}

test("nothing moves on a user's page when the bindings answer after the user", async ({ page, request }) => {
  // The user's access lines come from the bindings; the button to add access
  // is drawn below them. Here the bindings answer only after the user did.
  const path = await ariPath(request);
  const user = page.waitForResponse((r) => new URL(r.url()).pathname === `${api}${path.slice("/access".length)}`);
  await page.route(
    (url) => url.pathname === `${api}/role-bindings`,
    async (route) => {
      await user;
      await page.waitForTimeout(300);
      await route.continue();
    },
  );
  await recordShifts(page);
  await page.goto(DEMO + path);
  await expect(page.locator("main .bar button")).toHaveText("+ access for Ari Jensen", { timeout: 10_000 });
  await expect(page.locator("main .lines tbody tr").first()).toBeVisible();
  await page.waitForTimeout(500);
  await nothingMoved(page, path);
});

/** The sentence a list says for a cluster that no agent has reported yet. */
const NOT_OBSERVED = "Nothing is observed until the agent reports.";

test("a cluster's changes say nothing is observed until its agent reports", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "poc-gpu");
  await page.goto(`${DEMO}/clusters/${cl}/changes`);
  await settled(page, "Changes");
  await expect(page.locator("main .crumbs")).toContainText("poc-gpu");
  await expect(page.locator("main table td.empty")).toHaveText(NOT_OBSERVED);
  expect(w.problems).toEqual([]);
});

test("the fleet's machines say nothing is observed while no agent has reported, and do not move when the clusters answer last", async ({ page }) => {
  // A hub whose clusters no agent has joined: the list of machines is empty
  // at once, and the clusters answer only after it is drawn.
  const w = watch(page, DEMO);
  const pending = (id: string) => ({ id, name: id, labels: {}, etag: "1", createdAt: "2026-11-21T10:00:00Z", attachment: { state: "pending", mode: "observe" } });
  const answer = (items: unknown[]) => ({ status: 200, contentType: "application/json", body: JSON.stringify({ items }) });
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route(
    (url) => url.pathname === `${api}/machines`,
    (route) => route.fulfill(answer([])),
  );
  await page.route(
    (url) => url.pathname === `${api}/clusters`,
    async (route) => {
      await held;
      const states = new URL(route.request().url()).searchParams.getAll("attachmentState");
      await route.fulfill(answer(states.length && !states.includes("pending") ? [] : [pending("cl-pending-a"), pending("cl-pending-b")]));
    },
  );
  await recordShifts(page);
  await page.goto(`${DEMO}/machines`);
  await expect(page.locator("main h1")).toHaveText("Machines");
  const empty = page.locator("main table td.empty");
  await expect(empty).toHaveText("Loading…");
  release();
  await expect(empty).toHaveText(NOT_OBSERVED);
  await page.waitForTimeout(500);
  await nothingMoved(page, "/machines");
  expect(w.problems).toEqual([]);
});

test("a fleet of 1,000 machines keeps at most 60 rows in the page and pages from the server", async ({ page }) => {
  const w = watch(page, LARGE);
  const cursors: string[] = [];
  page.on("request", (r) => {
    const c = new URL(r.url()).searchParams.get("cursor");
    if (r.url().includes(`${api}/machines?`) && c) {
      cursors.push(c);
    }
  });
  await page.goto(LARGE + "/machines");
  await expect(rows(page).first()).toContainText("rack-01-cp-1");
  const box = page.locator("main .tw");
  for (let i = 0; i < 12; i++) {
    expect(await rows(page).count()).toBeLessThanOrEqual(60);
    await box.evaluate((el) => el.scrollBy(0, 1600));
    await page.waitForTimeout(100);
  }
  expect(cursors.length).toBeGreaterThan(1);
  expect(await rows(page).count()).toBeLessThanOrEqual(60);
  await expect(rows(page).last()).toContainText(/rack-0[2-5]-w-/);

  // The filter is a parameter of the request, and kept in the address.
  const filtered = page.waitForRequest((r) => r.url().includes(`${api}/machines?`) && r.url().includes("role=controlplane"));
  await page.getByRole("button", { name: "Control plane" }).click();
  await filtered;
  await expect(page).toHaveURL(/q=role%3Acontrolplane/);
  await expect(rows(page)).toHaveCount(25);
  expect(w.problems).toEqual([]);
});

test("the changes never show a digest", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  // Every digest the pages below could show: every change of the fleet
  // (the cluster's changes are among them).
  const hexes = await digestsOf(request, `${DEMO}${api}/changes`);
  expect(hexes.length).toBeGreaterThan(0);

  for (const [path, title] of [
    [`/clusters/${cl}/changes`, "Changes"],
    ["/changes", "Changes"],
    ["/", "Fleet overview"],
  ] as const) {
    await page.goto(DEMO + path);
    await settled(page, title);
    noDigestIn(await page.content(), hexes, path);
  }
  expect(w.problems).toEqual([]);
});

test("a cluster's pages switch with the digits, and the attachment page gives the detach command", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "stg-us-data");
  await page.goto(`${DEMO}/clusters/${cl}`);
  await expect(page.locator("main")).toContainText("Failing");
  await expect(page.locator("main")).toContainText("Check it from a terminal");
  await page.keyboard.press("2");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/machines`);
  await expect(rows(page).first()).toContainText("stg-us-data-cp-1");
  // stg-us-data observes: no apply requests in its tree, so Attachment is the eighth.
  await page.keyboard.press("8");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/attachment`);
  // No dry run in the page: Detach opens the one detach wizard, whose commands take the owner's own credentials.
  await expect(page.getByRole("table", { name: "What attach created" })).toContainText("minosd-system/minosd-agent");
  await expect(page.getByRole("table", { name: "Join tokens" })).toContainText("used");
  await expect(page.getByRole("link", { name: "Detach stg-us-data…" })).toHaveAttribute("href", `/clusters?wizard=remove&cluster=${cl}`);
  await page.keyboard.press("5");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/changes`);
  // The page's own keys are set when its frame is drawn.
  await expect(page.locator("main .crumbs")).toContainText("Changes");
  await page.keyboard.press("[");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/history`);
  await expect(page.locator("nav[aria-label='Cluster sections'] a[aria-current='page']")).toHaveText("Activity");
  expect(w.problems).toEqual([]);
});

test("a machine's row menu opens from the keyboard and by the mouse, goes where it says and copies the exact text", async ({ page, request }) => {
  const w = watch(page, DEMO);
  // What the page puts on the clipboard, without the browser's permission.
  await page.addInitScript(() => {
    const kept: string[] = [];
    (window as unknown as { copied: string[] }).copied = kept;
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: async (t: string) => void kept.push(t) } });
  });
  const cl = await clusterId(request, DEMO, "stg-us-data");
  const first = await json<{ items: { id: string; hostname: string; addresses: string[] }[] }>(request, `${DEMO}${api}/clusters/${cl}/machines?pageSize=1&sort=hostname`);
  const m = first.items[0];
  expect(m).toBeTruthy();
  const ip = /^[0-9.]+$|:/;
  const addr = ip.test(m?.hostname ?? "") ? m?.hostname : m?.addresses.find((a) => ip.test(a));
  expect(addr, "the first machine has an address").toBeTruthy();
  await page.goto(`${DEMO}/clusters/${cl}/machines`);
  await expect(rows(page).first()).toContainText(m?.hostname ?? "");
  const before = await rows(page).first().boundingBox();
  // From the keyboard: j chooses the row, Shift F10 opens its menu on its first item.
  await page.keyboard.press("j");
  await page.keyboard.press("Shift+F10");
  const menu = page.locator(".menu:popover-open");
  await expect(menu).toHaveCount(1);
  await expect(menu.getByRole("link", { name: "Open" })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(menu.getByRole("link", { name: "Patch this machine" })).toBeFocused();
  // The arrows moved in the menu, not the list's chosen row.
  await expect(rows(page).first()).toHaveAttribute("aria-current", "true");
  expect(await rows(page).first().boundingBox()).toEqual(before);
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  // By the mouse: the copies, then the links.
  const kebab = rows(page).first().getByRole("button", { name: `Actions for ${m?.hostname}` });
  await kebab.click();
  await page.locator(".menu:popover-open").getByRole("button", { name: "Copy address" }).click();
  await expect(page.locator(".menu:popover-open")).toHaveCount(0);
  await kebab.click();
  await page.locator(".menu:popover-open").getByRole("button", { name: "Copy talosctl command" }).click();
  expect(await page.evaluate(() => (window as unknown as { copied: string[] }).copied)).toEqual([addr, `talosctl -n ${addr} version`]);
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/machines`);
  await kebab.click();
  await page.locator(".menu:popover-open").getByRole("link", { name: "Changes in Activity" }).click();
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/history`);
  await page.goBack();
  await kebab.click();
  await page.locator(".menu:popover-open").getByRole("link", { name: "Patch this machine" }).click();
  await expect(page).toHaveURL(`${DEMO}/machines/${m?.id}/patches?patch`);
  expect(w.problems).toEqual([]);
});

test("the changes timeline says where its record starts", async ({ page }) => {
  const w = watch(page, DEMO);
  const asked = page.waitForRequest((r) => r.url().includes(`${api}/changes?`) && r.url().includes("clusterId="));
  await page.goto(`${DEMO}/changes?q=${encodeURIComponent("cluster:dev-eu-core")}`);
  await asked;
  await expect(page.locator("main .pdesc")).toContainText("in dev-eu-core");
  await expect(rows(page)).toHaveCount(7);
  await expect(page.locator("main tr.end")).toContainText("Start of the record");
  await expect(page.locator("main tr.end")).toContainText("first joined at");
  // An unknown cluster is said, not sent.
  await page.goto(`${DEMO}/changes?q=${encodeURIComponent("cluster:no-such-cluster")}`);
  await expect(page.locator("main .ferr")).toContainText("no cluster is named no-such-cluster");
  expect(w.problems).toEqual([]);
});

test("an address under a screen that names nothing shows 'not found'", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  for (const path of ["/access/nonsense", `/clusters/${cl}/nonsense`, "/nonsense"]) {
    await page.goto(DEMO + path);
    await expect(page.locator("main h1"), path).toHaveText("Not found");
    await expect(page.locator("main a[aria-current='page']"), path).toHaveCount(0);
  }
  // An address outside every screen gets the page with the status 404 (the
  // hub's handler of the interface, package web); one under a screen gets
  // 200, since only the interface knows its ids.
  expect(w.problems).toEqual([`HTTP 404: ${DEMO}/nonsense`, "console error: Failed to load resource: the server responded with a status of 404 (Not Found)"]);
});

test("the palette finds a machine by its hostname through the API", async ({ page }) => {
  const w = watch(page, DEMO);
  await page.goto(DEMO + "/");
  await expect(page.locator("#att tbody tr").first()).toBeVisible();
  const asked = page.waitForRequest((r) => r.url().includes(`${api}/machines?`) && r.url().includes("hostname=prod-eu-core-cp-1"));
  await page.keyboard.press("Control+k");
  await page.keyboard.type("prod-eu-core-cp-1");
  await asked;
  const palette = page.getByRole("dialog", { name: "Search and commands" });
  await expect(palette.getByRole("menuitem", { name: /^prod-eu-core-cp-1/ })).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/machines\/mc-/);
  await expect(page.locator("main h1")).toHaveText("prod-eu-core-cp-1");
  expect(w.problems).toEqual([]);
});

// The tests below change the hub, on a server of their own.

test("adding a cluster: the wizard gives one line with a one-time link inside, ticks what the hub sees, and says Connected", async ({ page, request }) => {
  const w = watch(page, WRITE);
  await page.goto(WRITE + "/clusters");
  await expect(rows(page).first()).toBeVisible();
  // n opens the panel with the focus in Name; Enter is Next. The Talos version is above it.
  await page.keyboard.press("n");
  const panel = page.getByRole("dialog", { name: "Attach a cluster" });
  await expect(panel.getByLabel("Name", { exact: true })).toBeFocused();
  await expect(panel.getByRole("radiogroup", { name: "Talos version of the cluster" })).toBeVisible();
  await page.keyboard.type("e2e-add");
  await panel.getByLabel("Labels").fill("env=test");
  await panel.getByLabel("Labels").press("Enter");
  await expect(panel).toContainText("Link unused");
  // The focus is on the line's Copy: one line, the link inside, the hub pinned.
  await expect(panel.getByRole("button", { name: "Copy the line" })).toBeFocused();
  const line = (await panel.getByRole("group", { name: "the line", exact: true }).locator("pre").textContent()) ?? "";
  expect(line).toMatch(/^sh -c "\$\(curl -fsSL /);
  // minosctl with flags is one fold away, for scripts, with the link apart: not on its command line.
  await panel.getByText("minosctl with flags, for scripts").click();
  const link = (await panel.getByRole("group", { name: "the link", exact: true }).locator("pre").textContent()) ?? "";
  const url = /^https:\/\/[^\s']+\/attach\/([^\s']+)$/.exec(link);
  expect(url, link).toBeTruthy();
  expect(line).toContain(`attach '${link}' --pin 'sha256//`);
  const value = url?.[1] ?? "";
  await panel.getByLabel("Kubeconfig", { exact: true }).fill("~/e2e-add/kubeconfig");
  const cmd = panel.getByRole("group", { name: "the command", exact: true }).locator("pre");
  await expect(cmd).toContainText("--kubeconfig ~/e2e-add/kubeconfig --kube-context KUBE_CONTEXT");
  await expect(cmd).toContainText("--talosconfig TALOSCONFIG_FILE --talos-context TALOS_CONTEXT");
  const text = (await cmd.textContent()) ?? "";
  expect(text).toContain("minosctl attach --link - ");
  expect(text).not.toContain(link);
  expect(text).toContain("--pin 'sha256//");
  expect(text).toContain(`--cluster-id ${await clusterId(request, WRITE, "e2e-add")} `);
  // No talosctl and no kubectl in the panel: the way by hand is in the documentation.
  await expect(panel.locator("pre[data-cmd]")).toHaveCount(3);
  // The panel passes axe in this state; the list behind it stays in sight.
  const axe = await new AxeBuilder({ page }).include("dialog").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(axe.violations.map((v) => v.id)).toEqual([]);
  await expect(page.locator("main h1")).toBeVisible();
  // A click outside does not close a panel whose link nothing has fetched: its foot says why.
  await page.mouse.click(300, 500);
  await expect(panel).toBeVisible();
  await expect(panel.locator("p.keep")).toHaveText("The link is unused: close with ✕ to end it.");

  // Something fetches the link without a claim, as minosctl with flags does (the development
  // server stands in for it); then the agent joins.
  expect((await request.post(`${WRITE}/dev/attach/${value}`)).status()).toBe(204);
  await expect(panel).toContainText("Waiting for the agent…", { timeout: 10_000 });
  const step = (name: string) => panel.locator("ol.vst > li", { hasText: name });
  await expect(step("Your yes in the terminal")).toHaveClass(/done/);
  await expect(step("Talos access switched on")).not.toHaveClass(/done/);
  await expect(step("Agent connected")).not.toHaveClass(/done/);
  expect((await request.post(`${WRITE}/dev/attach/${value}`)).status()).toBe(404);
  const id = await clusterId(request, WRITE, "e2e-add");
  expect((await request.post(`${WRITE}/dev/clusters/${id}/enrol`)).status()).toBe(204);
  const ok = panel.getByText("Connected ✓");
  await expect(ok).toBeVisible({ timeout: 10_000 });
  for (const name of ["Link claimed by a run", "Cluster checked", "Your yes in the terminal", "Talos access switched on", "Agent connected", "Mode"]) await expect(step(name)).toHaveClass(/done/);
  // Green: the colour of its state, Healthy, in the list behind.
  const row = rows(page).filter({ hasText: "e2e-add" });
  await expect(row).toContainText("Healthy");
  expect(await ok.evaluate((e) => getComputedStyle(e).color)).toBe(await row.locator(".s.ok").first().evaluate((e) => getComputedStyle(e).color));

  // The line is gone with the link's use; a click outside closes the panel, and the link's address is nowhere any more.
  await expect(panel.locator("p.keep")).toHaveText("");
  await page.mouse.click(300, 500);
  await expect(panel).toBeHidden();
  await notKept(page, value);
  // The fields typed are kept for the cluster; the link is not.
  expect(await page.evaluate((k) => localStorage.getItem(k), `minosd.kubeconfig.${id}`)).toBe("~/e2e-add/kubeconfig");
  const listed = await request.get(`${WRITE}${api}/clusters/${id}/attach-links`);
  expect(await listed.text()).not.toContain(value);
  expect(w.problems).toEqual([]);
});

test("a hub token is shown once when issued, and can be revoked", async ({ page, request }) => {
  const w = watch(page, WRITE);
  await page.goto(WRITE + "/access/tokens");
  await page.getByLabel("For", { exact: true }).fill("e2e laptop");
  await page.getByRole("form", { name: "Create a token" }).getByLabel("Role", { exact: true }).selectOption("operator");
  await page.getByRole("button", { name: "Create a token" }).click();
  const dialog = page.getByRole("alertdialog", { name: "Token: e2e laptop" });
  const secret = (await dialog.locator("[data-secret]").textContent()) ?? "";
  expect(secret).toMatch(/^minosd_token_/);
  // The focus starts on Copy; neither Esc nor Enter closes a value that cannot be shown again.
  await expect(dialog.getByRole("button", { name: "Copy" })).toBeFocused();
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Enter");
  await expect(dialog).toBeVisible();
  await expect(dialog.locator("[data-secret]")).toHaveText(secret);
  await dialog.getByRole("button", { name: "I have copied it" }).click();
  await expect(dialog).toBeHidden();
  await notKept(page, secret);
  const listed = await request.get(`${WRITE}${api}/tokens`);
  expect(await listed.text()).not.toContain(secret);

  const row = rows(page).filter({ hasText: "e2e laptop" });
  await expect(row).toContainText("operator");
  // The confirmation names the token by more than its description, which may repeat.
  const tokens = await json<{ items: { id: string; description: string }[] }>(request, `${WRITE}${api}/tokens`);
  const tokenId = tokens.items.find((t) => t.description === "e2e laptop")?.id ?? "";
  expect(tokenId).toBeTruthy();
  await row.getByRole("button", { name: /Revoke/ }).click();
  const confirm = page.getByRole("alertdialog", { name: "Revoke the token?" });
  await expect(confirm).toContainText(tokenId);
  await expect(confirm).toContainText("operator");
  await confirm.getByRole("button", { name: "Revoke the token" }).click();
  await expect(row).toHaveCount(0);
  await page.goto(WRITE + "/access/audit");
  // A success shows its HTTP status alone; denied and failed say so beside it.
  const entry = rows(page).filter({ hasText: "deleteToken" }).first();
  await expect(entry.locator("td").nth(4)).toHaveText(/^2\d\d$/);
  expect(w.problems).toEqual([]);
});

/** A cluster of the write server with an agent joined, through the development server's own paths. */
async function joined(request: APIRequestContext, name: string): Promise<string> {
  const res = await request.post(`${WRITE}${api}/clusters`, { data: { name } });
  expect(res.status()).toBe(201);
  const id = ((await res.json()) as { id: string }).id;
  expect((await request.post(`${WRITE}/dev/clusters/${id}/enrol`)).status()).toBe(204);
  return id;
}

test("removing a cluster: one minosctl detach command, the goodbye, then removal from the hub", async ({ page, request }) => {
  const w = watch(page, WRITE);
  const id = await joined(request, "e2e-remove");
  await page.goto(`${WRITE}/clusters/${id}`);
  await page.getByRole("button", { name: "Actions for e2e-remove" }).click();
  await page.getByRole("link", { name: "Remove…" }).click();
  await expect(page).toHaveURL(`${WRITE}/clusters?wizard=remove&cluster=${id}`);
  const panel = page.getByRole("dialog", { name: "Remove e2e-remove" });
  const cmd = panel.getByRole("group", { name: "the command", exact: true }).locator("pre");
  await expect(panel.getByRole("button", { name: "Copy the command" })).toBeFocused();
  await expect(cmd).toHaveText(`minosctl detach --cluster-id ${id} \\\n  --kubeconfig KUBECONFIG_FILE --kube-context KUBE_CONTEXT \\\n  --talosconfig TALOSCONFIG_FILE --talos-context TALOS_CONTEXT`);
  await panel.getByLabel("Kube context").fill("admin@e2e");
  await expect(cmd).toContainText("--kube-context admin@e2e \\");
  await expect(panel.locator("pre[data-cmd]")).toHaveCount(1);
  const remove = panel.getByRole("button", { name: "Remove from the hub" });
  await expect(remove).toBeDisabled();
  await expect(panel).toContainText("Waiting for the goodbye…");

  // The agent says goodbye: the button is offered.
  expect((await request.post(`${WRITE}/dev/clusters/${id}/goodbye`)).status()).toBe(204);
  await expect(panel).toContainText("The agent disconnected ✓", { timeout: 10_000 });
  await expect(rows(page).filter({ hasText: "e2e-remove" })).toContainText("Detached");
  await expect(panel.getByText("The agent disconnected ✓")).toBeInViewport();
  await expect(remove).toBeEnabled();
  await expect(remove).not.toBeFocused();
  await remove.click();
  await expect(panel).toBeHidden();
  await expect(page.locator("main")).toContainText("e2e-remove removed from the hub.");
  await expect(page).toHaveURL(`${WRITE}/clusters`);
  expect((await request.get(`${WRITE}${api}/clusters/${id}`)).status()).toBe(404);
  expect(w.problems).toEqual([]);
});

test("the clusters list's State column holds its longest state word whole", async ({ page }) => {
  await page.goto(DEMO + "/clusters");
  await expect(rows(page).first()).toBeVisible();
  // The in-memory server cannot make every state: the longest word is written into a cell of that column.
  const fits = await page.evaluate(() => {
    const table = document.querySelector("main table") as HTMLTableElement;
    const col = [...table.querySelectorAll("thead th")].findIndex((th) => th.textContent?.trim() === "State");
    const cell = table.querySelector("tbody tr[data-index]")?.querySelectorAll("td")[col];
    const word = cell?.querySelector(".st");
    if (!cell || !word) return "no State cell";
    word.lastChild!.textContent = "Waiting for an agent";
    return cell.scrollWidth <= cell.clientWidth ? "fits" : `cut: ${cell.scrollWidth} > ${cell.clientWidth}`;
  });
  expect(fits).toBe("fits");
});

test("a word of the filter finds any part of a row, and Clear brings the list back", async ({ page }) => {
  const w = watch(page, DEMO);
  await page.goto(`${DEMO}/clusters`);
  await expect(rows(page).first()).toBeVisible();
  const field = page.getByRole("textbox", { name: "Filter clusters" });
  const searched = page.waitForRequest((r) => r.url().includes(`${api}/clusters?`) && r.url().includes("q=EU-GW"));
  await field.fill("EU-GW");
  await searched;
  await expect(rows(page)).toHaveCount(1);
  await expect(rows(page).first()).toContainText("prod-eu-gw");
  await field.fill("no-such-part");
  await expect(page.getByText('No clusters match "no-such-part".')).toBeVisible();
  await page.getByRole("button", { name: "Clear" }).click();
  await expect(page).not.toHaveURL(/q=/);
  await expect(field).toHaveValue("");
  // The list is read again after Clear: wait for it rather than count at once.
  await expect.poll(() => rows(page).count()).toBeGreaterThan(1);
  expect(w.problems).toEqual([]);
});

test("removing a cluster that is gone needs its name typed again", async ({ page, request }) => {
  const w = watch(page, WRITE);
  const id = await joined(request, "e2e-gone");
  await page.goto(`${WRITE}/clusters?q=e2e-gone`);
  await rows(page).first().getByRole("button", { name: "Actions for e2e-gone" }).click();
  await page.getByRole("button", { name: "Remove…" }).click();
  const panel = page.getByRole("dialog", { name: "Remove e2e-gone" });
  await panel.getByRole("button", { name: "The cluster is gone?" }).click();
  const remove = panel.getByRole("button", { name: "Remove from the hub" });
  await expect(remove).toBeDisabled();
  await expect(panel.getByLabel(/to confirm/)).toBeFocused();
  await page.keyboard.type("e2e-gon");
  await page.keyboard.press("Enter");
  await expect(remove).toBeDisabled();
  expect((await request.get(`${WRITE}${api}/clusters/${id}`)).status()).toBe(200);
  await page.keyboard.type("e");
  await remove.click();
  await expect(panel).toBeHidden();
  expect((await request.get(`${WRITE}${api}/clusters/${id}`)).status()).toBe(404);
  expect(w.problems).toEqual([]);
});

test("the old address of attach opens the clusters", async ({ page }) => {
  await page.goto(DEMO + "/attach");
  await expect(page).toHaveURL(DEMO + "/clusters");
  await expect(page.locator("main h1")).toHaveText("Clusters");
  await expect(page.locator("nav[aria-label='Sections']")).not.toContainText("Attach");
});

test("a group is added to a card from the keyboard, shown there, and removed after a question", async ({ page, request }) => {
  const w = watch(page, WRITE);
  await page.goto(WRITE + "/access/bindings");
  const card = page.getByRole("region", { name: "viewer on all clusters" });
  await expect(card).toBeVisible();
  await card.focus();
  await page.keyboard.press("g");
  const field = card.getByRole("combobox", { name: "Group, as the provider sends it" });
  await expect(field).toBeFocused();
  await field.fill("e2e-group");
  // Never seen at a sign-in: a warning, not a refusal.
  await expect(card.getByText("No sign-in has sent this group.", { exact: false })).toBeVisible();
  await page.keyboard.press("Enter");
  const line = card.locator("li", { hasText: "e2e-group" });
  await expect(line).toContainText("not seen");
  const listed = await json<{ items: { id: string; subject: { id: string } }[] }>(request, `${WRITE}${api}/role-bindings?subjectId=e2e-group`);
  expect(listed.items).toHaveLength(1);
  await line.getByRole("button", { name: "Remove e2e-group's viewer" }).click();
  const confirm = page.getByRole("alertdialog", { name: "Remove e2e-group's viewer?" });
  await confirm.getByRole("button", { name: "Remove access" }).click();
  await expect(line).toHaveCount(0);
  expect(w.problems).toEqual([]);
});

test("Enter in the cluster search or a radio of the form that gives access does not send it", async ({ page, request }) => {
  const w = watch(page, WRITE);
  // Only this test's own bindings are counted: other tests change the
  // write server's bindings at the same time.
  const ours = async () =>
    (await json<{ items: { subject: { id: string } }[] }>(request, `${WRITE}${api}/role-bindings?pageSize=200`)).items.filter(
      (b) => b.subject.id === "e2e-enter",
    ).length;
  const before = await ours();
  await page.goto(WRITE + "/access/bindings");
  await page.getByRole("button", { name: /^Add access/ }).click();
  const form = page.getByRole("form", { name: "Give access" });
  await form.getByRole("combobox", { name: "Group, as the provider sends it" }).fill("e2e-enter");
  await form.getByRole("radio", { name: "Chosen clusters" }).check();
  const find = form.getByRole("combobox", { name: "Find a cluster" });
  await find.fill("prod");
  // The server's search answers first.
  await expect(form.getByRole("option").first()).toBeVisible();
  // A cluster is chosen first (an arrow, then Enter takes it), so that an
  // implicit submission from the search would create a binding instead of
  // being refused as incomplete.
  await find.press("ArrowDown");
  await find.press("Enter");
  await expect(form.locator(".chips .tag")).toHaveCount(1);
  await find.press("Enter");
  await form.getByRole("radio", { name: "Chosen clusters" }).press("Enter");
  await form.getByRole("radio", { name: /^operator/ }).press("Enter");
  await expect(form).toBeVisible();
  expect(await ours()).toBe(before);
  // From the name field, Enter sends it.
  await form.getByRole("combobox", { name: "Group, as the provider sends it" }).press("Enter");
  await expect(form).toBeHidden();
  expect(await ours()).toBe(before + 1);
  expect(w.problems).toEqual([]);
});

test("a cluster's intent: rows by path from the keyboard, the nodes that differ open, and the machine's block", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  await page.goto(`${DEMO}/clusters/${cl}`);
  // One item in Needs attention, linking to the tab: two of its nodes cannot take the intent.
  await expect(page.locator("main")).toContainText("Configuration invalid");
  await page.keyboard.press("3");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/intent`);
  // The band that says how the version stands on the machines.
  const band = page.locator("main .alert").filter({ hasText: "is invalid on" });
  await expect(band).toContainText(/Version \d+ is invalid on 2 of 24 machines\./);
  await expect(band).toContainText("1 differs");
  await expect(band).toContainText("1 not compared");
  // Only the paths that differ or are invalid first, the rest (matching or not compared) folded; All lists the text's five paths and one of each demo layer (prod-us-gw has two).
  const rows = page.locator("main .paths details.pr");
  await expect(rows).toHaveCount(4);
  await expect(page.locator("main .paths .more")).toContainText("3 paths");
  await page.getByRole("button", { name: "All", exact: true }).click();
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/intent?paths=all`);
  await expect(rows).toHaveCount(7);
  // Each part says how its paths stand on the machines it reaches: the workers' layer differs on one, the machine's own matches.
  // The parts are the Settings view's; the page opened on Differences, since machines differ.
  await page.getByRole("navigation", { name: "Configuration views" }).getByRole("link", { name: "Settings" }).click();
  const partLines = page.locator("main .parts .lst");
  await expect(partLines).toHaveCount(3);
  await expect(partLines.nth(1)).toContainText("differs on 1");
  await expect(partLines.nth(1)).toContainText(/first differs: machine\.sysctls\."?vm\.max_map_count/);
  await expect(partLines.nth(2)).toHaveText("matches on 1");
  await page.getByRole("navigation", { name: "Configuration views" }).getByRole("link", { name: /^Differences/ }).click();
  const nameservers = rows.filter({ hasText: "machine.network.nameservers" });
  await expect(nameservers).toHaveAttribute("open", "");
  await expect(nameservers.locator(".in")).toContainText("prod-us-gw-w-007, prod-us-gw-w-019");
  // The invalid row is open from the start, so its message shows under the path; the keyboard closes and opens it.
  const kubelet = page.locator("main .paths details.docg", { hasText: "KubeletConfig" }).locator("details.pr");
  await expect(kubelet).toHaveAttribute("open", "");
  await page.keyboard.press("j");
  for (let i = 0; i < 12 && !(await kubelet.locator("summary").evaluate((e) => e === document.activeElement)); i++) {
    await page.keyboard.press("j");
  }
  await expect(kubelet.locator("summary")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(kubelet).not.toHaveAttribute("open", "");
  await page.keyboard.press("Enter");
  await expect(kubelet).toHaveAttribute("open", "");
  await expect(kubelet.locator(".msg")).toContainText("the patched configuration fails Talos validation at extraArgs");
  // The node's page carries its own report.
  await kubelet.getByRole("link", { name: "prod-us-gw-w-019" }).click();
  const block = page.getByRole("table", { name: "Paths on this machine" });
  await expect(block).toContainText("machine.network.nameservers");
  await expect(block).toContainText("fails Talos validation at extraArgs");
  // E opens the edit mode from the tab, Esc leaves it.
  await page.goto(`${DEMO}/clusters/${cl}/intent`);
  await expect(rows).toHaveCount(4);
  await page.keyboard.press("e");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/intent/edit`);
  const area = page.getByRole("textbox", { name: "Patches, YAML" });
  await expect(area).toContainText("# Every node of prod-us-gw");
  // The first Esc leaves the field the screen put the focus in; the second leaves the screen.
  await expect(area).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(area).not.toBeFocused();
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/intent/edit`);
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/intent`);
  expect(w.problems).toEqual([]);
});

/**
 * Empties the YAML editor with its own commands. Playwright's fill over a
 * text replaces it the browser's way, which writes a style attribute the
 * policy refuses (the editor draws the line again at once).
 */
async function clear(area: Locator) {
  await area.focus();
  await area.press("ControlOrMeta+a");
  await area.press("Backspace");
}

// The YAML editor in a browser: its styles mounted under the page's nonce
// (no report of the policy), YAML in colour, and in an intent of the whole
// form a value the machine keeps as a badge that no edit cuts, its whole
// line deleted and brought back. The in-memory hub makes no intent of the
// whole form (that takes an import from an agent): the read is given one.
test("the YAML editor colours the text and keeps a kept value whole", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  const whole = "machine:\n  token: !kept\n  type: worker\n";
  await page.route(
    (url) => url.pathname === `${api}/clusters/${cl}/intent`,
    async (route) => {
      const r = await route.fetch();
      await route.fulfill({ response: r, json: { ...(await r.json()), form: "whole", patches: whole, machineIds: [] } });
    },
  );
  await page.route(
    (url) => url.pathname.startsWith(`${api}/clusters/${cl}/intent/machines/`) && url.pathname.endsWith("/rendering"),
    (route) => route.fulfill({ json: { machineId: "m", version: 1, text: "", fields: [], labelLayerIds: [] } }),
  );
  await page.goto(`${DEMO}/clusters/${cl}/intent/edit`);
  const area = page.getByRole("textbox", { name: "Configuration, YAML" });
  await expect(area).toBeFocused();
  // The editor's own styles apply: its gutters are laid out as it says.
  await expect(page.locator(".cm-gutters")).toHaveCSS("display", "flex");
  const key = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--y-key").trim());
  const rgb = `rgb(${[1, 3, 5].map((i) => parseInt(key.slice(i, i + 2), 16)).join(", ")})`;
  await expect(page.locator(".cm-line span", { hasText: /^machine$/ })).toHaveCSS("color", rgb);
  const badge = page.locator(".cm-kept");
  await expect(badge).toHaveText("🔒 kept on the machine");
  const text = () => area.evaluate((el) => [...el.querySelectorAll(".cm-line")].map((l) => l.textContent).join("\n"));
  const kept = "machine:\n  token: 🔒 kept on the machine\n  type: worker\n";
  await expect.poll(text).toBe(kept);
  // At the end of its line: Backspace would take the token, a key would glue to it.
  await badge.click();
  await page.keyboard.press("End");
  await page.keyboard.press("Backspace");
  await page.keyboard.type("x");
  await expect(page.getByText("The value stays on the machine")).toBeVisible();
  await expect.poll(text).toBe(kept);
  // Its whole line goes, and undo brings it back.
  await page.keyboard.press("Home");
  await page.keyboard.press("Home");
  await page.keyboard.press("Shift+End");
  await page.keyboard.press("Backspace");
  await expect(badge).toHaveCount(0);
  await page.keyboard.press("ControlOrMeta+z");
  await expect(badge).toHaveCount(1);
  // A person selects everything and types over it: the editor, not the browser, changes the text.
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("a: 1");
  await expect.poll(text).toBe("a: 1");
  expect(w.problems).toEqual([]);
});

test("in the patches form the token is the hub's to refuse: no badge, no guard", async ({ page, request }) => {
  const w = watch(page, WRITE, { allow: [422] });
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  await page.goto(`${WRITE}/clusters/${cl}/intent/edit`);
  const area = page.getByRole("textbox", { name: "Patches, YAML" });
  await clear(area);
  await area.fill("machine:\n  token: !kept");
  await expect(page.locator(".cm-line").nth(1)).toHaveText("  token: !kept");
  await expect(page.locator(".cm-kept")).toHaveCount(0);
  await page.keyboard.press("Backspace");
  await expect(page.locator(".cm-line").nth(1)).toHaveText("  token: !kep");
  expect(w.problems).toEqual([]);
});

// Completion of Talos fields: the fields of the cluster's line are read at
// the first completion, not when the editor opens; a key comes with its
// colon, a value from the schema's list.
test("the editor completes Talos fields from the hub's read of the cluster's line", async ({ page, request }) => {
  const w = watch(page, WRITE, { allow: [422] });
  const cl = await clusterId(request, WRITE, "sandbox-a");
  const reads: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/talos-lines/")) {
      reads.push(new URL(r.url()).pathname);
    }
  });
  await page.goto(`${WRITE}/clusters/${cl}/intent/edit`);
  const area = page.getByRole("textbox", { name: "Settings, YAML" });
  await expect(area).toBeFocused();
  expect(reads).toEqual([]);
  await clear(area);
  await page.keyboard.type("mach");
  const list = page.getByRole("listbox");
  // CodeMirror takes a key for its list only 75 ms after the list opened
  // (interactionDelay): an Enter sooner goes to the text as a new line.
  const take = async (name: RegExp) => {
    await expect(list.getByRole("option", { name })).toBeVisible();
    await page.waitForTimeout(150);
    await page.keyboard.press("Enter");
  };
  await take(/^machine/);
  expect(reads).toEqual([expect.stringMatching(/\/talos-lines\/1\.\d+\/fields$/)]);
  // The next Enter is a new line only once the list has closed: pressed
  // while it is open, it would take an option instead.
  await expect(list).toBeHidden();
  await page.keyboard.press("Enter");
  await page.keyboard.type("ty");
  await take(/^type/);
  // The value is typed only once the key is in and the list has closed:
  // typed while the key's option is still being taken, it would not open
  // the values' list (seen on CI, 2026-12-18).
  await expect(list).toBeHidden();
  await expect(page.locator(".cm-line").nth(1)).toHaveText(/^\s+type:\s*$/);
  await page.keyboard.type("w");
  await take(/^worker/);
  await expect(page.locator(".cm-line").nth(1)).toHaveText("  type: worker");
  expect(reads).toHaveLength(1);
  expect(w.problems).toEqual([]);
});

test("an intent is declared, refused by part with nothing of the text shown, saved, and deleted", async ({ page, request }) => {
  const w = watch(page, WRITE, { allow: [422] });
  const cl = await clusterId(request, WRITE, "sandbox-a");
  await page.goto(`${WRITE}/clusters/${cl}/intent`);
  await expect(page.getByRole("heading", { name: "No configuration yet" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Import from the cluster" })).toBeVisible();
  await page.getByRole("link", { name: "Write settings by hand" }).click();
  const area = page.getByRole("textbox", { name: "Settings, YAML" });
  await expect(area).toBeFocused();
  const secret = "c2VjcmV0LXZhbHVlLW5vdC1zaG93bg";
  await area.fill(`machine:\n  time:\n    servers: [time.example]\ncluster:\n  secretboxEncryptionSecret: ${secret}\n`);
  // Ctrl Enter reviews the draft; the save is the review's button.
  await page.keyboard.press("Control+Enter");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  const alert = page.getByRole("alert");
  await expect(alert).toContainText("Not saved.");
  const refused = page.getByRole("table", { name: "Refused parts" });
  await expect(refused).toContainText("5");
  await expect(refused).toContainText("cluster.secretboxEncryptionSecret");
  // The text is in the field; nowhere else on the page.
  const outside = await page.locator("main").evaluate((m) => {
    const copy = m.cloneNode(true) as Element;
    copy.querySelectorAll(".cm-editor").forEach((t) => t.remove());
    return copy.textContent ?? "";
  });
  expect(outside.includes(secret)).toBe(false);
  expect(outside).toContain("cluster.secretboxEncryptionSecret");
  expect((await request.get(`${WRITE}${api}/clusters/${cl}/intent`)).status()).toBe(404);
  await clear(area);
  await area.fill("machine:\n  time:\n    servers: [time.example]\n");
  await page.getByRole("button", { name: /^Review/ }).click();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page).toHaveURL(`${WRITE}/clusters/${cl}/intent`);
  // A start by hand covers no machine until their settings are read.
  await expect(page.getByRole("link", { name: "Read the machines…" })).toHaveAttribute("href", `/clusters/${cl}/intent/config-import?add=all`);
  // Not compared yet, so not a difference: folded, one click away.
  // Nothing differs yet: the page opens on Settings, and the paths are under Differences.
  await page.getByRole("navigation", { name: "Configuration views" }).getByRole("link", { name: /^Differences/ }).click();
  await page.getByRole("button", { name: "Show all" }).click();
  await expect(page.locator("main .paths details.pr")).toHaveCount(1);
  await expect(page.getByRole("table", { name: "Declared" })).toContainText("1,");
  await page.keyboard.press("e");
  await page.getByRole("button", { name: "Delete…" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Delete the intent" }).click();
  await expect(page.getByRole("heading", { name: "No configuration yet" })).toBeVisible();
  expect((await request.get(`${WRITE}${api}/clusters/${cl}/intent`)).status()).toBe(404);
  expect(w.problems).toEqual([]);
});

test("a row of actions keeps links and buttons apart on one line, and a diff's added line in a dialog is as tall as the others", async ({ page, request }) => {
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  await page.goto(`${WRITE}/clusters/${cl}/intent`);
  await expect(page.getByRole("button", { name: "Add a patch…" })).toBeVisible();
  const items = await page.getByRole("button", { name: "Add a patch…" }).locator("xpath=../*").evaluateAll((es) => es.map((e) => e.getBoundingClientRect().toJSON() as DOMRect));
  expect(items.length).toBeGreaterThanOrEqual(3);
  for (let i = 1; i < items.length; i++) {
    const [a, b] = [items[i - 1] as DOMRect, items[i] as DOMRect];
    expect(b.left - a.right, `gap after item ${i}`).toBeGreaterThanOrEqual(6);
    expect(Math.abs(b.top - a.top), `item ${i + 1} on the line of item ${i}`).toBeLessThanOrEqual(1);
  }
  // The Apply preview's diff sits in a dialog, where an access form's add block also lives: the page's own styles, one row of each kind.
  const h = await page.evaluate(() => {
    const dlg = document.createElement("div");
    dlg.className = "dlg";
    const src = document.createElement("div");
    src.className = "src";
    for (const [cls, no, mk, text] of [["", "1", "", "a: 1"], ["add", "2", "+", "b: 2"], ["del", "3", "−", "c: 3"]] as const) {
      const row = document.createElement("div");
      if (cls) row.className = cls;
      for (const [c, t] of [["no", no], ["mk", mk], ["", text]] as const) {
        const s = document.createElement("span");
        if (c) s.className = c;
        s.textContent = t;
        row.append(s);
      }
      src.append(row);
    }
    dlg.append(src);
    document.body.append(dlg);
    const [ctx, add, del] = [...dlg.querySelectorAll(".src > div")].map((e) => e.getBoundingClientRect());
    const out = { ctx: ctx?.height ?? 0, add: add?.height ?? 0, del: del?.height ?? 0, noCtx: ctx?.left ?? 0, noAdd: add?.left ?? 0 };
    dlg.remove();
    return out;
  });
  expect(h.add).toBeCloseTo(h.ctx, 0);
  expect(h.del).toBeCloseTo(h.ctx, 0);
  expect(h.noAdd).toBeCloseTo(h.noCtx, 0);
});

test("a cluster's intent fits a phone: no sideways scroll at 360 px", async ({ page, request }) => {
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  await page.setViewportSize({ width: 360, height: 800 });
  await page.goto(`${DEMO}/clusters/${cl}/intent?paths=all`);
  await expect(page.locator("main .paths details.pr")).toHaveCount(7);
  const wide = await page.evaluate(() =>
    [...document.querySelectorAll("main .paths summary, main .paths .hdr")].filter((e) => e.scrollWidth > e.clientWidth + 1 || e.getBoundingClientRect().right > window.innerWidth).length,
  );
  expect(wide).toBe(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
});

test("applying the intent: the confirmation from the keyboard, a request followed live to a failed end, a refusal in one line, and a cancel", async ({ page, request }) => {
  test.setTimeout(60_000);
  const w = watch(page, WRITE, { allow: [409] });
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  const version = (await json<{ version: number }>(request, `${WRITE}${api}/clusters/${cl}/intent`)).version;
  const step = async (s: string) => expect((await request.post(`${WRITE}/dev/clusters/${cl}/apply/${s}`)).status()).toBe(204);
  await page.goto(`${WRITE}/clusters/${cl}/intent`);
  const declared = page.getByRole("table", { name: "Declared" });
  await expect(declared).toContainText("on request");

  // a opens the confirmation, a dialog with the focus on its first choice; Esc closes it and gives the focus back.
  await page.keyboard.press("a");
  const confirm = page.getByRole("heading", { name: `Apply version ${version}?` });
  const all = page.getByRole("radio", { name: "All machines" });
  await expect(confirm).toBeVisible();
  await expect(all).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(confirm).toHaveCount(0);
  await expect(page.getByRole("button", { name: `Apply version ${version} to 24 machines…` })).toBeFocused();

  // The main path: a, past the choice of machines (All machines, the default), Tab past workers at once (1, the
  // default) and Back, Tab, Enter; the request has its own address and the focus lands on Cancel.
  await page.keyboard.press("a");
  await expect(all).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("radio", { name: "1", exact: true })).toBeFocused();
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: `Apply version ${version} to 24 machines` })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/clusters/${cl}/intent/requests/[^/]+$`));
  const own = page.url();
  await expect(page.getByRole("button", { name: "Cancel" })).toBeFocused();
  const line = page.locator("main .stline");
  await expect(line).toContainText("Asked: waiting for the agent");
  // The agent's reports arrive over the one event stream: no reload.
  await step("take");
  await expect(line).toContainText("Taken by the agent");
  await step("run");
  await expect(line).toContainText(`Applying version ${version}`);
  // The top bar shows the run from the fleet's list, kept live by the same stream, and opens it.
  const running = page.locator("header.top").getByRole("link", { name: `1 running · v${version} on prod-us-gw` });
  await expect(running).toBeVisible();
  expect(await running.getAttribute("href")).toBe(new URL(own).pathname);
  // Beside it the search box is narrower, and its key is still inside its own frame.
  expect(await page.locator("header.top .gsearch kbd").evaluate((k) => k.scrollWidth - k.clientWidth)).toBeLessThanOrEqual(1);
  await expect(line).toContainText("1 of 24 confirmed");
  await expect(line).toContainText("under its try");
  const machines = page.getByRole("table", { name: "Machines, in the order the agent takes them" });
  await expect(machines.locator("tbody tr:not(.phase):not(.tlr)")).toHaveCount(24);
  await expect(machines.locator("tbody tr.now")).toContainText("Under Talos's try");
  await step("fail");
  await expect(line).toContainText("rolled back");
  await expect(running).toHaveCount(0);
  await expect(line).toContainText("1 confirmed, 1 rolled back, 22 not reached");
  await expect(page.locator("main .ap")).toContainText("What to do");
  await expect(page.locator("main .ap .todo pre")).toHaveText("kubectl --context KUBE_CONTEXT -n minosd-system get events --sort-by=.lastTimestamp | grep minosd-agent");
  await page.reload();
  await expect(page.locator("main .stline")).toContainText("1 confirmed, 1 rolled back, 22 not reached");
  expect(page.url()).toBe(own);

  // A refusal is one line naming the rule: another request was made meanwhile.
  // Apply again opens the confirmation on the Configuration page.
  await page.getByRole("button", { name: `Apply version ${version} again…` }).click();
  await expect(all).toBeFocused();
  expect((await request.post(`${WRITE}${api}/clusters/${cl}/apply-requests`, { data: { intentVersion: version } })).status()).toBe(201);
  await page.getByRole("button", { name: `Apply version ${version} to 24 machines` }).click();
  await expect(page.getByRole("alert")).toHaveText("Not applied. Another apply of this cluster is not finished. Open it");

  // Cancel is one click; the request ends canceled when the agent says it stopped.
  await page.getByRole("link", { name: "Open it" }).click();
  // Followed from the tab, the request takes its own address, so that it stays in view when it ends.
  await expect(page).toHaveURL(new RegExp(`/clusters/${cl}/intent/requests/[^/]+$`));
  expect(page.url()).not.toBe(own);
  await step("take");
  await expect(line).toContainText("Taken by the agent");
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(line).toContainText("Stopping");
  await expect(page.getByRole("button", { name: "Cancel" })).toHaveCount(0);
  await step("stop");
  await expect(line).toContainText("Canceled by");
  await expect(page.locator("main .ap .todo")).toContainText("1 machine keeps version");
  await page.goto(`${WRITE}/clusters/${cl}/intent/requests`);
  await expect(page.getByRole("table", { name: "Apply requests, newest first" }).locator("tbody tr").first()).toContainText("canceled");
  expect(w.problems).toEqual([]);
});

test("upgrading Talos: the wizard step by step from the keyboard to a request, followed live to a stop, with what it left", async ({ page, request }) => {
  test.setTimeout(60_000);
  const w = watch(page, WRITE);
  // A cluster of its own on the server of writes: its agent switched to manage, requests on, and it runs upgrades.
  const cl = await clusterId(request, WRITE, "prod-us-ml");
  expect((await request.post(`${WRITE}/dev/clusters/${cl}/mode/manage`)).status()).toBe(204);
  const c = await json<{ name: string; description?: string; labels: Record<string, string>; etag: string }>(request, `${WRITE}${api}/clusters/${cl}`);
  const put = await request.put(`${WRITE}${api}/clusters/${cl}`, { headers: { "If-Match": `"${c.etag}"` }, data: { name: c.name, description: c.description, labels: c.labels, apply: "onRequest" } });
  expect(put.status()).toBe(200);
  expect((await request.post(`${WRITE}/dev/clusters/${cl}/runs-upgrades`)).status()).toBe(204);
  const step = async (s: string) => expect((await request.post(`${WRITE}/dev/clusters/${cl}/upgrade/${s}`)).status()).toBe(204);

  await page.goto(`${WRITE}/clusters/${cl}/upgrades`);
  await settled(page, "Upgrades");
  await expect(page.locator("main")).toContainText("No upgrade yet.");
  await page.getByRole("link", { name: "Upgrade…" }).click();
  await expect(page).toHaveURL(`${WRITE}/clusters/${cl}/upgrades/new`);
  await expect(page.getByRole("radio", { name: /Talos/ })).toBeChecked();
  await expect(page.getByRole("radio", { name: /Kubernetes/ })).toBeEnabled();
  await page.getByRole("button", { name: "Next: version" }).click();

  // Each step's heading takes the focus; the version is chosen with the arrows, as a radio group is.
  await expect(page.getByRole("heading", { name: "Version" })).toBeFocused();
  // Every version of the demo list passes its checks here; one that fails is held by the unit tests.
  await expect(page.getByRole("radio", { name: /^v1\.14\.7/ })).toBeEnabled();
  await page.getByRole("radio", { name: /^v1\.14\.7/ }).focus();
  await page.keyboard.press("Space");
  await expect(page).toHaveURL(`${WRITE}/clusters/${cl}/upgrades/new?step=version&to=v1.14.7`);
  await page.getByRole("button", { name: "Next: checks" }).click();
  await expect(page.getByRole("heading", { name: /^Checks for Talos v1\.14\.7/ })).toBeFocused();
  const checks = page.getByRole("table", { name: "Checks" });
  await expect(checks.locator("tr")).toHaveCount(8);
  await expect(checks).toContainText("Volumes on one node");
  await expect(checks).toContainText("Checked by the agent before any machine changes.");
  // The step passes axe in this state.
  const axe = await new AxeBuilder({ page }).include("main").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(axe.violations.map((v) => v.id)).toEqual([]);
  await page.getByRole("button", { name: "Next: options" }).click();
  await expect(page.getByRole("heading", { name: "Options" })).toBeFocused();
  await page.getByRole("radio", { name: "After the first worker" }).check();
  await page.getByRole("button", { name: "Next: review" }).click();
  await expect(page.getByRole("heading", { name: "Review" })).toBeFocused();
  const plan = page.getByRole("table", { name: "The plan, in the order the agent takes machines" });
  await expect(plan.locator("tbody tr")).toHaveCount(14);
  await expect(plan.locator("tbody tr").first()).toContainText("prod-us-ml-cp-1");

  // Back keeps the choices; the address of a step opens it again.
  await page.goBack();
  await expect(page.getByRole("radio", { name: "After the first worker" })).toBeChecked();
  await page.goForward();
  await page.getByRole("button", { name: "Upgrade Talos to v1.14.7 on 14 machines" }).click();
  await expect(page).toHaveURL(new RegExp(`/clusters/${cl}/upgrades/up-[^/?]+$`));
  const own = page.url();
  const line = page.locator("main .stline");
  await expect(line).toHaveText("Waiting for the agent to take it.");

  // The agent's reports arrive over the event stream: the machine it is on, its step.
  await step("take");
  await expect(line).toHaveText("prod-us-ml-cp-1: pulling and installing, no reboot yet. 0 of 14 machines done.");
  const machines = page.getByRole("table", { name: "Machines, in the order the agent takes them" });
  await expect(machines.locator("tbody tr.now")).toContainText("running");
  await expect(machines.locator("tbody tr.now .c.now")).toContainText("install");
  await page.getByRole("button", { name: "Stop after this machine" }).click();
  await expect(line).toContainText("Stopping");
  await expect(page.getByRole("button", { name: "Stop after this machine" })).toHaveCount(0);
  await step("stop");
  await expect(line).toHaveText("Stopped by a caller, after the machine it was on.");
  const left = page.getByRole("region", { name: "Left to finish" });
  await expect(left).toContainText("installed, not rebooted");
  await expect(left).toContainText(/talosctl [^\n]*-n [0-9.]+ reboot/);
  await expect(page.getByText("Stop is not a rollback", { exact: false })).toHaveCount(1);
  await page.reload();
  await expect(line).toHaveText("Stopped by a caller, after the machine it was on.");
  expect(page.url()).toBe(own);
  await page.goto(`${WRITE}/clusters/${cl}/upgrades`);
  await expect(page.getByRole("table", { name: "Upgrades, newest first" }).locator("tbody tr").first()).toContainText("stopped");
  expect(w.problems).toEqual([]);
});

test("upgrading in steps: the option from the keyboard, a pause that names the next machine, Continue, then the rest without pauses", async ({ page, request }) => {
  test.setTimeout(60_000);
  const w = watch(page, WRITE);
  // A cluster of its own on the server of writes, whose agent runs upgrades in steps.
  const cl = await clusterId(request, WRITE, "dev-us-core");
  expect((await request.post(`${WRITE}/dev/clusters/${cl}/mode/manage`)).status()).toBe(204);
  const c = await json<{ name: string; description?: string; labels: Record<string, string>; etag: string }>(request, `${WRITE}${api}/clusters/${cl}`);
  const put = await request.put(`${WRITE}${api}/clusters/${cl}`, { headers: { "If-Match": `"${c.etag}"` }, data: { name: c.name, description: c.description, labels: c.labels, apply: "onRequest" } });
  expect(put.status()).toBe(200);
  expect((await request.post(`${WRITE}/dev/clusters/${cl}/runs-upgrades`)).status()).toBe(204);
  const step = async (s: string) => expect((await request.post(`${WRITE}/dev/clusters/${cl}/upgrade/${s}`)).status()).toBe(204);

  await page.goto(`${WRITE}/clusters/${cl}/upgrades/new?step=options&to=v1.14.7`);
  await expect(page.getByRole("heading", { name: "Options" })).toBeVisible();
  await page.getByRole("radio", { name: "After every machine" }).focus();
  await page.keyboard.press("Space");
  await expect(page.getByRole("radio", { name: "After every machine" })).toBeChecked();
  await expect(page.locator("main")).toContainText("While it waits, no node is cordoned and nothing is in flight.");
  await page.getByRole("button", { name: "Next: review" }).click();
  await expect(page.getByRole("heading", { name: "Review" })).toBeFocused();
  await page.getByRole("button", { name: /^Upgrade Talos to v1\.14\.7 on \d+ machines$/ }).click();
  await expect(page).toHaveURL(new RegExp(`/clusters/${cl}/upgrades/up-[^/?]+$`));
  const line = page.locator("main .stline");
  await step("take");
  await expect(line).toHaveText(/It pauses after this step\.$/);
  await expect(page.getByRole("button", { name: /^Pause/ })).toHaveCount(0);

  // The agent pauses before the next machine: the cluster is whole, and Continue names what it runs.
  await step("step");
  await expect(line).toContainText("Paused between steps: no node is cordoned, no machine is being changed, nothing times out.");
  const go = page.getByRole("button", { name: /^Continue: dev-us-core-/ });
  await expect(go).toBeVisible();
  const host = (await go.textContent())?.replace(/^Continue: /, "") ?? "";
  await expect(line).toContainText(`Continue runs ${host}, then it pauses again.`);
  await expect(page.getByRole("table", { name: "Machines, in the order the agent takes them" })).toContainText(`next: ${host}`);
  await go.click();
  await expect(page.getByRole("button", { name: /^Continue/ })).toHaveCount(0);
  await expect(line).not.toContainText("Paused");
  await page.getByRole("button", { name: "Run the rest without pauses" }).click();
  await expect(page.getByRole("button", { name: "Run the rest without pauses" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Pause after this machine" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Details" })).toContainText("none, run without pauses");
  await page.getByRole("button", { name: "Stop after this machine" }).click();
  expect(w.problems).toEqual([]);
});

test("the agent's check of a Kubernetes version: findings under their check, a tick for each, and a signature nobody can skip", async ({ page, request }) => {
  test.setTimeout(60_000);
  const w = watch(page, WRITE);
  // A cluster of its own on the server of writes, whose agent answers checks of upgrades.
  const cl = await clusterId(request, WRITE, "prod-us-obs");
  expect((await request.post(`${WRITE}/dev/clusters/${cl}/mode/manage`)).status()).toBe(204);
  const c = await json<{ name: string; description?: string; labels: Record<string, string>; etag: string }>(request, `${WRITE}${api}/clusters/${cl}`);
  const put = await request.put(`${WRITE}${api}/clusters/${cl}`, { headers: { "If-Match": `"${c.etag}"` }, data: { name: c.name, description: c.description, labels: c.labels, apply: "onRequest" } });
  expect(put.status()).toBe(200);
  expect((await request.post(`${WRITE}/dev/clusters/${cl}/answers-checks`)).status()).toBe(204);
  const says = async (what: string) => expect(async () => expect((await request.post(`${WRITE}/dev/clusters/${cl}/check/${what}`)).status()).toBe(204)).toPass();

  await page.goto(`${WRITE}/clusters/${cl}/upgrades/new?kind=kubernetes&step=checks&to=v1.36.7`);
  const table = page.getByRole("table", { name: "Checks" });
  const next = page.getByRole("button", { name: "Next: options" });
  await expect(table).toContainText("The agent is checking the cluster.");
  await expect(next).toBeDisabled();
  await says("signature");
  await expect(table).toContainText("An image's signature did not verify. This can't be skipped.");
  await expect(next).toBeDisabled();

  await page.getByRole("button", { name: "Run checks again" }).click();
  await expect(table).toContainText("The agent is checking the cluster.");
  await says("found");
  await expect(page.getByText("Confirm 2 findings to continue.")).toBeVisible();
  await expect(table).toContainText(/--event-storage-age-limit, kubelet on prod-us-obs-w-\d+ and prod-us-obs-w-\d+/);
  const axe = await new AxeBuilder({ page }).include("main").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(axe.violations.map((v) => v.id)).toEqual([]);
  await page.getByRole("checkbox", { name: /podgroups/ }).focus();
  await page.keyboard.press("Space");
  await expect(page.getByText("Confirm 1 finding to continue.")).toBeVisible();
  await page.getByRole("checkbox", { name: /event-storage-age-limit/ }).check();
  await page.getByRole("checkbox", { name: /Leave bootstrap manifests as they are/ }).check();
  await next.click();
  await page.getByRole("button", { name: "Next: review" }).click();
  await expect(page.locator("main")).toContainText("The bootstrap manifests are left as they are.");
  await page.getByRole("button", { name: /^Upgrade Kubernetes to v1\.36\.7 on \d+ machines$/ }).click();
  await expect(page).toHaveURL(new RegExp(`/clusters/${cl}/upgrades/up-[^/?]+$`));
  const details = page.getByRole("region", { name: "Details" });
  await expect(details).toContainText("podgroups.v1alpha2.scheduling.k8s.io");
  await expect(details).toContainText("left as they are");
  expect(w.problems).toEqual([]);
});

test("the history of apply requests filters on the server, keeps its filter in the address, and opens a request", async ({ page, request }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  await page.goto(`${DEMO}/clusters/${cl}/intent/requests`);
  const table = page.getByRole("table", { name: "Apply requests, newest first" });
  await expect(table.locator("tbody tr")).toHaveCount(3);
  const asked = page.waitForRequest((r) => r.url().includes("/apply-requests?") && r.url().includes("state=canceled"));
  await page.getByRole("button", { name: "Canceled" }).click();
  await asked;
  await expect(page).toHaveURL(`${DEMO}/clusters/${cl}/intent/requests?state=canceled`);
  await expect(table.locator("tbody tr")).toHaveCount(1);
  await table.locator("tbody tr a").first().focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/clusters/${cl}/intent/requests/[^/?]+$`));
  await expect(page.locator("main .stline")).toContainText("Canceled by");
  expect(w.problems).toEqual([]);
});

test("a machine's patches: what reaches it in order, p opens its own patch, and the hub's errors hold the apply", async ({ page, request }) => {
  // A text a save would refuse is answered 422 by the validation too, with the refused parts.
  const w = watch(page, DEMO, { allow: [422] });
  const mc = await machineId(request, DEMO, "prod-us-gw-w-019");
  await page.goto(`${DEMO}/machines/${mc}/patches`);
  await settled(page, "prod-us-gw-w-019");
  const parts = page.locator("main ol.layers > li .lh b");
  await expect(parts).toHaveText(["All machines", "Workers", "This machine"]);
  // Each part on this machine: the text's paths differ and are invalid here, the two layers match.
  const lines = page.locator("main ol.layers > li .lst");
  await expect(lines).toHaveText([/^invalid on 2 paths\s*first invalid: KubeletConfig: /, "matches", "matches"]);
  // The tabs switch with the digits; p opens the panel of the machine's own layer from either, on the Patches tab.
  await page.keyboard.press("1");
  await expect(page).toHaveURL(`${DEMO}/machines/${mc}`);
  await page.keyboard.press("p");
  await expect(page).toHaveURL(new RegExp(`/machines/${mc}/patches\\?patch`));
  const panel = page.getByRole("dialog", { name: "Patch prod-us-gw-w-019" });
  const area = panel.getByRole("textbox", { name: "Patches, YAML" });
  await expect(area).toContainText("# This machine alone");
  // The dialog opens with the focus in the text.
  await expect(area).toBeFocused();
  // An Esc the editor takes (a selection made a cursor again) is not the dialog's.
  await page.keyboard.press("Shift+ArrowRight");
  await page.keyboard.press("Escape");
  await expect(panel).toBeVisible();
  await expect(panel.getByText("Your text is not saved")).toHaveCount(0);
  // The saved text: no error for the cluster's line (the hub may still warn).
  await expect(panel.getByRole("status").first()).toContainText(/(Valid for|warnings? for) Talos 1\.14/);
  await expect(panel.getByRole("status").first()).not.toContainText("error");
  // prod-us-gw manages: the panel applies to this machine alone, and not while the hub finds an error.
  await clear(area);
  await area.fill("machine:\n  kubelet:\n    nodeIpp: 1.2.3.4\n");
  await expect(panel.locator(".probs li").first()).toBeVisible();
  await expect(panel.getByRole("button", { name: "Save and apply to prod-us-gw-w-019" })).toBeDisabled();
  await expect(panel.getByRole("button", { name: /^Save only/ })).toBeEnabled();
  const axe = await new AxeBuilder({ page }).include("dialog").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(axe.violations.map((v) => v.id)).toEqual([]);
  // Typed text is kept: Esc says so, the close button drops it.
  await page.keyboard.press("Escape");
  await expect(panel).toBeVisible();
  await panel.getByRole("button", { name: "Close" }).click();
  await expect(panel).toBeHidden();
  expect(w.problems).toEqual([]);
});

test("a described cluster's Configuration shows its description in the file's order and hands its files out as one archive", async ({ page, request }) => {
  const w = watch(page, WRITE);
  const id = await joined(request, "e2e-described");
  const cluster = `apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: e2e-described
spec:
  endpoint: https://10.9.0.10:6443
  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}
  base: imported
  machines:
    - {name: cp-1, match: {hostname: cp-1}, role: controlplane}
    - {name: w-1, match: {address: 10.9.0.21}, role: worker, groups: [edge]}
  layers:
    - {to: all, file: layers/all.yaml}
    - {to: {machine: w-1}, file: patches/machines/w-1.yaml}
`;
  const res = await request.post(`${WRITE}${api}/clusters/${id}/description`, {
    data: {
      file: "cluster.yaml",
      files: [
        { path: "cluster.yaml", text: cluster },
        { path: "layers/all.yaml", text: "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n" },
        { path: "patches/machines/w-1.yaml", text: "machine:\n  nodeLabels:\n    edge: \"true\"\n" },
      ],
    },
  });
  expect(res.status(), await res.text()).toBe(201);
  await page.goto(`${WRITE}/clusters/${id}/intent`);
  const card = page.getByRole("region", { name: "Cluster description" });
  await expect(card.getByText("version 1")).toBeVisible();
  const machines = card.getByRole("table", { name: "Machines of the description" });
  await expect(machines.locator("tbody tr")).toHaveText([/cp-1\s*hostname cp-1\s*control plane/, /w-1\s*address 10\.9\.0\.21\s*worker · edge/]);
  const layers = card.getByRole("table", { name: "Layers of the description" });
  await expect(layers.locator("tbody tr")).toHaveText([/1\s*all\s*layers\/all\.yaml/, /2\s*machine w-1\s*patches\/machines\/w-1\.yaml/]);
  await expect(card.getByRole("row", { name: /^Built on/ })).toContainText("What each machine runs.");
  await expect(card).toContainText(`minosctl describe pull --cluster-id ${id} --out e2e-described/`);
  // The files lead: the page offers no edit of its own.
  await expect(page.getByRole("link", { name: "Change…", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Change…", exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: /^Add a (patch|part)/ })).toHaveCount(0);
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download as files" }).click();
  const file = await download;
  expect(file.suggestedFilename()).toBe("e2e-described-description.tar");
  const bytes = await (await file.createReadStream()).toArray();
  const tar = Buffer.concat(bytes as Buffer[]).toString("latin1");
  for (const path of ["cluster.yaml", "layers/all.yaml", "patches/machines/w-1.yaml"]) {
    expect(tar).toContain(path);
  }
  expect(tar).toContain("net.core.somaxconn");
  await expect(page.getByRole("status").filter({ hasText: "Saved the description's files." })).toBeVisible();
  expect(w.problems).toEqual([]);
});
