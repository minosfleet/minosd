// The timing half of the interface's budget (docs/adr/0008), on the
// production build in a headless browser with the processor slowed four
// times (calibrated: below): each screen opened from a direct link on a typical link
// (9 Mbit/s, 100 ms) and on a slow one (1 Mbit/s, 150 ms), a repeat visit
// with a warm cache, and moving between screens inside the application
// (a first visit of each screen, then a second). It runs alone, one worker
// (playwright.timing.config.ts, make web-timing): next to other browser
// tests the times say as much about the load as about the code.
//
// "Usable" is: the screen's heading is in the page, no read of the API is
// in flight, and that has held for one more animation frame.

import { expect, test, type CDPSession, type Page } from "@playwright/test";

import { benchmarkIndex, calibrate, REFERENCE_SCORE, SLOWDOWN } from "../scripts/cpu-calibrate";
import { DEMO, LARGE } from "./servers";

test.setTimeout(5 * 60_000);

const API = "/api/v1alpha1";
// The processor is slowed to the reference machine slowed four times: the
// rate is calibrated once, before the tests, on this browser
// (scripts/cpu-calibrate.ts). MINOSD_TIMING_RATE fixes it instead (the
// reference machine itself is measured so, with 4).
let CPU = 0;

test.beforeAll(async ({ browser }) => {
  const page = await browser.newPage();
  const cdp = await page.context().newCDPSession(page);
  const score = async (rate: number) => {
    await cdp.send("Emulation.setCPUThrottlingRate", { rate });
    return page.evaluate(benchmarkIndex);
  };
  // V8 warms up on the first run; the unslowed score is the median of three.
  await score(1);
  const measure = async (rate: number) => {
    if (rate !== 1) {
      return score(rate);
    }
    const xs = [await score(1), await score(1), await score(1)];
    return xs.sort((a, b) => a - b)[1];
  };
  const fixed = Number(process.env.MINOSD_TIMING_RATE ?? "");
  if (fixed > 0) {
    CPU = fixed;
    console.log(`cpu: rate fixed at ${fixed}; this browser scores ${await measure(1)} unslowed and ${await measure(fixed)} at that rate`);
  } else {
    const c = await calibrate(measure, REFERENCE_SCORE / SLOWDOWN);
    CPU = c.rate;
    console.log(`cpu: this browser scores ${c.host} unslowed; rate ${c.rate} gives ${c.score}, the reference's ${REFERENCE_SCORE} slowed ${SLOWDOWN} times is ${c.target}`);
  }
  await page.close();
});
// Each link with the most a direct link may take until the screen is
// usable, and the most a repeat visit on that link may take (none: not
// held on that link).
const LINKS = [
  { latency: 100, kbit: 9000, usable: 2000, repeat: 1500, editor: 2000 },
  { latency: 150, kbit: 1000, usable: 4000, repeat: Infinity, editor: 6500 },
];
// The two screens that edit a text load the YAML editor besides (about
// 130 kB): on the slow link a direct link to them is held to the editor's
// own limit (5.7 s measured on 2026-12-15).
const EDITS = /\/intent\/(edit|layers\/)|[?&]patch\b/;
const MOVE = { median: 150, max: 200 };
type Link = (typeof LINKS)[number];

async function ids(page: Page, base: string) {
  const get = async (p: string) => (await (await page.request.get(base + API + p)).json()) as { items: { id: string; name?: string }[] };
  const cl = (await get("/clusters?q=prod-us-gw")).items.find((c) => c.name === "prod-us-gw") ?? (await get("/clusters")).items[0];
  const m = (await get(`/clusters/${cl.id}/machines`)).items[0];
  const r = (await get(`/clusters/${cl.id}/apply-requests`)).items[0];
  const up = (await get(`/clusters/${cl.id}/upgrade-requests`)).items[0];
  const u = (await get("/users")).items[0];
  return { c: cl.id, m: m?.id, r: r?.id, up: up?.id, u: u?.id };
}

function screens(x: { c: string; m?: string; r?: string; up?: string; u?: string }): string[] {
  const c = `/clusters/${x.c}`;
  return [
    "/",
    "/clusters",
    c,
    `${c}/machines`,
    `${c}/changes`,
    `${c}/attachment`,
    `${c}/intent`,
    `${c}/intent/edit`,
    `${c}/intent/requests`,
    ...(x.r ? [`${c}/intent/requests/${x.r}`] : []),
    `${c}/upgrades`,
    `${c}/upgrades/new?step=checks&to=v1.14.7`,
    ...(x.up ? [`${c}/upgrades/${x.up}`] : []),
    `${c}/history`,
    `${c}/access`,
    `${c}/settings`,
    "/machines",
    ...(x.m ? [`/machines/${x.m}`, `/machines/${x.m}/patches`, `/machines/${x.m}/patches?patch`] : []),
    "/changes",
    "/access",
    "/access/audit",
    ...(x.u ? [`/access/users/${x.u}`] : []),
    "/settings",
  ];
}

async function slow(page: Page, link: Link | null): Promise<CDPSession> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: CPU });
  await cdp.send("Network.enable");
  const bps = link ? (link.kbit * 1000) / 8 : -1;
  await cdp.send("Network.emulateNetworkConditions", {
    offline: false,
    latency: link ? link.latency : 0,
    downloadThroughput: bps,
    uploadThroughput: bps,
  });
  return cdp;
}

// Installed in the page with the read counter: waits for the screen to be
// usable and returns the time since t0 (performance.now() of the page), and
// when the shell showed.
const install = () => {
  const w = window as unknown as { __reads: number; __settle: (t0: number) => Promise<{ shell: number; usable: number }> };
  w.__reads = 0;
  const f = window.fetch.bind(window);
  window.fetch = async (...a: Parameters<typeof fetch>) => {
    w.__reads++;
    try {
      return await f(...a);
    } finally {
      w.__reads--;
    }
  };
  const frame = () => new Promise((r) => requestAnimationFrame(() => r(null)));
  // A text's editor still on its way (src/ui/lazyText.tsx) is not usable yet.
  const ready = () => document.querySelector("main h1") !== null && w.__reads === 0 && document.querySelector("[data-loading]") === null;
  w.__settle = async (t0) => {
    let shell = -1;
    for (;;) {
      await frame();
      if (shell < 0 && document.querySelector("header.top")) {
        shell = performance.now() - t0;
      }
      if (ready()) {
        await frame();
        if (ready()) {
          return { shell, usable: performance.now() - t0 };
        }
      }
    }
  };
};

type Settled = { shell: number; usable: number };
const settleIn = (page: Page, t0: number) =>
  page.evaluate((t) => (window as unknown as { __settle: (t: number) => Promise<Settled> }).__settle(t), t0);

async function directLink(page: Page, url: string) {
  await page.goto(url, { waitUntil: "commit" });
  // From the start of the navigation: the page's time origin.
  return settleIn(page, 0);
}

async function moveTo(page: Page, path: string) {
  const t0 = await page.evaluate((p) => {
    const t = performance.now();
    window.history.pushState({}, "", p);
    window.dispatchEvent(new PopStateEvent("popstate"));
    return t;
  }, path);
  return settleIn(page, t0);
}

const ms = (n: number) => `${Math.round(n)}`;
const med = (xs: number[]) => [...xs].sort((a, b) => a - b)[Math.floor(xs.length / 2)];

for (const [fleet, base] of [
  ["demo", DEMO],
  ["large", LARGE],
] as const) {
  for (const LINK of fleet === "demo" ? LINKS : LINKS.slice(0, 1)) {
    test(`direct links on ${LINK.kbit} kbit/s and a repeat visit, ${fleet} fleet`, async ({ browser }) => {
    const probe = await browser.newPage();
    const x = await ids(probe, base);
    await probe.close();
    const list = fleet === "demo" ? screens(x) : ["/", "/clusters", "/machines", `/clusters/${x.c}/machines`, "/changes"];
    const lines: string[] = [];
    const over: string[] = [];
    for (const path of list) {
      // A fresh context each time: an empty cache, as on a first visit.
      const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
      const page = await ctx.newPage();
      await page.addInitScript(install);
      await slow(page, LINK);
      const first = await directLink(page, base + path);
      const second = await directLink(page, base + path);
      lines.push(`${fleet} ${LINK.kbit}k/${LINK.latency}ms link ${path}: shell ${ms(first.shell)} ms, usable ${ms(first.usable)} ms; repeat usable ${ms(second.usable)} ms`);
      const limit = EDITS.test(path) ? LINK.editor : LINK.usable;
      if (first.usable > limit) {
        over.push(`${path} usable after ${ms(first.usable)} ms, limit ${limit}`);
      }
      if (second.usable > LINK.repeat) {
        over.push(`${path} repeat visit usable after ${ms(second.usable)} ms, limit ${LINK.repeat}`);
      }
      await ctx.close();
    }
    console.log(lines.join("\n"));
    expect(over, `over the budget on ${LINK.kbit} kbit/s`).toEqual([]);
  });
  }

  test(`moving between screens, ${fleet} fleet`, async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    const page = await ctx.newPage();
    await page.addInitScript(install);
    const x = await ids(page, base);
    const list = fleet === "demo" ? screens(x) : ["/clusters", "/machines", `/clusters/${x.c}/machines`, "/changes", "/"];
    await page.goto(base + "/");
    await expect(page.locator("main h1")).toBeVisible();
    await slow(page, null);
    const lines: string[] = [];
    const firsts: number[] = [];
    const seconds: number[] = [];
    for (const round of [1, 2]) {
      for (const path of list) {
        const t = await moveTo(page, path);
        (round === 1 ? firsts : seconds).push(t.usable);
        lines.push(`${fleet} move round ${round} ${path}: usable ${ms(t.usable)} ms`);
      }
    }
    const all = [...firsts, ...seconds];
    lines.push(`${fleet} move medians: first visit ${ms(med(firsts))} ms (max ${ms(Math.max(...firsts))}), again ${ms(med(seconds))} ms (max ${ms(Math.max(...seconds))})`);
    // A move over the limit is measured again, three times, from the
    // screen the round began on: it fails when the median of those is
    // over the limit too. A pause of the runner's own (another job, the
    // collector) lands on one move and does not come back three times; a
    // screen that is slow to reach is slow each time.
    const slowest: number[] = [];
    for (const [i, t] of all.entries()) {
      if (t <= MOVE.max) {
        slowest.push(t);
        continue;
      }
      const path = list[i % list.length];
      const again: number[] = [];
      for (let k = 0; k < 3; k++) {
        await moveTo(page, list[(i + list.length - 1) % list.length]);
        again.push((await moveTo(page, path)).usable);
      }
      lines.push(`${fleet} ${path} over the limit at ${ms(t)} ms; measured again: ${again.map(ms).join(", ")} ms`);
      slowest.push(med(again));
    }
    console.log(lines.join("\n"));
    await ctx.close();
    expect(med(all), `median of moving between screens, limit ${MOVE.median} ms`).toBeLessThanOrEqual(MOVE.median);
    expect(Math.max(...slowest), `slowest move between screens, limit ${MOVE.max} ms`).toBeLessThanOrEqual(MOVE.max);
  });
}
