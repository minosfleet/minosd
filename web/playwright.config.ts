import { defineConfig, devices } from "@playwright/test";

import { DEMO, LARGE, WRITE } from "./e2e/servers";

// The smoke test runs the production build (dist/) in a headless browser,
// served by the development server next to the in-memory API: one server
// with the demo fleet, one with 1,000 clusters and 1,000 machines for the
// long lists, and one more with the demo fleet for the tests that add,
// issue or remove something. "make
// web-smoke" builds the server first and passes it in MINOSD_DEVSERVER.
const devserver = process.env.MINOSD_DEVSERVER ?? "go run -tags devserver ./devserver";

export default defineConfig({
  testDir: "e2e",
  // hub.spec.ts runs against the minosd binary (playwright.hub.config.ts),
  // timing.spec.ts alone (playwright.timing.config.ts), engines.spec.ts in
  // Firefox's and Safari's engines (playwright.engines.config.ts).
  testIgnore: ["hub.spec.ts", "timing.spec.ts", "engines.spec.ts"],
  outputDir: "../tmp/_web/test-results",
  reporter: [["list"]],
  fullyParallel: true,
  workers: 2,
  forbidOnly: true,
  // Once more for a test that failed: a slow runner makes one time out now and
  // then, and the whole job was run again for it. The list names it "flaky".
  retries: 1,
  timeout: 30_000,
  use: {
    ...devices["Desktop Chrome"],
    viewport: { width: 1440, height: 900 },
    trace: "off",
    screenshot: "off",
    video: "off",
  },
  webServer: [
    { command: `${devserver} -listen 127.0.0.1:8791 -static dist -fleet demo`, url: DEMO, reuseExistingServer: false, timeout: 120_000 },
    { command: `${devserver} -listen 127.0.0.1:8792 -static dist -fleet large`, url: LARGE, reuseExistingServer: false, timeout: 120_000 },
    { command: `${devserver} -listen 127.0.0.1:8793 -static dist -fleet demo`, url: WRITE, reuseExistingServer: false, timeout: 120_000 },
  ],
});
