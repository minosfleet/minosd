// One scroll per page: no element inside a screen, a panel or a dialog
// scrolls on its own; panels grow with what they hold and the page scrolls.
// Every screen is walked, with its panels and dialogs open, and every element
// whose content is taller than its box and that scrolls (overflow auto or
// scroll) is named, unless the list below names it with its reason.

import { expect, test, type Page } from "@playwright/test";

import { screensOf, settled } from "./fleet";
import { DEMO, LARGE } from "./servers";

/** The elements that may scroll on their own, each with why. */
const ALLOWED: { selector: string; why: string }[] = [
  { selector: "main", why: "the page itself: the shell keeps its bars in place and the page scrolls between them" },
  {
    selector: ".tw",
    why: "a long list keeps at most 60 rows in the page and scrolls in its own box, with its header in sight and its columns wider than the window when the viewer widens them",
  },
  { selector: ".pal .list", why: "the palette's results, a menu the arrow keys move through, of a fixed height so that the field never moves while typing" },
];

/** What scrolls on its own on the page as it is now, other than what ALLOWED names. */
async function ownScrollers(page: Page): Promise<string[]> {
  return page.evaluate((allowed) => {
    const out: string[] = [];
    for (const el of document.querySelectorAll<HTMLElement>("body, body *")) {
      const s = getComputedStyle(el);
      if (!/auto|scroll/.test(s.overflowY) || el.scrollHeight <= el.clientHeight + 1) {
        continue;
      }
      if (allowed.some((sel) => el.matches(sel))) {
        continue;
      }
      const cls = typeof el.className === "string" && el.className ? `.${el.className.trim().split(/\s+/).join(".")}` : "";
      const where = el.closest("dialog")?.getAttribute("aria-labelledby") ? " (in a dialog)" : "";
      out.push(`${el.tagName.toLowerCase()}${cls}${where}: ${el.scrollHeight} > ${el.clientHeight}`);
    }
    return out;
  }, ALLOWED.map((a) => a.selector));
}

async function expectOneScroll(page: Page, what: string) {
  // A panel that has just opened or grown is measured once it is drawn.
  await page.waitForTimeout(200);
  expect(await ownScrollers(page), what).toEqual([]);
}

test("no element of any screen scrolls on its own", async ({ page, request }) => {
  test.setTimeout(120_000);
  const found: string[] = [];
  let walked = 0;
  for (const [path, title] of await screensOf(request)) {
    await page.goto(DEMO + path);
    await settled(page, title);
    await page.waitForTimeout(200);
    found.push(...(await ownScrollers(page)).map((f) => `${path} ${f}`));
    walked++;
  }
  expect(found).toEqual([]);
  expect(walked).toBe(31);
});

test("no element of the long lists' screens scrolls on its own, other than the lists", async ({ page }) => {
  for (const [path, title] of [
    ["/machines", "Machines"],
    ["/clusters", "Clusters"],
    ["/changes", "Changes"],
  ]) {
    await page.goto(LARGE + path);
    await settled(page, title);
    await expectOneScroll(page, `${path} of 1,000`);
  }
});

test("the forms and dialogs of a user's page grow with the page", async ({ page, request }) => {
  const users = await request.get(`${DEMO}/api/v1alpha1/users?pageSize=200`);
  const ari = ((await users.json()) as { items: { id: string; displayName?: string }[] }).items.find((u) => u.displayName === "Ari Jensen");
  expect(ari).toBeTruthy();
  await page.goto(`${DEMO}/access/users/${ari?.id ?? ""}`);
  await settled(page, "Ari Jensen");
  // The form of a new grant, in its side panel, on chosen clusters.
  await page.getByRole("button", { name: "+ access for Ari Jensen" }).click();
  const form = page.getByRole("form", { name: "Give Ari Jensen access" });
  await expect(form).toBeVisible();
  await form.getByRole("radio", { name: "Chosen clusters" }).check();
  await expect(form.getByRole("combobox", { name: "Find a cluster" })).toBeVisible();
  await expectOneScroll(page, "the form of a new grant on chosen clusters");
  // Its last part is reached by scrolling the page.
  const last = form.getByRole("button", { name: "Give access" });
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport();
});

// A panel taller than the window scrolls with the document. The screen it was
// opened on stays where it is, at the wheel over the panel and at a click that
// brings the panel's end into sight.
test("the screen stays in sight behind a tall panel", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 500 });
  await page.goto(DEMO + "/clusters?wizard=add");
  const panel = page.getByRole("dialog", { name: "Attach a cluster" });
  await expect(panel).toBeVisible();
  // As tall as the longest panels are, whatever this one holds now.
  await panel.evaluate((el) => {
    el.style.minHeight = "1400px";
  });
  const shell = page.locator("header.top");
  const top = async () => (await shell.boundingBox())?.y;
  expect(await top()).toBe(0);
  const box = await panel.boundingBox();
  await page.mouse.move((box?.x ?? 0) + 50, 300);
  await page.mouse.wheel(0, 600);
  // The panel moved, so the document did scroll.
  await expect.poll(async () => (await panel.boundingBox())?.y).toBeLessThan((box?.y ?? 0) - 300);
  expect(await top()).toBe(0);
  await expect(page.getByRole("heading", { level: 1, name: "Clusters" })).toBeInViewport();
});

test("the palette and the list of keys scroll nothing but the palette's results", async ({ page }) => {
  await page.goto(DEMO + "/");
  await settled(page, "Fleet overview");
  await page.keyboard.press("Control+k");
  await expect(page.getByRole("dialog", { name: "Search and commands" })).toBeVisible();
  await expectOneScroll(page, "the palette");
  await page.keyboard.press("Escape");
  await page.keyboard.press("?");
  await expect(page.getByRole("dialog", { name: "Keyboard" })).toBeVisible();
  await expectOneScroll(page, "the list of keys");
});

// A click on the free part of the window closes a panel when nothing would be
// lost; when something would, the panel stays and its foot says why, and only
// its close button closes it.
test("a click outside closes a panel that would lose nothing, and only the close button one that would", async ({ page }) => {
  await page.goto(DEMO + "/clusters?wizard=add");
  const panel = page.getByRole("dialog", { name: "Attach a cluster" });
  await expect(panel.getByLabel("Name", { exact: true })).toBeFocused();
  await page.mouse.click(300, 500);
  await expect(panel).toBeHidden();

  await page.keyboard.press("n");
  await expect(panel.getByLabel("Name", { exact: true })).toBeFocused();
  await page.keyboard.type("half-typed");
  await page.mouse.click(300, 500);
  await expect(panel).toBeVisible();
  await expect(panel.locator("p.keep")).toHaveText("What you typed is not saved: close with ✕ to drop it.");
  await page.keyboard.press("Escape");
  await expect(panel).toBeVisible();
  await expect(panel.getByLabel("Name", { exact: true })).toHaveValue("half-typed");
  // Emptied again, nothing would be lost: the line goes and a click outside closes.
  await panel.getByLabel("Name", { exact: true }).fill("");
  await expect(panel.locator("p.keep")).toHaveText("");
  await page.keyboard.type("again");
  await panel.getByRole("button", { name: "Close", exact: true }).click();
  await expect(panel).toBeHidden();
});

test("a click outside a dialog in the middle of the window closes it", async ({ page, request }) => {
  const users = await request.get(`${DEMO}/api/v1alpha1/users?pageSize=200`);
  const ari = ((await users.json()) as { items: { id: string; displayName?: string }[] }).items.find((u) => u.displayName === "Ari Jensen");
  await page.goto(`${DEMO}/access/users/${ari?.id ?? ""}`);
  await settled(page, "Ari Jensen");
  await page.getByRole("button", { name: /^Delete/ }).first().click();
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toBeVisible();
  await page.mouse.click(20, 20);
  await expect(dialog).toBeHidden();
});
