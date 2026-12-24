// The Settings tab against the development server: an edit saved twice into
// the cluster's text through the hub's structured edits, which keep one
// document of the machine configuration and pass every check of a save; and
// an edit of a label only the control planes have, which stays with them.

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
    await page.getByRole("button", { name: "Done" }).click();
    await page.getByRole("button", { name: "Review 1 change" }).click();
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("button", { name: "Review 0 changes" })).toBeVisible();
    const intent = await json<{ patches?: string }>(request, `${WRITE}${api}/clusters/${cl}/intent`);
    const text = intent.patches ?? "";
    expect(text).toContain(`team: "${value}"`);
    const machineDocs = text.split(/\n---\n/).filter((d) => /(^|\n)machine:/.test(d));
    expect(machineDocs, text).toHaveLength(1);
  }
});

test("an edit of a label only the control planes have goes to the control planes alone", async ({ page, request }) => {
  const cl = await clusterId(request, WRITE, "prod-us-gw");
  const layers = async () => (await json<{ items: { id: string; target: { kind: string; role?: string }; patches?: string }[] }>(request, `${WRITE}${api}/clusters/${cl}/intent/layers`)).items;
  const before = (await layers()).map((l) => l.id);
  await page.goto(`${WRITE}/clusters/${cl}/settings`);
  const row = page.locator("tr", { hasText: "exclude-from-external-load-balancers" });
  await expect(row).toContainText("3 of 24");
  await row.getByRole("button", { name: "Edit" }).click();
  await page.getByLabel("New value").fill("false");
  await page.getByRole("button", { name: "Done" }).click();
  await page.getByRole("button", { name: "Review 1 change" }).click();
  const to = page.getByRole("combobox", { name: "Applies to" });
  await expect(to).toHaveText("Control planes (3) (current)");
  await to.click();
  await page.getByRole("option", { name: /^All machines/ }).click();
  await expect(page.getByText(/^Also adds this value to 21 machines: prod-us-gw-w-001, .* and 13 more$/)).toBeVisible();
  await to.click();
  await page.getByRole("option", { name: /^Control planes/ }).click();
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByRole("button", { name: "Review 0 changes" })).toBeVisible();
  const made = (await layers()).find((l) => !before.includes(l.id));
  expect(made?.target).toEqual({ kind: "role", role: "controlplane" });
  expect(made?.patches).toContain('exclude-from-external-load-balancers": "false"');
  await request.delete(`${WRITE}${api}/clusters/${cl}/intent/layers/${made?.id}`);
});
