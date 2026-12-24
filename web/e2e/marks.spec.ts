// The marks in the console's small round points and chips (an apply's
// machine rows, the steps of its log and its numbered things to do; the
// steps of the manage panel; an upgrade's step chips) sit in the middle of
// their place in every engine: playwright.config.ts runs this in Chromium,
// and playwright.engines.config.ts in Firefox's and Safari's engines. A mark
// drawn as a text glyph lands where the system font's bearings and baseline
// put it, which differs by engine and platform; the test reads where the
// ink is, not where the box is, so it sees that.

import { expect, test, type Locator, type Page } from "@playwright/test";

import { api, clusterId, json } from "./fleet";
import { DEMO, WRITE } from "./servers";
import { watch } from "./watch";

// At twice the pixels a half-pixel offset is two device pixels, so the bound below can be strict.
test.use({ deviceScaleFactor: 2 });

/** How far a mark's ink sits from the centre of its place, in CSS pixels, and how many pixels of ink it has. */
type Ink = { dx: number; dy: number; ink: number };

/**
 * Where a mark is read: inside a circle's inner disc (`inset` CSS pixels inside its edge, past
 * its border or ring), or in a chip, across the width of the mark's own box and the chip's
 * height inside its 1 px border.
 */
type Place = { disc: number } | { within: Locator };

/**
 * Reads a mark from a screenshot of its circle or chip: the pixels of its place that differ
 * from the place's own colour are the mark; the middle of their box against the middle of the
 * place is the offset. The decoding runs in the page, which has a PNG decoder.
 */
async function inkOf(page: Page, el: Locator, place: Place): Promise<Ink> {
  const box = await el.boundingBox();
  expect(box, "the mark's place is laid out").toBeTruthy();
  const b = box ?? { x: 0, y: 0, width: 1, height: 1 };
  let area: { disc: number } | { x0: number; x1: number };
  if ("disc" in place) {
    area = { disc: place.disc };
  } else {
    const w = await place.within.boundingBox();
    expect(w, "the mark's box is laid out").toBeTruthy();
    area = { x0: (w?.x ?? 0) - b.x, x1: (w?.x ?? 0) + (w?.width ?? 0) - b.x };
  }
  const png = await el.screenshot({ animations: "disabled", scale: "device" });
  return page.evaluate(
    async ({ b64, w, area }) => {
      const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
      const bmp = await createImageBitmap(new Blob([bytes], { type: "image/png" }));
      const cv = document.createElement("canvas");
      cv.width = bmp.width;
      cv.height = bmp.height;
      const cx2 = cv.getContext("2d");
      if (!cx2) throw new Error("no 2d canvas");
      cx2.drawImage(bmp, 0, 0);
      const px = cx2.getImageData(0, 0, bmp.width, bmp.height).data;
      const scale = bmp.width / w;
      let cx = bmp.width / 2;
      const cy = bmp.height / 2;
      let has: (x: number, y: number) => boolean;
      if ("disc" in area) {
        // Inside the border or ring, with one more pixel for its antialiased edge.
        const r = (Math.min(bmp.width, bmp.height) / 2 / scale - area.disc - 1) * scale;
        has = (x, y) => (x + 0.5 - cx) ** 2 + (y + 0.5 - cy) ** 2 <= r * r;
      } else {
        const x0 = area.x0 * scale;
        const x1 = area.x1 * scale;
        cx = (x0 + x1) / 2;
        // Inside the chip's 1 px border, with one more pixel for its antialiased edge.
        has = (x, y) => x >= x0 && x + 1 <= x1 && y >= 2 * scale && y + 1 <= bmp.height - 2 * scale;
      }
      const inside: [number, number, number][] = [];
      for (let y = 0; y < bmp.height; y++) {
        for (let x = 0; x < bmp.width; x++) {
          if (has(x, y)) {
            inside.push([x, y, (y * bmp.width + x) * 4]);
          }
        }
      }
      // The place's colour is the most common one inside it.
      const counts = new Map<string, number>();
      for (const [, , i] of inside) {
        const k = `${px[i]},${px[i + 1]},${px[i + 2]}`;
        counts.set(k, (counts.get(k) ?? 0) + 1);
      }
      const bg = [...counts.entries()].sort((a, b) => b[1] - a[1])[0][0].split(",").map(Number);
      const diff = (i: number) => Math.abs(px[i] - bg[0]) + Math.abs(px[i + 1] - bg[1]) + Math.abs(px[i + 2] - bg[2]);
      const most = Math.max(...inside.map(([, , i]) => diff(i)));
      let x0 = Infinity;
      let y0 = Infinity;
      let x1 = -Infinity;
      let y1 = -Infinity;
      let ink = 0;
      for (const [x, y, i] of inside) {
        // Ink is a pixel at least half as far from the place's colour as the mark's own colour is.
        if (most > 60 && diff(i) >= most / 2) {
          ink++;
          x0 = Math.min(x0, x);
          y0 = Math.min(y0, y);
          x1 = Math.max(x1, x + 1);
          y1 = Math.max(y1, y + 1);
        }
      }
      return ink ? { dx: ((x0 + x1) / 2 - cx) / scale, dy: ((y0 + y1) / 2 - cy) / scale, ink } : { dx: 0, dy: 0, ink: 0 };
    },
    { b64: png.toString("base64"), w: b.width, area },
  );
}

/**
 * Every mark of the groups, measured; what is more than half a pixel off its centre, or shows
 * no ink, is returned with its numbers. Also how many marks showed ink.
 */
async function measure(page: Page, groups: [string, Locator, (el: Locator) => Place][]): Promise<{ off: string[]; seen: number }> {
  const off: string[] = [];
  let seen = 0;
  for (const [what, all, place] of groups) {
    for (const el of await all.all()) {
      const m = await inkOf(page, el, place(el));
      const said = `${what} ${await el.evaluate((e) => `${e.className} "${e.textContent ?? ""}" ${e.getAttribute("aria-label") ?? ""}`)}: ${m.dx.toFixed(2)}, ${m.dy.toFixed(2)} (${m.ink} px)`;
      if (m.ink === 0) {
        off.push(`${said}: no mark seen`);
        continue;
      }
      seen++;
      if (Math.abs(m.dx) > 0.5 || Math.abs(m.dy) > 0.5) {
        off.push(said);
      }
    }
  }
  return { off, seen };
}

// In WebKit each screenshot injects a stylesheet of Playwright's own, which the page's policy
// refuses; that refusal alone is set aside, and each test requires a clean page before its
// first screenshot.
const own = "console error: Refused to apply a stylesheet because its hash, its nonce, or 'unsafe-inline' does not appear in the style-src directive";
const problemsOf = (w: { problems: string[] }, browserName: string) => w.problems.filter((p) => !(browserName === "webkit" && p.startsWith(own)));

test("the marks of an apply's circles sit in the middle of their circle", async ({ page, request, browserName }) => {
  const w = watch(page, WRITE);
  // The demo fleet's prod-us-gw has a failed request: a confirmed machine, one Talos took back, and things to do.
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  const list = await json<{ items: { id: string; machines?: { steps?: unknown[] }[] }[] }>(
    request,
    `${WRITE}${api}/clusters/${cl}/apply-requests?state=failed`,
  );
  const failed = list.items.find((r) => (r.machines ?? []).filter((m) => (m.steps ?? []).length > 0).length >= 2);
  expect(failed, "a failed request with two machines' steps").toBeTruthy();
  await page.goto(`${WRITE}/clusters/${cl}/intent/requests/${failed?.id ?? ""}`);
  const machines = page.getByRole("table", { name: "Machines, in the order the agent takes them" });
  const closed = machines.locator("button.chev[aria-expanded='false']");
  await expect(machines.locator("button.chev")).toHaveCount(2);
  while ((await closed.count()) > 0) {
    await closed.first().click();
  }
  await expect(page.locator("ol.atl")).toHaveCount(2);
  await page.mouse.move(0, 0);

  // Every circle that carries a mark: the rows' (a tick, a cross), the steps' (a tick, a cross, a rollback), the to-dos' numbers.
  const rowDots = machines.locator("td.ic .dot:is(.ok, .crit)");
  const stepDots = page.locator("ol.atl .dot");
  const numbers = page.locator(".todo .rk");
  await expect(rowDots).toHaveCount(2);
  expect(await stepDots.count()).toBeGreaterThan(10);
  expect(await numbers.count()).toBeGreaterThan(0);
  expect(w.problems).toEqual([]);
  const dot = () => ({ disc: 2 });
  const { off, seen } = await measure(page, [
    ["a row's mark", rowDots, dot],
    ["a step's mark", stepDots, dot],
    ["a number to do", numbers, dot],
  ]);
  expect(seen).toBeGreaterThan(12);
  expect(off).toEqual([]);
  expect(problemsOf(w, browserName)).toEqual([]);
});

// Every numbered circle, where it is drawn: the ranks of the configuration's sources stood low (their number was not in the box that is trimmed).
test("the ranks of the configuration's sources sit in the middle of their circle", async ({ page, request, browserName }) => {
  const w = watch(page, DEMO);
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  await page.goto(`${DEMO}/clusters/${cl}/intent?view=settings`);
  const ranks = page.locator("main .rk");
  await expect(ranks.first()).toBeVisible();
  expect(await ranks.count()).toBeGreaterThan(1);
  await page.mouse.move(0, 0);
  const { off, seen } = await measure(page, [["a rank", ranks, () => ({ disc: 2 })]]);
  expect(seen).toBe(await ranks.count());
  expect(off).toEqual([]);
  expect(problemsOf(w, browserName)).toEqual([]);
});

// prod-us-gw manages and applies on request: the panel towards manage shows its three steps done.
// stg-us-data observes: towards manage, its steps are numbered, the first current.
for (const [name, done] of [
  ["prod-us-gw", true],
  ["stg-us-data", false],
] as const) {
  test(`the marks of the manage panel's steps sit in the middle of their circle: ${done ? "done" : "numbered"}`, async ({ page, request, browserName }) => {
    const w = watch(page, WRITE);
    const cl = await clusterId(request, WRITE, name);
    await page.goto(`${WRITE}/clusters/${cl}?manage=on`);
    const panel = page.getByRole("dialog", { name: "Turn management on" });
    const marks = panel.locator("ol.vst > li > .sh > .n");
    await expect(marks).toHaveCount(3);
    await expect(panel.locator("ol.vst > li.done")).toHaveCount(done ? 3 : 0);
    await page.mouse.move(0, 0);
    expect(w.problems).toEqual([]);
    // The circle's ring is 1 px, drawn inside it.
    const { off, seen } = await measure(page, [[done ? "a step done" : "a step's number", marks, () => ({ disc: 1 })]]);
    expect(seen).toBe(3);
    expect(off).toEqual([]);
    expect(problemsOf(w, browserName)).toEqual([]);
  });
}

test("the marks of an upgrade's step chips sit in the middle of their place", async ({ page, request, browserName }) => {
  const w = watch(page, WRITE);
  // prod-us-gw's one upgrade was rolled back by Talos: a machine with every step done, one with its check failed.
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  const upgrades = await json<{ items: { id: string }[] }>(request, `${WRITE}${api}/clusters/${cl}/upgrade-requests`);
  const ur = upgrades.items.at(-1)?.id ?? "";
  await page.goto(`${WRITE}/clusters/${cl}/upgrades/${ur}`);
  const chips = page.locator(".cs .c:is(.done, .fail)");
  await expect(page.locator(".cs .c.fail")).toHaveCount(1);
  expect(await chips.count()).toBeGreaterThan(3);
  await page.mouse.move(0, 0);
  expect(w.problems).toEqual([]);
  const { off, seen } = await measure(page, [["a chip's mark", chips, (el) => ({ within: el.locator("> i") })]]);
  expect(seen).toBe(await chips.count());
  expect(off).toEqual([]);
  expect(problemsOf(w, browserName)).toEqual([]);
});
