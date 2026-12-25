// Who is signed in, in a real browser against the development server. The
// in-memory API always says a developer is signed in; the other answers of
// GET /me are given by the browser's request routing, and so is the hub's
// sign-out, which the development server does not have.

import { expect, test, type Page } from "@playwright/test";

import { DEMO } from "./servers";

const ME = "**/api/v1alpha1/me";
const problem = (status: number, title: string, detail?: string) => ({
  status,
  contentType: "application/problem+json",
  body: JSON.stringify({ title, status, detail }),
});

/** The paths of the API the page asked for. */
function apiCalls(page: Page): string[] {
  const calls: string[] = [];
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (u.pathname.startsWith("/api/")) calls.push(u.pathname);
  });
  return calls;
}

test("a load without a session shows the sign-in, whose link carries the address, and reads nothing else", async ({ page }) => {
  await page.route(ME, (r) => r.fulfill(problem(401, "Unauthorized", "the session or token is missing, invalid or expired; sign in again")));
  const calls = apiCalls(page);
  await page.goto(`${DEMO}/clusters?sort=name#top`);
  const go = page.getByRole("link", { name: "Sign in" });
  await expect(go).toHaveAttribute("href", "/auth/login?return_to=%2Fclusters%3Fsort%3Dname%23top");
  await expect(page.locator("h1")).toHaveText("Sign in to minosd");
  await page.waitForTimeout(500);
  expect(calls).toEqual(["/api/v1alpha1/me"]);
});

test("a 503, or no answer, never shows the sign-in", async ({ page }) => {
  await page.route(ME, (r) => r.fulfill(problem(503, "Service Unavailable", "can't connect to the identity provider; try again shortly")));
  await page.goto(`${DEMO}/clusters`);
  await expect(page.locator("h1")).toHaveText("minosd is unavailable");
  await expect(page.getByText("503, service unavailable")).toBeVisible();
  await expect(page.locator('a[href^="/auth/login"]')).toHaveCount(0);

  await page.unroute(ME);
  await page.route(ME, (r) => r.abort("connectionrefused"));
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByText("No response")).toBeVisible();
  await expect(page.locator('a[href^="/auth/login"]')).toHaveCount(0);

  await page.unroute(ME);
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.locator("header.top")).toContainText("Sign out");
});

test("sign-out is a form the browser posts with no field, and the page after it says so", async ({ page }) => {
  let sent: { method: string; body: string | null; type?: string } | undefined;
  await page.route("**/auth/logout", async (r) => {
    sent = { method: r.request().method(), body: r.request().postData(), type: await r.request().headerValue("content-type") ?? undefined };
    await r.fulfill({ status: 303, headers: { Location: "/signed-out" } });
  });
  await page.goto(`${DEMO}/`);
  const status = page.locator("header.top");
  await expect(status).toContainText("Developer");
  await expect(status).toContainText("admin on all clusters");
  // The session has ended: the hub now answers 401 (the in-memory API
  // always says someone is signed in).
  await page.route(ME, (r) => r.fulfill(problem(401, "Unauthorized")));
  await status.locator(".who > button").click();
  await status.getByRole("button", { name: "Sign out" }).click();
  await expect(page).toHaveURL(`${DEMO}/signed-out`);
  expect(sent?.method).toBe("POST");
  expect(sent?.body ?? "").toBe("");
  await expect(page.locator("h1")).toHaveText("Signed out");
  await expect(page.getByText(/You may still be signed in to your identity provider/)).toBeVisible();
});

test("the signed-out page opened while signed in goes to the console", async ({ page }) => {
  await page.goto(`${DEMO}/signed-out`);
  await expect(page).toHaveURL(`${DEMO}/`);
  await expect(page.locator("header.top")).toContainText("Sign out");
});

test("back from the provider's sign-out, the page says signed out without the provider sentence", async ({ page }) => {
  await page.route("**/auth/logout", (r) => r.fulfill({ status: 303, headers: { Location: "/" } }));
  await page.goto(`${DEMO}/`);
  await expect(page.locator("header.top")).toContainText("Developer");
  await page.route(ME, (r) => r.fulfill(problem(401, "Unauthorized")));
  await page.locator("header.top .who > button").click();
  await page.locator("header.top").getByRole("button", { name: "Sign out" }).click();
  await expect(page.locator("h1")).toHaveText("Signed out");
  await expect(page.getByText(/may still be signed in/)).toHaveCount(0);
  await page.reload();
  await expect(page.locator("h1")).toHaveText("Sign in to minosd");
});

test("nothing on the page moves when GET /me answers late", async ({ page }) => {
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
          w.moved.push(`${el?.tagName}.${el?.className} "${el?.textContent?.slice(0, 30)}"`);
        }
      }
    }).observe({ type: "layout-shift", buffered: true });
  });
  await page.route(ME, async (r) => {
    await new Promise((done) => setTimeout(done, 800));
    await r.continue();
  });
  for (const width of [1440, 700, 380]) {
    await page.setViewportSize({ width, height: 800 });
    await page.goto(`${DEMO}/clusters`);
    await expect(page.locator("header.top")).toContainText("Sign out");
    // Who is signed in stays in the top bar at every width; sign-out is in its menu.
    await expect(page.locator("header.top .who > button")).toBeVisible();
    await page.waitForTimeout(1500);
    const { shift, moved } = await page.evaluate(() => {
      const w = window as unknown as { shift: number; moved: string[] };
      return { shift: w.shift, moved: w.moved };
    });
    expect(shift, `${width}px: ${moved.join("; ")}`).toBe(0);
  }
});

// The five states, light and dark, for the record of a change. Only when
// MINOSD_SCREENS names a directory.
const shots = process.env.MINOSD_SCREENS;
test("screenshots of the five states", async ({ page }) => {
  test.skip(!shots, "MINOSD_SCREENS is not set");
  const person = { kind: "user", userId: "us-1", person: { issuer: "https://id.example.org", subject: "s-1", email: "alex@example.org", groups: ["platform"] }, grants: [{ role: "admin", scope: "fleet", clusterIds: [] }, { role: "operator", scope: "clusters", clusterIds: ["cl-a", "cl-b"] }], expiresAt: new Date(Date.now() + 3600_000).toISOString() };
  const states: [string, string, Parameters<Page["route"]>[1] | null][] = [
    ["signin", "/clusters", (r) => r.fulfill(problem(401, "Unauthorized"))],
    ["roles", "/clusters", (r) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(person) })],
    ["no-role", "/", (r) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ ...person, person: { ...person.person, email: "sam@example.org", groups: ["contractors", "eu-staff"] }, grants: [] }) })],
    ["unreachable", "/", (r) => r.fulfill(problem(503, "Service Unavailable", "can't connect to the identity provider; try again shortly"))],
    ["signed-out", "/signed-out", null],
  ];
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    for (const [name, path, answer] of states) {
      await page.unroute(ME);
      if (answer) await page.route(ME, answer);
      await page.goto(DEMO + path);
      await expect(page.locator("h1").first()).toBeVisible();
      await page.waitForTimeout(400);
      await page.screenshot({ path: `${shots}/${name}${scheme === "dark" ? "-dark" : ""}.png` });
    }
  }
});
