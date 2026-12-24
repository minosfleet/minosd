// The YAML editor under the hub's policy in the engines of Firefox and
// Safari (playwright.engines.config.ts): the editor mounts its styles in
// <style> elements with the page's nonce, and no engine may refuse one.
// Violations are caught by the event every engine raises, not by console
// text, which differs between them; each run also provokes one refusal, so
// that a catcher that sees nothing cannot pass.

import { expect, test } from "@playwright/test";

import { clusterId } from "./fleet";
import { WRITE } from "./servers";
import { watch } from "./watch";

declare global {
  interface Window {
    refused?: string[];
  }
}

test("the editor's styles and its completion apply under the policy, and nothing is refused", async ({ page, request }) => {
  await page.addInitScript(() => {
    window.refused = [];
    document.addEventListener("securitypolicyviolation", (e) => window.refused?.push(`${e.effectiveDirective} ${e.blockedURI}`), true);
  });
  const w = watch(page, WRITE, { allow: [422] });
  const cl = await clusterId(request, WRITE, "sandbox-a");
  await page.goto(`${WRITE}/clusters/${cl}/intent/edit`);
  const area = page.getByRole("textbox", { name: "Configuration YAML" });
  await expect(area).toBeFocused();
  // The editor's own rules: its gutters are a flex row, its content keeps spaces.
  await expect(page.locator(".cm-gutters")).toHaveCSS("display", "flex");
  await expect(page.locator(".cm-content")).toHaveCSS("white-space", "pre");
  await area.press("ControlOrMeta+a");
  await area.press("Backspace");
  await page.keyboard.type("mach");
  const tip = page.locator(".cm-tooltip-autocomplete");
  await expect(tip.getByRole("option", { name: /^machine/ })).toBeVisible();
  await expect(tip).toHaveCSS("position", "fixed");
  expect(await page.evaluate(() => window.refused)).toEqual([]);
  // The editor takes no option within 75 ms of showing the list
  // (interactionDelay): a person is slower, a test in a slow engine not.
  await page.waitForTimeout(150);
  await page.keyboard.press("Enter");
  await expect(page.locator(".cm-line").first()).toHaveText("machine:");
  expect(await page.evaluate(() => window.refused)).toEqual([]);
  // The catcher works in this engine: a style without the nonce is refused and seen.
  await page.evaluate(() => {
    const s = document.createElement("style");
    s.textContent = ":root { --without-nonce: on; }";
    document.head.append(s);
  });
  await expect.poll(() => page.evaluate(() => window.refused?.length)).toBe(1);
  expect(await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--without-nonce").trim())).toBe("");
  expect(w.problems.filter((p) => !/Content.Security.Policy|style-src/i.test(p))).toEqual([]);
});
