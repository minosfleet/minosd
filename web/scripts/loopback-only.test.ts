import { fileURLToPath } from "node:url";

import { resolveConfig, type InlineConfig } from "vite";
import { describe, expect, it } from "vitest";

import { refusal } from "./loopback-only.ts";

// The real vite.config.ts, resolved the way the vite command resolves it:
// what the command line adds (--host, --host 0.0.0.0) arrives as the inline
// configuration and wins over the file.
const root = fileURLToPath(new URL("..", import.meta.url));
const serve = (inline: InlineConfig) => resolveConfig({ root, logLevel: "silent", ...inline }, "serve");
const preview = (inline: InlineConfig) =>
  resolveConfig({ root, logLevel: "silent", ...inline }, "serve", "production", "production", true);

describe("vite.config.ts", () => {
  it("serves on 127.0.0.1 and proxies the API to the development server under its own Host", async () => {
    for (const config of [await serve({}), await preview({})]) {
      for (const options of [config.server, config.preview]) {
        expect(options.host).toBe("127.0.0.1");
        // Vite adds the address it serves on, and nothing else.
        expect(new Set(options.allowedHosts as string[])).toEqual(new Set(["127.0.0.1"]));
        expect(options.proxy).toEqual({ "/api": { target: "http://127.0.0.1:8787", changeOrigin: true } });
      }
    }
  });

  it("refuses to serve on anything but the loopback interface", async () => {
    for (const host of [true, "0.0.0.0", "::", "192.0.2.1", "localhost", "example.com"]) {
      await expect(serve({ server: { host } }), `vite --host ${host}`).rejects.toThrow(/refusing to start: server\.host/);
      await expect(preview({ preview: { host } }), `vite preview --host ${host}`).rejects.toThrow(/refusing to start: preview\.host/);
    }
  });

  it("refuses to answer other names, or to drop the Host check", async () => {
    await expect(serve({ server: { allowedHosts: true } })).rejects.toThrow(/allowedHosts/);
    await expect(serve({ server: { allowedHosts: [".example.com"] } })).rejects.toThrow(/allowedHosts/);
    await expect(preview({ preview: { allowedHosts: true } })).rejects.toThrow(/allowedHosts/);
    await expect(serve({ server: { https: {} } })).rejects.toThrow(/https/);
  });
});

describe("refusal", () => {
  it("accepts the loopback addresses only", () => {
    for (const host of ["127.0.0.1", "::1", "[::1]"]) {
      expect(refusal("server", { host, allowedHosts: [] })).toBe("");
    }
    for (const host of [undefined, true, false, "", "0.0.0.0", "localhost", "127.0.0.1.example.com"]) {
      expect(refusal("server", { host, allowedHosts: [] })).toMatch(/server\.host/);
    }
    expect(refusal("server", { host: "127.0.0.1", allowedHosts: ["127.0.0.1", "::1"] })).toBe("");
    for (const allowedHosts of [undefined, true as const, ["127.0.0.1", "example.com"], [".localhost.example"]]) {
      expect(refusal("server", { host: "127.0.0.1", allowedHosts })).toMatch(/allowedHosts/);
    }
    expect(refusal("server", { host: "127.0.0.1", allowedHosts: [], https: {} })).toMatch(/https/);
  });
});
