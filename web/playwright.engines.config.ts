import { defineConfig, devices } from "@playwright/test";

import { DEMO, WRITE } from "./e2e/servers";

// The YAML editor under the hub's policy (e2e/engines.spec.ts), the marks
// in the apply's circles (e2e/marks.spec.ts) and where the controls of
// every screen stand (e2e/layout.spec.ts), in the engines of Firefox and
// Safari. "make web-engines" runs it in Playwright's
// own image, which carries both engines, against the development server,
// which serves the build through the hub's handler of the interface.
const devserver = process.env.MINOSD_DEVSERVER ?? "go run -tags devserver ./devserver";

export default defineConfig({
  testDir: "e2e",
  testMatch: ["engines.spec.ts", "marks.spec.ts", "layout.spec.ts"],
  outputDir: "../tmp/_web/test-results-engines",
  reporter: [["list"]],
  workers: 1,
  forbidOnly: true,
  // Once more for a test that failed: a slow runner makes one time out now and
  // then, and the whole job was run again for it. The list names it "flaky".
  retries: 1,
  timeout: 30_000,
  use: { viewport: { width: 1440, height: 900 }, trace: "off", screenshot: "off", video: "off" },
  projects: [
    { name: "firefox", use: { ...devices["Desktop Firefox"], viewport: { width: 1440, height: 900 } } },
    { name: "webkit", use: { ...devices["Desktop Safari"], viewport: { width: 1440, height: 900 } } },
  ],
  webServer: [
    { command: `${devserver} -listen 127.0.0.1:8791 -static dist -fleet demo`, url: DEMO, reuseExistingServer: false, timeout: 120_000 },
    { command: `${devserver} -listen 127.0.0.1:8793 -static dist -fleet demo`, url: WRITE, reuseExistingServer: false, timeout: 120_000 },
  ],
});
