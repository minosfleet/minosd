// What the smoke tests share: a watch on everything a page asks for and
// everything that goes wrong on it, and the rows of the screen's list.

import type { Page } from "@playwright/test";

/**
 * Everything a page asks for and everything that goes wrong on it. A test
 * that provokes a refusal names its status in allow: that answer, and the
 * browser's console line about it, are then not a problem.
 */
export function watch(page: Page, base: string, opts: { allow?: number[] } = {}) {
  const allowed = opts.allow ?? [];
  const origin = new URL(base).origin;
  const problems: string[] = [];
  const requests: string[] = [];
  page.on("console", (m) => {
    if (allowed.some((s) => m.text().includes(`status of ${s} `))) {
      return;
    }
    if (m.type() === "error" || m.type() === "warning") {
      problems.push(`console ${m.type()}: ${m.text()}`);
    }
  });
  page.on("pageerror", (e) => problems.push(`page error: ${e.message}`));
  page.on("request", (r) => {
    requests.push(r.url());
    if (!r.url().startsWith("data:") && new URL(r.url()).origin !== origin) {
      problems.push(`request to another origin: ${r.url()}`);
    }
    if (r.resourceType() === "font") {
      problems.push(`font request: ${r.url()}`);
    }
  });
  page.on("requestfailed", (r) => {
    // Leaving a page cancels its event stream and any read in flight.
    if (r.failure()?.errorText !== "net::ERR_ABORTED") {
      problems.push(`request failed: ${r.url()} ${r.failure()?.errorText}`);
    }
  });
  page.on("response", (r) => {
    if (r.status() >= 400 && !allowed.includes(r.status())) {
      problems.push(`HTTP ${r.status()}: ${r.url()}`);
    }
  });
  return { problems, requests };
}

/** The data rows of the list in the main area. */
export const rows = (page: Page) => page.locator("main table.t tbody tr[data-index]");
