// No screen asks the hub without end for what the hub refuses to give. A
// read that fails is drawn as failed; a screen that waited for it and then
// draws a part with the same read would start it again, and wait again.

import { expect, test, type BrowserContext, type Page } from "@playwright/test";

import { screensOf } from "./fleet";
import { DEMO } from "./servers";

const API = "/api/v1alpha1";
// Who is signed in and the live stream have answers and retries of their own (session.spec.ts, live.test.ts).
const own = [`${API}/me`, `${API}/events`];
// The cluster, the machine or the person the address names: without it there is no screen to draw.
const subject = /^\/api\/v1alpha1\/(clusters|machines|users)\/[^/]+$/;
// A read may be asked by the first screen and by a part of it; a loop asks hundreds of times a second,
// or, for a 500 with its two retries, twice as often as it should within the time a page is watched.
const TIMES = 4;

/** Every read of the API the page starts, by its address, with how often. */
function readsOf(page: Page): Map<string, number> {
  const reads = new Map<string, number>();
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (r.method() === "GET" && u.pathname.startsWith(API)) {
      reads.set(u.pathname + u.search, (reads.get(u.pathname + u.search) ?? 0) + 1);
    }
  });
  return reads;
}

/** Runs the jobs, a few pages at a time. */
async function each<T>(jobs: T[], run: (job: T) => Promise<void>) {
  const left = [...jobs];
  await Promise.all(Array.from({ length: 6 }, async () => {
    for (let j = left.shift(); j !== undefined; j = left.shift()) await run(j);
  }));
}

/** Opens a screen whose reads of these paths are refused, and gives the reads asked too often. */
async function refused(context: BrowserContext, path: string, status: number, refuse: (pathname: string) => boolean, ms: number): Promise<string[]> {
  const page = await context.newPage();
  const reads = readsOf(page);
  await page.route(`**${API}/**`, (r) =>
    r.request().method() === "GET" && refuse(new URL(r.request().url()).pathname)
      ? r.fulfill({ status, contentType: "application/problem+json", body: JSON.stringify({ title: "Refused", status }) })
      : r.continue(),
  );
  const first = page.waitForResponse((r) => r.status() === status, { timeout: 20_000 }).catch(() => undefined);
  await page.goto(DEMO + path);
  await first;
  await page.waitForTimeout(ms);
  const often = [...reads].filter(([, n]) => n > TIMES).map(([url, n]) => `${path}: ${url} asked ${n} times`);
  await page.close();
  return often;
}

for (const status of [401, 403, 500]) {
  test(`no screen asks again and again when every read but its subject is refused with ${status}`, async ({ context, request }) => {
    test.setTimeout(180_000);
    const often: string[] = [];
    await each(await screensOf(request), async ([path]) => {
      const refuse = (p: string) => !own.includes(p) && !subject.test(p);
      often.push(...(await refused(context, path, status, refuse, status === 500 ? 6500 : 1000)));
    });
    expect(often).toEqual([]);
  });
}

test("no screen asks again and again when one of its reads is refused", async ({ context, request }) => {
  test.setTimeout(240_000);
  const jobs: { path: string; read: string }[] = [];
  await each(await screensOf(request), async ([path]) => {
    const page = await context.newPage();
    const reads = readsOf(page);
    await page.goto(DEMO + path);
    await page.waitForLoadState("load");
    await page.waitForTimeout(1000);
    const paths = new Set([...reads.keys()].map((u) => new URL(DEMO + u).pathname));
    jobs.push(...[...paths].filter((p) => !own.includes(p)).map((read) => ({ path, read })));
    await page.close();
  });
  expect(jobs.length).toBeGreaterThan(100);
  const often: string[] = [];
  await each(jobs, async ({ path, read }) => void often.push(...(await refused(context, path, 403, (p) => p === read, 700))));
  expect(often).toEqual([]);
});
