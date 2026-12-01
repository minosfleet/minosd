import { defineConfig } from "@playwright/test";

import base from "./playwright.config";

// The timing half of the budget (e2e/timing.spec.ts), alone and on one
// worker: next to other browser tests the times would measure the load. A
// time over its limit is tried once more, since the machine may be busy
// with other checks; a second time over fails.
export default defineConfig({
  ...base,
  testIgnore: undefined,
  testMatch: "timing.spec.ts",
  outputDir: "../tmp/_web/test-results-timing",
  fullyParallel: false,
  workers: 1,
  retries: 1,
});
