import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

// Two sets of tests: the interface, in a simulated browser, and the tools of
// this directory (scripts/), in Node.
export default defineConfig({
  plugins: [react()],
  // The tests read the API document (src/test/contract.ts), outside this
  // directory. Vite allows it only while it reads the import itself: when
  // the module came from Vitest's cache on disk and the document had
  // changed since, every test of the interface was refused it.
  server: { fs: { allow: [".", "../api"] } },
  test: {
    restoreMocks: true,
    projects: [
      {
        extends: true,
        test: {
          name: "interface",
          environment: "jsdom",
          include: ["src/**/*.test.{ts,tsx}"],
          setupFiles: ["src/test/setup.ts"],
        },
      },
      {
        extends: true,
        test: {
          name: "tools",
          environment: "node",
          include: ["scripts/**/*.test.ts"],
        },
      },
    ],
  },
});
