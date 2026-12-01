// The development servers of the smoke test (see playwright.config.ts): the
// demo fleet, 1,000 clusters and 1,000 machines, and a demo fleet of its own
// for the tests that change something, so that no other test sees it.
export const DEMO = "http://127.0.0.1:8791";
export const LARGE = "http://127.0.0.1:8792";
export const WRITE = "http://127.0.0.1:8793";

// The minosd binary itself, with the interface built in (playwright.hub.config.ts).
export const HUB = "http://127.0.0.1:8794";
