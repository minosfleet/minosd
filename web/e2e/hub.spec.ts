// The interface as the minosd binary serves it (make web-smoke-hub): the
// release build of the hub, with the interface embedded, started with an
// identity provider that does not exist. Nobody can sign in, so GET /me is
// answered 401 and every address shows the sign-in; what this checks is the
// serving: every screen opens from a direct link under the hub's own
// security headers, with no script error, no refusal of the content
// security policy, no request to another origin and no font; and that the
// sign-out form may reach the identity provider's origin and no other.
//
// The screens with data are checked against the development server
// (smoke.spec.ts, screens.spec.ts), which serves the same build through the
// same handler of the interface.

import { expect, test } from "@playwright/test";

import { HUB } from "./servers";
import { watch } from "./watch";

const cl = "cl-00000000000000000000000000";
const screens: [string, number][] = [
  ["/", 200],
  ["/clusters", 200],
  [`/clusters/${cl}`, 200],
  [`/clusters/${cl}/machines`, 200],
  [`/clusters/${cl}/changes`, 200],
  [`/clusters/${cl}/attachment`, 200],
  ["/machines", 200],
  ["/machines/m-00000000000000000000000000", 200],
  ["/changes", 200],
  ["/attach", 200],
  ["/access", 200],
  ["/access/bindings", 200],
  ["/access/tokens", 200],
  ["/access/audit", 200],
  ["/settings", 200],
  ["/no/such/screen", 404],
];

// What a hub without a session answers, and how Chromium reports it: the
// API's 401, the console line of each failed load, and the event stream,
// which gets problem details instead of events. Anything else is a problem.
const expected = [
  new RegExp(`^HTTP 401: ${HUB}/api/v1alpha1/`),
  /^console error: Failed to load resource: the server responded with a status of 401 \(Unauthorized\)$/,
  /^console error: Failed to load resource: the server responded with a status of 404 \(Not Found\)$/,
  /^console error: EventSource's response has a MIME type \("application\/problem\+json"\) that is not "text\/event-stream"\. Aborting the connection\.$/,
];

test("every screen opens from a direct link on the hub, under its policy, and asks only the hub", async ({ page }) => {
  const w = watch(page, HUB);
  for (const [path, status] of screens) {
    const res = await page.goto(HUB + path);
    expect(res?.status(), path).toBe(status);
    const csp = (await res?.headerValue("content-security-policy")) ?? "";
    expect(csp, path).toContain("default-src 'none'");
    expect(csp, path).toContain("require-trusted-types-for 'script'");
    expect(csp, path).not.toContain("unsafe");
    expect(await res?.headerValue("x-content-type-options"), path).toBe("nosniff");
    expect(await res?.headerValue("cache-control"), path).toBe("no-store");
    await expect(page.locator("main h1"), path).toHaveText("Not signed in");
    await expect(page.getByRole("link", { name: "Continue to sign-in" }), path).toHaveAttribute("href", `/auth/login?return_to=${encodeURIComponent(path)}`);
  }
  const scripts = w.requests.filter((u) => u.startsWith(`${HUB}/assets/`) && u.endsWith(".js"));
  expect(scripts.length).toBeGreaterThan(3);
  const unexpected = w.problems.filter(
    (p) => !expected.some((re) => re.test(p)) && p !== `HTTP 404: ${HUB}/no/such/screen`,
  );
  expect(unexpected).toEqual([]);
});

test("sign-in with the provider unreachable is a page of the hub, not raw problem details", async ({ page }) => {
  watch(page, HUB);
  await page.goto(`${HUB}/clusters`);
  await page.getByRole("link", { name: "Continue to sign-in" }).click();
  await expect(page.locator("h1")).toHaveText("Sign-in is not available");
  await expect(page.getByText("The identity provider cannot be reached; try again shortly")).toBeVisible();
  await page.getByRole("link", { name: "Back to minosd" }).click();
  await expect(page.locator("main h1")).toHaveText("Not signed in");
});

// The hub's policy names the issuer's origin in form-action; a browser
// checks every redirect of a form against it. The hub's own sign-out is
// replaced here by the browser's routing, so that its answer can be a
// redirect to either origin; GET /me says someone is signed in.
for (const [where, origin, reached] of [
  ["the issuer's origin", "https://idp.example.test", true],
  ["another origin", "https://elsewhere.example.test", false],
] as const) {
  test(`the sign-out form may be redirected to ${where}: ${reached}`, async ({ page }) => {
    const person = { kind: "user", userId: "us-1", person: { issuer: "https://idp.example.test", subject: "s", email: "a@example.test", groups: [] }, grants: [{ role: "viewer", scope: "fleet", clusterIds: [] }], expiresAt: new Date(Date.now() + 3600_000).toISOString() };
    await page.route(`${HUB}/api/v1alpha1/me`, (r) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(person) }));
    await page.route(`${HUB}/auth/logout`, (r) => r.fulfill({ status: 303, headers: { Location: `${origin}/end-session` } }));
    let arrived = false;
    await page.route(`${origin}/**`, (r) => {
      arrived = true;
      return r.fulfill({ status: 200, contentType: "text/html", body: "<!doctype html><title>provider</title>" });
    });
    const said: string[] = [];
    page.on("console", (m) => said.push(m.text()));
    page.on("requestfailed", (r) => said.push(`failed ${r.url()}: ${r.failure()?.errorText}`));
    await page.goto(`${HUB}/settings`);
    await page.locator("header.top .who > button").click();
    await page.locator("header.top").getByRole("button", { name: "Sign out" }).click();
    await page.waitForTimeout(1500);
    const why = `at ${page.url()}; ${said.join("; ")}`;
    // The browser does not route the request a redirect makes, so the
    // provider's page is not served here: a redirect the policy lets through
    // shows as the browser asking for that address (its name resolves
    // nowhere); one it refuses shows as a refusal of form-action.
    const asked = arrived || said.some((m) => m.startsWith(`failed ${origin}/end-session`));
    const refused = said.some((m) => m.includes("form-action"));
    expect({ asked, refused }, why).toEqual({ asked: reached, refused: !reached });
  });
}

test("the theme override is applied by its file under the policy", async ({ page }) => {
  const w = watch(page, HUB);
  await page.addInitScript(() => localStorage.setItem("minosd.theme", "dark"));
  await page.goto(`${HUB}/settings`);
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(w.problems.filter((p) => !expected.some((re) => re.test(p)))).toEqual([]);
});

// The headless browser asks for no favicon, so the page watch above never
// sees one: each icon link of index.html is fetched here, and must be a file
// of the hub itself, answered under its headers.
test("the favicon links resolve to files of the hub", async ({ request }) => {
  const index = await (await request.get(`${HUB}/`)).text();
  const icons = [...index.matchAll(/<link\s[^>]*rel="icon"[^>]*href="([^"]+)"/g)].map((m) => m[1] ?? "");
  expect(icons).toEqual(["/favicon-dark.svg", "/favicon-light.svg"]);
  for (const href of icons) {
    const url = new URL(href, HUB);
    expect(url.origin, href).toBe(new URL(HUB).origin);
    const res = await request.get(url.href);
    expect(res.status(), href).toBe(200);
    expect(res.headers()["content-type"], href).toBe("image/svg+xml");
    expect(res.headers()["content-security-policy"], href).toContain("default-src 'none'");
    expect(res.headers()["x-content-type-options"], href).toBe("nosniff");
    expect(res.headers()["cache-control"], href).toBe("no-cache");
  }
});

test("the hashed assets are kept, and an unknown asset is not a page", async ({ request }) => {
  const index = await (await request.get(`${HUB}/`)).text();
  const entry = /src="(\/assets\/index-[^"]+\.js)"/.exec(index)?.[1];
  expect(entry).toBeTruthy();
  const res = await request.get(HUB + entry, { headers: { "accept-encoding": "gzip" } });
  expect(res.status()).toBe(200);
  expect(res.headers()["cache-control"]).toBe("public, max-age=31536000, immutable");
  expect(res.headers()["content-encoding"]).toBe("gzip");
  const gone = await request.get(`${HUB}/assets/index-gone.js`);
  expect(gone.status()).toBe(404);
  expect(gone.headers()["content-type"]).not.toContain("html");
  const api = await request.get(`${HUB}/api/v1alpha1/nothing`);
  expect(api.status()).toBe(404);
  expect(api.headers()["content-type"]).toContain("problem+json");
});
