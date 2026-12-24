// The one menu of the console (src/ui/Choice.tsx) in a real browser: what
// jsdom has not, the popover over a page, its focus and its place.

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

import { clusterId } from "./fleet";
import { WRITE } from "./servers";

test("a menu is worked from the keyboard, gives the focus back, and has no accessibility violation", async ({ page }) => {
  await page.goto(WRITE + "/access/tokens");
  const role = page.getByRole("form", { name: "Create token" }).getByRole("combobox", { name: "Role" });
  await role.focus();
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("option")).toHaveCount(3);
  const axe = await new AxeBuilder({ page }).include("main").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(axe.violations).toEqual([]);
  await page.keyboard.press("End");
  const last = (await page.getByRole("option").last().locator("span").textContent()) ?? "";
  await page.keyboard.press("Enter");
  await expect(page.getByRole("option")).toHaveCount(0);
  expect(last).toContain(await role.innerText());
  await expect(role).toBeFocused();
});

test("a click on the open menu's button and a click beside it both close it", async ({ page }) => {
  await page.goto(WRITE + "/access/tokens");
  const role = page.getByRole("form", { name: "Create token" }).getByRole("combobox", { name: "Role" });
  await role.click();
  await expect(page.getByRole("option").first()).toBeVisible();
  await role.click();
  await expect(page.getByRole("option")).toHaveCount(0);
  await role.click();
  await expect(page.getByRole("option").first()).toBeVisible();
  await page.getByRole("heading", { level: 1 }).click();
  await expect(page.getByRole("option")).toHaveCount(0);
  await expect(role).toHaveAttribute("aria-expanded", "false");
});

test("a long menu is searched, and stays inside the window", async ({ page, request }) => {
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  await page.setViewportSize({ width: 390, height: 700 });
  await page.goto(`${WRITE}/clusters/${cl}/intent?view=machine`);
  const machine = page.getByRole("combobox", { name: "Machine" });
  await machine.click();
  const search = page.getByRole("combobox", { name: "Search" });
  await expect(search).toBeFocused();
  const box = await page.locator(".ddm:popover-open").boundingBox();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(390);
  expect(box!.y + box!.height).toBeLessThanOrEqual(700);
  await search.fill("w-019");
  await expect(page.getByRole("option")).toHaveCount(1);
  await page.keyboard.press("Enter");
  await expect(machine).toHaveText("prod-us-gw-w-019");
  await expect(machine).toBeFocused();
});
