// Where the controls of every screen stand (buttons, links drawn as
// buttons, fields): none lies over another, two on one line are apart, and
// they sit on the same middle. A row without a layout rule, or a rule that
// reaches elements it was not written for, shows here whatever the screen.
// The bounds are distances between boxes, not pictures: a new font or
// colour changes nothing. playwright.config.ts runs this in Chromium, and
// playwright.engines.config.ts in Firefox's and Safari's engines.

import { expect, test, type Page } from "@playwright/test";

import { api, clusterId, json, screensOf, settled } from "./fleet";
import { DEMO, WRITE } from "./servers";

/** The least distance between two controls on one line, and how far their middles may differ, in CSS pixels. */
const GAP = 4;
const MIDDLE = 1.5;

/** What is wrong with where the controls of the open page stand, and how many controls and pairs were judged. */
async function misplaced(page: Page): Promise<{ wrong: string[]; controls: number; pairs: number }> {
  return page.evaluate(
    ({ GAP, MIDDLE }) => {
      type Box = { el: Element; l: number; t: number; r: number; b: number };
      // With a dialog open, the page under it is not judged: the dialog lies over it on purpose.
      const dialogs = [...document.querySelectorAll("[role='dialog'], dialog[open]")];
      const root = dialogs.at(-1) ?? document.body;
      const seen = (el: Element) => {
        for (let e: Element | null = el; e; e = e.parentElement) {
          const s = getComputedStyle(e);
          if (s.visibility === "hidden" || s.display === "none" || Number(s.opacity) === 0) {
            return false;
          }
        }
        return true;
      };
      // A control's box as shown: cut by every ancestor that clips.
      const shown = (el: Element): Box | null => {
        const q = el.getBoundingClientRect();
        const b = { el, l: q.left, t: q.top, r: q.right, b: q.bottom };
        for (let e = el.parentElement; e && e !== document.body; e = e.parentElement) {
          if (getComputedStyle(e).overflow !== "visible") {
            const c = e.getBoundingClientRect();
            b.l = Math.max(b.l, c.left);
            b.t = Math.max(b.t, c.top);
            b.r = Math.min(b.r, c.right);
            b.b = Math.min(b.b, c.bottom);
          }
        }
        return b.r - b.l > 2 && b.b - b.t > 2 ? b : null;
      };
      const name = (el: Element) =>
        `${el.tagName.toLowerCase()}${el.className && typeof el.className === "string" ? `.${el.className.trim().split(/\s+/).join(".")}` : ""} "${(el.getAttribute("aria-label") ?? el.textContent ?? "").trim().slice(0, 30)}"`;
      // Placed over its field on purpose (the clear button of a filter).
      const placed = (el: Element) => ["absolute", "fixed", "sticky"].includes(getComputedStyle(el).position);
      const boxes = [...root.querySelectorAll("button, a.btn, input, select, textarea")]
        .filter(seen)
        .map(shown)
        .filter((b): b is Box => b !== null);
      const wrong: string[] = [];
      let pairs = 0;
      boxes.forEach((a, i) => {
        for (const b of boxes.slice(i + 1)) {
          if (a.el.contains(b.el) || b.el.contains(a.el)) {
            continue;
          }
          const x = Math.min(a.r, b.r) - Math.max(a.l, b.l);
          const y = Math.min(a.b, b.b) - Math.max(a.t, b.t);
          if (x > 1 && y > 1 && !placed(a.el) && !placed(b.el)) {
            wrong.push(`${name(a.el)} and ${name(b.el)} overlap by ${x.toFixed(1)} x ${y.toFixed(1)}`);
            continue;
          }
          // Neighbours in one row: children of one parent whose heights share more than half of the lower one. Parts of one control (a segmented choice, tabs) may be closer.
          const parent = a.el.parentElement;
          if (parent !== b.el.parentElement || !parent || y <= Math.min(a.b - a.t, b.b - b.t) / 2) {
            continue;
          }
          if (parent.matches(".seg, .tabs, [role='radiogroup'], [role='tablist'], [role='toolbar']") || placed(a.el) || placed(b.el)) {
            continue;
          }
          pairs++;
          if (-x < GAP) {
            wrong.push(`${name(a.el)} and ${name(b.el)} are ${(-x).toFixed(1)} px apart`);
          }
          const middle = Math.abs((a.t + a.b) / 2 - (b.t + b.b) / 2);
          if (middle > MIDDLE) {
            wrong.push(`the middles of ${name(a.el)} and ${name(b.el)} are ${middle.toFixed(1)} px apart`);
          }
        }
      });
      return { wrong, controls: boxes.length, pairs };
    },
    { GAP, MIDDLE },
  );
}

for (const [what, viewport] of [
  ["a desktop", { width: 1440, height: 900 }],
  ["a narrow window", { width: 900, height: 900 }],
] as const) {
  test(`the controls of every screen are apart and on one line in ${what}`, async ({ page, request }) => {
    test.setTimeout(180_000);
    await page.setViewportSize(viewport);
    const wrong: string[] = [];
    let controls = 0;
    let pairs = 0;
    for (const [path, title] of await screensOf(request)) {
      await page.goto(DEMO + path);
      await settled(page, title);
      const m = await misplaced(page);
      controls += m.controls;
      pairs += m.pairs;
      wrong.push(...m.wrong.map((w) => `${path}: ${w}`));
    }
    expect(wrong).toEqual([]);
    // The walk judged something: every screen has controls, and rows of them.
    expect(controls).toBeGreaterThan(100);
    expect(pairs).toBeGreaterThan(20);
  });
}

// A card cut a table wider than itself at its edge, and nothing scrolled:
// on a phone the state of a machine against the configuration could not be
// read at all. A table's cells are inside every box that cuts, or inside
// one that scrolls to them; and no column is left without width.
for (const width of [390, 768, 1280]) {
  test(`no table is cut where it cannot be scrolled to at ${width} px`, async ({ page, request }) => {
    test.setTimeout(180_000);
    await page.setViewportSize({ width, height: 900 });
    const wrong: string[] = [];
    let tables = 0;
    const intent = `/clusters/${await clusterId(request, DEMO, "prod-us-gw")}/intent?view=differences`;
    for (const [path, title] of [["/", "Overview"] as const, ["/clusters", "Clusters"] as const, ...(await screensOf(request)), [intent, "Configuration"] as const]) {
      await page.goto(DEMO + path);
      await settled(page, title);
      if (path === "/") {
        // On a phone the alerts lost their own text, and the clusters their state.
        await expect(page.getByRole("table", { name: "Alerts" }).locator("tbody tr").first()).toBeVisible();
      }
      if (path === intent) {
        await expect(page.getByRole("table", { name: "Machines" }).locator("tbody a").first()).toBeVisible();
      }
      const seen = await page.evaluate(() => {
        const all = [...document.querySelectorAll("table")].filter((t) => t.getBoundingClientRect().width > 0);
        const cut = all.filter((t) => {
          let right = t.getBoundingClientRect().right;
          for (let e = t.parentElement; e; e = e.parentElement) {
            const x = getComputedStyle(e).overflowX;
            const edge = e.getBoundingClientRect().right;
            if (x === "auto" || x === "scroll") {
              // What scrolls is itself inside the boxes around it.
              right = edge;
            } else if (x !== "visible" && right > edge + 1) {
              return true;
            }
          }
          return false;
        });
        const name = (t: Element) => t.getAttribute("aria-label") ?? (t.textContent ?? "").slice(0, 40);
        // A column left with no width writes its text a letter to a line.
        const thin = all.filter((t) =>
          [...t.querySelectorAll("td")].some((c) => {
            const st = getComputedStyle(c);
            const room = c.clientWidth - parseFloat(st.paddingLeft) - parseFloat(st.paddingRight);
            return st.visibility !== "hidden" && c.clientHeight > 0 && room < 24 && c.innerText.trim().length > 3;
          }),
        );
        // A state's word is read whole: it is drawn with its icon, so no ellipsis says it goes on.
        const words = all.flatMap((t) =>
          [...t.querySelectorAll("td")]
            .filter((c) => {
              const st = getComputedStyle(c);
              const box = c.getBoundingClientRect();
              return st.visibility !== "hidden" && box.width > 1 && [...c.querySelectorAll(".s")].some((e) => e.getBoundingClientRect().right > box.right + 1);
            })
            .map((c) => `${name(t)}, "${c.innerText.trim().slice(0, 20)}" cut in its cell`),
        );
        return { tables: all.length, cut: [...cut.map(name), ...thin.map((t) => `${name(t)}, a column without width`), ...new Set(words)] };
      });
      tables += seen.tables;
      wrong.push(...seen.cut.map((w) => `${path}: ${w}`));
    }
    expect(wrong).toEqual([]);
    expect(tables).toBeGreaterThan(15);
  });
}

// The Activity's columns took 640 px and more, so a phone and a tablet
// scrolled to see how an entry ended. Every part of an entry is inside the
// window, its details and what they hold too.
for (const width of [390, 430, 768, 1023, 1024, 1280]) {
  test(`a cluster's Activity needs no sideways scroll at ${width} px`, async ({ page, request }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`${DEMO}/clusters/${await clusterId(request, DEMO, "prod-us-gw")}/history`);
    await settled(page, "Activity");
    const table = page.getByRole("table", { name: "Activity of prod-us-gw" });
    const entries = table.locator("tr.ev");
    await expect(entries.first()).toBeVisible();
    await entries.first().getByRole("button", { name: /^Details of/ }).click();
    await expect(table.locator("tr.xrow")).toBeVisible();
    const seen = await table.evaluate((t) => {
      const box = t.parentElement as HTMLElement;
      const edge = Math.min(box.getBoundingClientRect().right, innerWidth) + 0.5;
      const parts = [...t.querySelectorAll("tr.ev > td:not(:nth-child(3)), tr.xrow .xin")];
      return {
        scrolls: box.scrollWidth - box.clientWidth,
        page: document.documentElement.scrollWidth - innerWidth,
        outside: parts.filter((e) => e.getBoundingClientRect().right > edge).map((e) => (e.textContent ?? "").slice(0, 40)),
        // What an entry says of its end is read whole.
        cut: [...t.querySelectorAll("tr.ev > td:nth-child(6)")].filter((e) => e.scrollWidth > e.clientWidth).map((e) => e.textContent),
        entries: t.querySelectorAll("tr.ev").length,
      };
    });
    expect(seen).toEqual({ scrolls: 0, page: 0, outside: [], cut: [], entries: seen.entries });
    expect(seen.entries).toBeGreaterThan(2);
    expect((await misplaced(page)).wrong).toEqual([]);
  });
}

// An upgrade's page while a budget holds a drain. The machines' table was
// wider than its card: the notes under it lost their ends, the steps had no
// width at all, and a phone scrolled sideways.
for (const width of [320, 390, 768, 1024, 1280, 1440]) {
  test(`an upgrade that waits for a held pod is read whole at ${width} px`, async ({ page, request }) => {
    const cl = await clusterId(request, DEMO, "prod-us-gw");
    const path = (await screensOf(request)).map(([p]) => p).find((p) => /\/upgrades\/up-/.test(p));
    expect(path).toBeTruthy();
    await page.setViewportSize({ width, height: 900 });
    await page.route(new RegExp(`/api/v1alpha1/clusters/${cl}/upgrade-requests/up-[^/]+$`), async (route) => {
      const r = await (await route.fetch()).json();
      const m = r.machines.at(-1);
      Object.assign(r, { state: "running", endedAt: undefined, reason: undefined, pausedFor: undefined, nextStep: undefined });
      Object.assign(m, { state: "pending", reason: "drainHeld", endedAt: undefined, takesPicks: true, heldUntil: new Date(Date.now() + 9 * 60_000).toISOString() });
      m.holds = [
        { always: true, budgets: ["db"], controllerKind: "Deployment", controllerName: "db", currentHealthy: 1, desiredHealthy: 1, disruptionsAllowed: 0, expectedPods: 1, namespace: "shop", pod: "db-665b7bd9f4-bh99p", podUid: "ce6e7237-2c20-4993-b6e9-b6bc8c3ac295" },
      ];
      await route.fulfill({ json: r });
    });
    await page.goto(DEMO + path);
    const table = page.getByRole("table", { name: "Machines", exact: true });
    const held = table.getByRole("table", { name: /^Pods blocked by a PDB/ });
    await expect(held).toBeVisible();
    const seen = await table.evaluate((t) => {
      const card = (t.closest("section") as HTMLElement).getBoundingClientRect();
      const edge = Math.min(card.right, innerWidth) + 0.5;
      const shown = (e: Element) => getComputedStyle(e).display !== "none";
      const cells = [...t.querySelectorAll("td, th, p")].filter(shown);
      return {
        page: document.documentElement.scrollWidth - innerWidth,
        outside: cells.filter((e) => e.getBoundingClientRect().right > edge).map((e) => (e.textContent ?? "").slice(0, 40)),
        // The steps' chips have a column of their own, and the rows are as tall as what they show.
        steps: [...t.querySelectorAll(".cs .c")].filter((e) => e.getBoundingClientRect().right > (e.closest("td") as HTMLElement).getBoundingClientRect().right + 0.5).length,
        cut: [...t.querySelectorAll(".pick td, .pick th, td.held p, .host > *")].filter(shown).filter((e) => e.scrollWidth > e.clientWidth + 1).map((e) => e.textContent),
      };
    });
    expect(seen).toEqual({ page: 0, outside: [], steps: 0, cut: [] });
    expect((await misplaced(page)).wrong).toEqual([]);
  });
}

// The rule itself can fail: the faults it is for, put back one at a time on
// a row of actions (once three of an empty Configuration page touched, one
// of them higher).
test("touching, crooked and overlapping controls are seen", async ({ page, request }) => {
  const cl = await clusterId(request, DEMO, "prod-us-gw");
  const acts = page.getByRole("button", { name: "Add patch…" }).locator("xpath=..");
  for (const { fault, row, second, said } of [
    { fault: "touching", row: ["gap", "0"], second: null, said: / are 0\.0 px apart/ },
    { fault: "crooked", row: ["align-items", "flex-start"], second: ["margin-top", "6px"], said: /the middles of .* px apart/ },
    { fault: "overlapping", row: null, second: ["margin-left", "-30px"], said: / overlap by / },
  ]) {
    await page.goto(`${DEMO}/clusters/${cl}/intent`);
    await settled(page, "Configuration");
    await expect(acts).toHaveCount(1);
    expect((await misplaced(page)).wrong, `before: ${fault}`).toEqual([]);
    // Through the element's style object: the page's policy refuses a style sheet of the test's own.
    await acts.evaluate(
      (el, { row, second }) => {
        const set = (e: Element | undefined, d: string[] | null) => d && (e as HTMLElement).style.setProperty(d[0] ?? "", d[1] ?? "");
        // The header lays the page's actions out itself: the slot between is no box.
        let box: Element | null = el;
        while (box && getComputedStyle(box).display === "contents") {
          box = box.parentElement;
        }
        set(box ?? el, row);
        set(el.children[1], second);
      },
      { row, second },
    );
    const { wrong } = await misplaced(page);
    expect(wrong.some((w) => said.test(w)), `${fault}: ${wrong.join("; ") || "nothing seen"}`).toBe(true);
  }
});

test("an apply's machines keep the end of their rows in sight at 1280, and say each machine's role where a title does not", async ({ page, request }) => {
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  const list = await json<{ items: { id: string; machines: { state: string }[] }[] }>(request, `${WRITE}${api}/clusters/${cl}/apply-requests`);
  const some = list.items.find((r) => r.machines.some((m) => m.state !== "notChosen"));
  expect(some, "an apply with machines").toBeTruthy();
  for (const [width, role] of [[1280, false], [1700, true]] as const) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`${WRITE}/clusters/${cl}/intent/requests/${some?.id ?? ""}`);
    const table = page.getByRole("table", { name: "Machines" });
    await expect(table).toBeVisible();
    const room = await table.evaluate((el) => {
      const box = el.parentElement as HTMLElement;
      return { over: box.scrollWidth - box.clientWidth, card: box.clientWidth, role: (el.querySelector("td.role") as HTMLElement).offsetWidth };
    });
    expect(room.over, `${width} wide`).toBeLessThanOrEqual(0);
    expect(room.role > 1, `${width} wide, the card ${room.card}: the role's column takes ${room.role}`).toBe(role);
  }
});
