// Column widths in a real browser: a column is widened by dragging the edge
// of its header, its cut text shows whole in a tooltip until then, the
// width is kept for the next visit, and changing it stays within the
// interaction budget on a slow processor.

import { expect, test, type Locator } from "@playwright/test";

import { DEMO, LARGE } from "./servers";
import { rows, watch } from "./watch";

const cut = (l: Locator) => l.evaluate((el) => el.scrollWidth > el.clientWidth);
const width = (l: Locator) => l.evaluate((el) => Math.round(el.getBoundingClientRect().width));

test("a column is widened by dragging its header's edge, shows cut text in a tooltip, and keeps its width", async ({ page }) => {
  const w = watch(page, DEMO);
  await page.goto(DEMO + "/clusters");
  await expect(rows(page).first()).toBeVisible();
  const header = page.getByRole("columnheader", { name: "Name" });
  const handle = page.getByRole("separator", { name: "Width of Name" });
  const cell = rows(page).first().locator("td").first();
  const other = rows(page).first().locator("td").nth(1);
  const name = ((await cell.textContent()) ?? "").trim();
  const start = await width(header);
  await expect(handle).toHaveAttribute("aria-valuenow", String(start));

  // The narrowest, from the keyboard: the name is cut (a long one keeps
  // its end, tested with the list), and the tooltip has it whole.
  await handle.focus();
  await page.keyboard.press("Home");
  await expect.poll(() => width(header)).toBeLessThan(60);
  expect(await cut(cell.locator(".mid > .head"))).toBe(true);
  await cell.hover();
  await expect(cell.locator(".mid")).toHaveAttribute("title", name);

  // Dragged to the right: wider, the name whole, no tooltip.
  const box = await handle.boundingBox();
  if (!box) {
    throw new Error("the handle is not on the screen");
  }
  const y = box.y + box.height / 2;
  await page.mouse.move(box.x + box.width / 2, y);
  await page.mouse.down();
  await page.mouse.move(box.x + 120, y, { steps: 4 });
  await page.mouse.move(box.x + 260, y, { steps: 4 });
  await page.mouse.up();
  await expect.poll(() => width(header)).toBeGreaterThan(start + 50);
  await expect(handle).toHaveAttribute("aria-valuenow", String(await width(header)));
  expect(await cut(cell)).toBe(false);
  await other.hover();
  await cell.hover();
  await expect(cell).not.toHaveAttribute("title", /./);
  // The drag did not sort the list.
  await expect(page).not.toHaveURL(/sort=/);

  // Kept in this browser for the next visit.
  const wide = await width(header);
  await page.reload();
  await expect(rows(page).first()).toBeVisible();
  expect(await width(header)).toBe(wide);

  // A double click gives the default back.
  await handle.dblclick();
  await expect.poll(() => width(header)).toBe(start);
  expect(w.problems).toEqual([]);
});

// The screens with dates in their tables, at their default widths in a
// 1440 px window: no date or instant may be cut.
test("no date in a table is cut at the default widths", async ({ page, request }) => {
  const id = async (list: string, q: string) => {
    const res = await request.get(`${DEMO}/api/v1alpha1/${list}?${q}`);
    const body = (await res.json()) as { items: { id: string }[] };
    return body.items[0]?.id ?? "";
  };
  const cl = await id("clusters", "name=prod-us-gw");
  const mc = await id("machines", "hostname=prod-us-gw-w-019");
  const paths = ["/clusters", "/access/users", "/access/tokens", "/access/audit", "/changes", `/clusters/${cl}/changes`, `/clusters/${cl}/attachment`, `/machines/${mc}`];
  let seen = 0;
  const cuts: string[] = [];
  for (const path of paths) {
    await page.goto(DEMO + path);
    await expect(page.locator("main h1")).toBeVisible();
    await expect(page.locator("main")).not.toContainText("Loading", { timeout: 10_000 });
    const found = await page.locator("main table.t td").evaluateAll((cells) =>
      cells
        // A full date, or the changes' short "12-13 18:41".
        .filter((c) => /^(\d{4}-\d{2}-\d{2}|\d{2}-\d{2} \d{2}:\d{2})/.test((c.textContent ?? "").trim()))
        .map((c) => ({ text: (c.textContent ?? "").trim(), cut: c.scrollWidth > c.clientWidth, width: c.clientWidth })),
    );
    seen += found.length;
    cuts.push(...found.filter((f) => f.cut).map((f) => `${path}: "${f.text}" in ${f.width} px`));
  }
  expect(cuts).toEqual([]);
  expect(seen, "date cells checked").toBeGreaterThan(20);
});

// P5: a reaction to a keystroke or a drag within 50 ms at the median, never
// above 100 ms, with the processor slowed four times and a list of 60 rows.
// The budget is reported, not enforced: this test runs next to other
// browser tests, where the timings say as much about the load as about the
// code (the times of e2e/timing.spec.ts run alone). Set
// MINOSD_ENFORCE_TIMING=1 to fail on them. The test still fails when the
// drag or the keys do not work at all (no time measured).
test("widening a column stays within the interaction budget on a slow processor", async ({ page }) => {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 });
  await page.goto(LARGE + "/clusters");
  await expect(rows(page).first()).toContainText("cluster-0001");
  expect(await rows(page).count()).toBeGreaterThanOrEqual(30);
  const times = await page.getByRole("separator", { name: "Width of Name" }).evaluate(async (h) => {
    const table = h.closest("table") as HTMLTableElement;
    const box = h.getBoundingClientRect();
    const at = (x: number) => ({ bubbles: true, cancelable: true, composed: true, button: 0, pointerId: 7, pointerType: "mouse", clientX: x, clientY: box.y + 4 });
    const settle = async () => {
      await new Promise((r) => setTimeout(r, 0));
      table.getBoundingClientRect();
    };
    const drag: number[] = [];
    h.dispatchEvent(new PointerEvent("pointerdown", at(box.x)));
    for (let i = 1; i <= 30; i++) {
      const t0 = performance.now();
      h.dispatchEvent(new PointerEvent("pointermove", at(box.x + i * 6)));
      await settle();
      drag.push(performance.now() - t0);
    }
    const t0 = performance.now();
    h.dispatchEvent(new PointerEvent("pointerup", at(box.x + 180)));
    await settle();
    drag.push(performance.now() - t0);
    const keys: number[] = [];
    for (let i = 0; i < 20; i++) {
      const t = performance.now();
      h.dispatchEvent(new KeyboardEvent("keydown", { key: i % 2 ? "ArrowLeft" : "ArrowRight", bubbles: true, cancelable: true }));
      await settle();
      keys.push(performance.now() - t);
    }
    return { drag, keys };
  });
  const median = (xs: number[]) => [...xs].sort((a, b) => a - b)[Math.floor(xs.length / 2)] ?? Infinity;
  for (const [what, xs] of Object.entries(times)) {
    const report = `${what}: median ${median(xs).toFixed(1)} ms, max ${Math.max(...xs).toFixed(1)} ms`;
    console.log(report);
    expect(xs.length, report).toBeGreaterThan(0);
    test.info().annotations.push({ type: "timing", description: report });
    if (process.env.MINOSD_ENFORCE_TIMING === "1") {
      expect(median(xs), report).toBeLessThanOrEqual(50);
      expect(Math.max(...xs), report).toBeLessThanOrEqual(100);
    } else if (median(xs) > 50 || Math.max(...xs) > 100) {
      console.log(`OVER (report only): ${report}`);
    }
  }
});

for (const vw of [1366, 1280, 1024]) {
  test(`the changes keep their path readable at ${vw} px: Path at least 220 px, a short date, one cell for the values`, async ({ page }) => {
    const w = watch(page, DEMO);
    await page.setViewportSize({ width: vw, height: 800 });
    await page.goto(DEMO + "/changes");
    await expect(rows(page).first()).toBeVisible();
    expect(await width(page.getByRole("columnheader", { name: "Path" }))).toBeGreaterThanOrEqual(220);
    await expect(page.getByRole("columnheader", { name: "Before → After" })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "Before", exact: true })).toHaveCount(0);
    await expect(rows(page).first().locator("td").first()).toHaveText(/^\d\d-\d\d \d\d:\d\d · /);
    // The whole path is in reach without a pointer: a copy button with a name.
    await expect(rows(page).first().getByRole("button", { name: "Copy the path" })).toBeVisible();
    expect(w.problems).toEqual([]);
  });
}
