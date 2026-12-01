import { defineConfig, devices } from "@playwright/test";

import { HUB } from "./e2e/servers";

// The smoke test of the interface as the minosd binary serves it
// (e2e/hub.spec.ts). "make web-smoke-hub" builds the binary with the
// interface embedded and passes it in MINOSD_HUB, with a fresh store in
// MINOSD_HUB_STORE. The hub must have sign-in to start; it is given an
// identity provider that does not exist, which it does not contact until
// someone signs in. It must have a link CA too, and creates one beside the
// store. The listeners are on the loopback address only.
const hub = process.env.MINOSD_HUB;
const store = process.env.MINOSD_HUB_STORE;
if (!hub || !store) {
  throw new Error("MINOSD_HUB and MINOSD_HUB_STORE must be set: run make web-smoke-hub");
}

export default defineConfig({
  testDir: "e2e",
  testMatch: "hub.spec.ts",
  outputDir: "../tmp/_web/test-results-hub",
  reporter: [["list"]],
  workers: 1,
  forbidOnly: true,
  retries: 0,
  timeout: 30_000,
  use: {
    ...devices["Desktop Chrome"],
    viewport: { width: 1440, height: 900 },
    trace: "off",
    screenshot: "off",
    video: "off",
  },
  webServer: [
    {
      command:
        `${hub} --listen 127.0.0.1:8794 --ops-listen 127.0.0.1:8795 --store-path ${store} ` +
        "--public-url https://hub.example.test --oidc-issuer https://idp.example.test --oidc-client-id minosd " +
        `--link-listen 127.0.0.1:8796 --link-public-address 127.0.0.1:8796 ` +
        `--link-ca-cert-file ${store}.link-ca.crt --link-ca-key-file ${store}.link-ca.key ` +
        "--drain-delay 0s --shutdown-grace 2s",
      url: HUB + "/",
      reuseExistingServer: false,
      timeout: 60_000,
    },
  ],
});
