import { defineConfig, devices } from "@playwright/test";

import { WRITE } from "./e2e/servers";

// The YAML editor under the hub's policy (e2e/engines.spec.ts) and the
// marks in the apply's circles (e2e/marks.spec.ts), in the engines of
// Firefox and Safari. "make web-engines" runs it in Playwright's
// own image, which carries both engines, against the development server,
// which serves the build through the hub's handler of the interface.
const devserver = process.env.MINOSD_DEVSERVER ?? "go run -tags devserver ./devserver";

export default defineConfig({
  testDir: "e2e",
  testMatch: ["engines.spec.ts", "marks.spec.ts"],
  outputDir: "../tmp/_web/test-results-engines",
  reporter: [["list"]],
  workers: 1,
  forbidOnly: true,
  retries: 0,
  timeout: 30_000,
  use: { viewport: { width: 1440, height: 900 }, trace: "off", screenshot: "off", video: "off" },
  projects: [
    { name: "firefox", use: { ...devices["Desktop Firefox"], viewport: { width: 1440, height: 900 } } },
    { name: "webkit", use: { ...devices["Desktop Safari"], viewport: { width: 1440, height: 900 } } },
  ],
  webServer: [{ command: `${devserver} -listen 127.0.0.1:8793 -static dist -fleet demo`, url: WRITE, reuseExistingServer: false, timeout: 120_000 }],
});
