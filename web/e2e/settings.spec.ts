// The Settings tab against the development server: an edit saved twice into
// the cluster's text through the hub's structured edits, which keep one
// document of the machine configuration and pass every check of a save.

import { expect, test } from "@playwright/test";

import { api, clusterId, json } from "./fleet";
import { WRITE } from "./servers";

test("two saves of the settings keep one document of the machine configuration in the cluster's text", async ({ page, request }) => {
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  for (const value of ["billing", "platform"]) {
    await page.goto(`${WRITE}/clusters/${cl}/settings`);
    const row = page.locator("tr", { hasText: "team" });
    await row.getByRole("button", { name: "Edit" }).click();
    await page.getByLabel("New value").fill(value);
    await page.getByRole("button", { name: "Keep" }).click();
    await page.getByRole("button", { name: "Review 1 changes" }).click();
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("button", { name: "Review 0 changes" })).toBeVisible();
    const intent = await json<{ patches?: string }>(request, `${WRITE}${api}/clusters/${cl}/intent`);
    const text = intent.patches ?? "";
    expect(text).toContain(`team: "${value}"`);
    const machineDocs = text.split(/\n---\n/).filter((d) => /(^|\n)machine:/.test(d));
    expect(machineDocs, text).toHaveLength(1);
  }
});
