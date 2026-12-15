// The interface in a real browser, on the production build, against the
// in-memory server of the contract. The server sends the content security
// policy the interface must live under (own origin only, no fonts), so a
// request to another origin or a web font is both refused by the browser
// and reported here.

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

import { DEMO, LARGE } from "./servers";
import { rows, watch } from "./watch";

test("every screen opens from a direct link, asks only its own origin, and has no error", async ({ page }) => {
  const w = watch(page, DEMO);
  const screens: [string, string][] = [
    ["/", "Fleet overview"],
    ["/clusters", "Clusters"],
    ["/clusters?q=health%3Adegraded&sort=-name", "Clusters"],
    ["/machines", "Machines"],
    ["/settings", "Settings"],
    ["/no/such/screen", "Not found"],
  ];
  for (const [path, title] of screens) {
    await page.goto(DEMO + path);
    await expect(page.locator("main h1")).toHaveText(title);
  }
  await page.goto(DEMO + "/clusters");
  await expect(rows(page).first()).toBeVisible();
  expect(w.requests.some((u) => u.includes("/api/v1alpha1/clusters?"))).toBe(true);
  // The one address outside every screen is answered with the page and 404.
  expect(w.problems).toEqual([`HTTP 404: ${DEMO}/no/such/screen`, "console error: Failed to load resource: the server responded with a status of 404 (Not Found)"]);
});

// The YAML editor mounts its styles in a <style> element with the page's
// nonce: the browser applies it, refuses one without, and a new load gets
// a new nonce.
test("a style element with the page's nonce applies and one without is refused", async ({ page }) => {
  const refused: string[] = [];
  page.on("console", (m) => {
    if (m.type() === "error" && m.text().includes("Content Security Policy")) {
      refused.push(m.text());
    }
  });
  const nonces: string[] = [];
  for (let i = 0; i < 2; i++) {
    const res = await page.goto(DEMO + "/settings");
    await expect(page.locator("main h1")).toHaveText("Settings");
    const nonce = await page.evaluate(() => document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')?.nonce ?? "");
    expect(nonce).toMatch(/^[A-Z2-7]{26}$/);
    expect((await res?.headerValue("content-security-policy")) ?? "").toContain(`style-src 'self' 'nonce-${nonce}'`);
    nonces.push(nonce);
  }
  expect(nonces[0]).not.toBe(nonces[1]);
  const applied = await page.evaluate((n) => {
    const add = (prop: string, nonce?: string) => {
      const s = document.createElement("style");
      if (nonce) {
        s.nonce = nonce;
      }
      s.textContent = `:root { ${prop}: on; }`;
      document.head.append(s);
    };
    add("--with-nonce", n);
    add("--without-nonce");
    const cs = getComputedStyle(document.documentElement);
    return [cs.getPropertyValue("--with-nonce").trim(), cs.getPropertyValue("--without-nonce").trim()];
  }, nonces[1]);
  expect(applied).toEqual(["on", ""]);
  await expect.poll(() => refused.length).toBe(1);
});

test("the overview shows the fleet, its problems first, and the next step of each", async ({ page }) => {
  const w = watch(page, DEMO);
  await page.goto(DEMO + "/");
  const card = page.locator("section.sum[aria-label='Clusters']");
  await expect(card.locator(".fig b")).toHaveText("48");
  const first = page.locator("#att tbody tr").first();
  await expect(first).toContainText("Cluster unhealthy");
  await expect(first).toContainText("Critical");
  await expect(first.getByRole("link", { name: "Investigate" })).toBeVisible();
  await expect(page.locator(".chg tbody tr").first()).not.toContainText("Loading");
  expect(w.problems).toEqual([]);
});

for (const scheme of ["light", "dark"] as const) {
  test(`axe finds no violation in the ${scheme} theme`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    for (const path of ["/", "/clusters"]) {
      await page.goto(DEMO + path);
      await expect(page.locator("main table.t tbody tr").first()).not.toContainText("Loading");
      const result = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      expect(result.violations.map((v) => `${path} ${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);
    }
  });
}

// At 760 px and less the search button shows only its icon: its text must
// stay its accessible name (the review: only "button" at 390 and 683 px).
for (const width of [760, 390]) {
  test(`the top bar keeps its names at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.goto(DEMO + "/");
    const search = page.locator("header.top .gsearch");
    await expect(search).toBeVisible();
    await expect(search).toHaveAccessibleName(/^Search clusters, machines and commands/);
    const result = await new AxeBuilder({ page }).include("header.top").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(result.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);
  });
}

// A cluster's header on a phone: Remove was drawn over the management
// switch at every width from 375 to 480 px, and Details put the name one
// letter a line (the alpha.12 review).
for (const width of [375, 390, 430, 480]) {
  test(`a cluster's header and details keep apart on a ${width} px phone`, async ({ page, request }) => {
    const res = await request.get(`${DEMO}/api/v1alpha1/clusters?name=prod-us-gw`);
    const id = ((await res.json()) as { items: { id: string }[] }).items[0]?.id ?? "";
    await page.setViewportSize({ width, height: 800 });
    await page.goto(`${DEMO}/clusters/${id}`);
    const head = page.locator("main .phead");
    const toggle = head.locator(".mgmt");
    const menu = head.getByRole("button", { name: "Actions for prod-us-gw" });
    await expect(toggle).toBeVisible();
    await expect(menu).toBeVisible();
    // No Remove beside the switch: it is in the menu.
    await expect(head.getByRole("link", { name: "Remove…" })).toBeHidden();
    const a = await toggle.boundingBox();
    const b = await menu.boundingBox();
    if (!a || !b) {
      throw new Error("the switch or the menu is not on the screen");
    }
    const overlap = a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
    expect(overlap, `switch ${JSON.stringify(a)} and menu ${JSON.stringify(b)}`).toBe(false);
    // The switch's centre is the switch's own.
    expect(await toggle.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    })).toBe(true);
    // The name in Details keeps its letters on one line.
    const name = page.locator(".dls dt", { hasText: /^Name$/ }).locator("xpath=following-sibling::dd");
    await expect(name).toHaveText("prod-us-gw");
    expect(await name.evaluate((el) => el.getBoundingClientRect().width)).toBeGreaterThan(150);
    await menu.click();
    await expect(page.getByRole("link", { name: "Remove…" })).toBeVisible();
  });
}

test("nothing on the page moves when data arrives", async ({ page }) => {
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
  for (const path of ["/", "/clusters"]) {
    await page.goto(DEMO + path);
    await expect(page.locator("main table.t tbody tr").first()).not.toContainText("Loading");
    await page.waitForTimeout(1500);
    const { shift, moved } = await page.evaluate(() => {
      const w = window as unknown as { shift: number; moved: string[] };
      return { shift: w.shift, moved: w.moved };
    });
    expect(shift, `${path}: ${moved.join("; ")}`).toBe(0);
  }
});

test("the keyboard reaches every part: jump, filter, rows, help and search", async ({ page }) => {
  const w = watch(page, DEMO);
  await page.goto(DEMO + "/");
  await expect(page.locator("#att tbody tr").first()).toBeVisible();

  await page.keyboard.press("g");
  await page.keyboard.press("c");
  await expect(page).toHaveURL(DEMO + "/clusters");
  await expect(page.locator("main h1")).toHaveText("Clusters");
  await expect(rows(page).first()).toBeVisible();

  await page.keyboard.press("/");
  await expect(page.getByLabel("Filter clusters")).toBeFocused();
  await page.keyboard.type("health:degraded");
  await expect(page).toHaveURL(/q=health%3Adegraded/);
  await expect(rows(page)).toHaveCount(3);
  for (const state of await rows(page).locator("td:nth-child(2)").allTextContents()) {
    expect(state).toMatch(/^Degraded/);
  }
  await page.keyboard.press("Escape");

  await page.keyboard.press("j");
  await page.keyboard.press("j");
  await expect(rows(page).nth(1)).toHaveAttribute("aria-current", "true");
  const name = await rows(page).nth(1).locator("a").textContent();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/clusters\/cl-/);

  await page.keyboard.press("?");
  await expect(page.getByRole("dialog", { name: "Keyboard" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog", { name: "Keyboard" })).toBeHidden();

  await page.keyboard.press("Control+k");
  const palette = page.getByRole("dialog", { name: "Search and commands" });
  await expect(palette).toBeVisible();
  await page.keyboard.type(name ?? "");
  // The cluster comes first; its machines, whose host names start with its name, follow.
  await expect(palette.getByRole("menuitem").first()).toHaveText(new RegExp(`^${name}`));
  await page.keyboard.press("Enter");
  await expect(palette).toBeHidden();
  await expect(page).toHaveURL(/\/clusters\/cl-/);
  expect(w.problems).toEqual([]);
});

test("the clusters list sorts on the server and keeps the sort in the address", async ({ page }) => {
  await page.goto(DEMO + "/clusters");
  await expect(rows(page).first()).toContainText("ci-runners-eu");
  const sorted = page.waitForRequest((r) => r.url().includes("/api/v1alpha1/clusters?") && r.url().includes("sort=-name"));
  await page.getByRole("button", { name: "Name" }).click();
  await sorted;
  await expect(page).toHaveURL(/sort=-name/);
  await expect(rows(page).first()).toContainText("stg-us-data");
});

test("a list of 1,000 keeps at most 60 rows in the page and pages from the server", async ({ page }) => {
  const cursors: string[] = [];
  page.on("request", (r) => {
    const c = new URL(r.url()).searchParams.get("cursor");
    if (r.url().includes("/api/v1alpha1/clusters?") && c) {
      cursors.push(c);
    }
  });
  await page.goto(LARGE + "/clusters");
  await expect(rows(page).first()).toContainText("cluster-0001");
  const box = page.locator("main .tw");
  for (let i = 0; i < 12; i++) {
    expect(await rows(page).count()).toBeLessThanOrEqual(60);
    await box.evaluate((el) => el.scrollBy(0, 1600));
    await page.waitForTimeout(100);
  }
  await expect(page.locator("main table.t")).toContainText("cluster-0", { timeout: 5000 });
  expect(cursors.length).toBeGreaterThan(1);
  expect(await rows(page).count()).toBeLessThanOrEqual(60);
  const last = await rows(page).last().locator("a").textContent();
  expect(Number(last?.slice(-4))).toBeGreaterThan(300);
});

// However tall the window, the rows in the page fill the table: the cap of 60
// may cut overscan, never a row the viewer should see.
for (const height of [1600, 2600]) {
  test(`in a window ${height} px tall the rows fill the table, and stay within 60`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height });
    await page.goto(LARGE + "/clusters");
    await expect(rows(page).first()).toContainText("cluster-0001");
    const box = page.locator("main .tw");
    for (const top of [0, 3200, 9600]) {
      await box.evaluate((el, y) => el.scrollTo(0, y), top);
      await expect(rows(page).first()).not.toContainText("Loading", { timeout: 5000 });
      await page.waitForTimeout(150);
      const gap = await box.evaluate((el) => {
        const all = el.querySelectorAll("tbody tr[data-index]");
        const last = all[all.length - 1]?.getBoundingClientRect().bottom ?? 0;
        return Math.round(el.getBoundingClientRect().bottom - last);
      });
      expect(gap, `blank space under the last row at scroll ${top}`).toBeLessThanOrEqual(2);
      expect(await rows(page).count()).toBeLessThanOrEqual(60);
    }
  });
}

test("the clusters list fits a 1440 px window without scrolling sideways", async ({ page }) => {
  await page.goto(DEMO + "/clusters");
  await expect(rows(page).first()).toBeVisible();
  const over = await page.locator("main .tw").evaluate((el) => el.scrollWidth - el.clientWidth);
  expect(over).toBeLessThanOrEqual(0);
});

test("the theme follows the system until the viewer overrides it, and the override stays", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await page.goto(DEMO + "/");
  const html = page.locator("html");
  await expect(html).not.toHaveAttribute("data-theme", /./);
  await page.getByRole("button", { name: "Switch to the dark theme" }).click();
  await expect(html).toHaveAttribute("data-theme", "dark");
  await page.reload();
  await expect(html).toHaveAttribute("data-theme", "dark");
  const bg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  expect(bg).toBe("rgb(14, 18, 24)");
  // The keys work once the hub has said who is signed in and the console is
  // drawn; before that the page is empty.
  await expect(page.locator("header.top")).toContainText("Sign out");
  // Typed at once, while the palette may still be loading: nothing is lost.
  await page.keyboard.press("Control+k");
  await page.keyboard.type("system");
  await expect(page.getByRole("searchbox")).toHaveValue("system");
  await page.keyboard.press("Enter");
  await expect(html).not.toHaveAttribute("data-theme", /./);
});

// Keys typed at full speed on a processor slowed six times, from the moment
// Ctrl K is pressed: on the first opening the palette's code may still be
// loading and React may hold the palette back before it shows it; on the
// second it is at hand. Every key reaches the field, and the results are for
// the whole text, never for a part of it typed earlier.
test("the palette keeps every key typed at full speed on a slow processor, and shows results for the whole text", async ({ page }) => {
  const w = watch(page, DEMO);
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: 6 });
  await page.goto(DEMO + "/");
  await expect(page.locator("main h1")).toHaveText("Fleet overview");
  const palette = page.getByRole("dialog", { name: "Search and commands" });
  const name = "edge-store-008";
  for (const opening of ["first opening", "second opening"]) {
    await page.keyboard.press("Control+k");
    await page.keyboard.type(name);
    await expect(palette.getByRole("searchbox"), opening).toHaveValue(name);
    // The cluster first, then its machines (their host names start with its name), then the two filters.
    await expect(palette.getByRole("menuitem").first(), opening).toHaveText(new RegExp(`^${name}`));
    await expect(palette.getByRole("menuitem").filter({ hasText: /matching/ }), opening).toHaveText([`Clusters matching ${name}filter`, `Machines matching ${name}filter`]);
    await page.keyboard.press("Enter");
    await expect(palette).toBeHidden();
    await expect(page).toHaveURL(/\/clusters\/cl-/);
  }
  expect(w.problems).toEqual([]);
});
