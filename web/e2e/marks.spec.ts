// The marks in the round points of an apply (a machine's row, the steps of
// its log, the numbered things to do) sit in the middle of their circle in
// every engine: playwright.config.ts runs this in Chromium, and
// playwright.engines.config.ts in Firefox's and Safari's engines. A mark
// drawn as a text glyph lands where the system font's bearings and baseline
// put it, which differs by engine and platform; the test reads where the
// ink is, not where the box is, so it sees that.

import { expect, test, type Locator, type Page } from "@playwright/test";

import { api, clusterId, json } from "./fleet";
import { WRITE } from "./servers";
import { watch } from "./watch";

// At twice the pixels a half-pixel offset is two device pixels, so the bound below can be strict.
test.use({ deviceScaleFactor: 2 });

/** How far a mark's ink sits from its circle's centre, in CSS pixels, and how many pixels of ink it has. */
type Ink = { dx: number; dy: number; ink: number };

/**
 * Reads a circle from a screenshot: the pixels inside its inner disc (inside the 2 px border)
 * that differ from the disc's own colour are the mark; the middle of their box against the
 * middle of the circle is the offset. The decoding runs in the page, which has a PNG decoder.
 */
async function inkOf(page: Page, el: Locator): Promise<Ink> {
  const box = await el.boundingBox();
  expect(box, "the circle is laid out").toBeTruthy();
  const png = await el.screenshot({ animations: "disabled", scale: "device" });
  return page.evaluate(
    async ({ b64, w }) => {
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
      const cx = bmp.width / 2;
      const cy = bmp.height / 2;
      // Inside the border of 2 px, with one more pixel for its antialiased edge.
      const r = (Math.min(bmp.width, bmp.height) / 2 / scale - 3) * scale;
      const inside: [number, number, number][] = [];
      for (let y = 0; y < bmp.height; y++) {
        for (let x = 0; x < bmp.width; x++) {
          if ((x + 0.5 - cx) ** 2 + (y + 0.5 - cy) ** 2 <= r * r) {
            inside.push([x, y, (y * bmp.width + x) * 4]);
          }
        }
      }
      // The disc's colour is the most common one inside it.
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
        // Ink is a pixel at least half as far from the disc's colour as the mark's own colour is.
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
    { b64: png.toString("base64"), w: box?.width ?? 1 },
  );
}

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
  // The page is clean before any screenshot: in WebKit each screenshot injects a stylesheet of
  // Playwright's own, which the page's policy refuses, and that refusal alone is set aside below.
  expect(w.problems).toEqual([]);
  const off: string[] = [];
  let seen = 0;
  for (const [what, all] of [
    ["a row's mark", rowDots],
    ["a step's mark", stepDots],
    ["a number to do", numbers],
  ] as const) {
    for (const el of await all.all()) {
      const m = await inkOf(page, el);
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
  expect(seen).toBeGreaterThan(12);
  expect(off).toEqual([]);
  const own = "console error: Refused to apply a stylesheet because its hash, its nonce, or 'unsafe-inline' does not appear in the style-src directive";
  expect(w.problems.filter((p) => !(browserName === "webkit" && p.startsWith(own)))).toEqual([]);
});
