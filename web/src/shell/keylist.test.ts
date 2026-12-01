// The keys dialog is where every key of the interface is written down: the
// tabs and the side bar show theirs only in a tooltip. Every key a control
// names in aria-keyshortcuts must be in it.

import { describe, expect, it } from "vitest";

import { asWritten, listedKeys } from "./keylist";

const sources = import.meta.glob(["../**/*.tsx", "!../**/*.test.tsx"], { query: "?raw", import: "default", eager: true }) as Record<string, string>;

describe("the keys dialog", () => {
  it("lists every key a control names", () => {
    const named = new Set<string>();
    for (const text of Object.values(sources)) {
      for (const m of text.matchAll(/aria-keyshortcuts="([^"]+)"/g)) {
        for (const k of m[1]?.split(" ") ?? []) {
          named.add(asWritten(k));
        }
      }
    }
    // The scan finds the controls: a scan that read nothing would pass.
    expect(named.size).toBeGreaterThan(5);
    const help = listedKeys();
    expect([...named].filter((k) => !help.has(k))).toEqual([]);
  });
});
