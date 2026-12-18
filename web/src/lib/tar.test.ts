import { describe, expect, it } from "vitest";

import { splitPath, tar } from "./tar";

const dec = new TextDecoder();

// Reads the archive back as tar does: each header's name and prefix, size
// and checksum, then the body.
function read(a: Uint8Array): { path: string; text: string }[] {
  const out: { path: string; text: string }[] = [];
  for (let at = 0; at + 512 <= a.length; ) {
    const h = a.subarray(at, at + 512);
    if (h.every((b) => b === 0)) {
      break;
    }
    const str = (from: number, len: number) => dec.decode(h.subarray(from, from + len)).replace(/\0.*$/s, "");
    const size = parseInt(str(124, 12), 8);
    const sum = parseInt(str(148, 8).trim(), 8);
    let want = 0;
    h.forEach((b, i) => (want += i >= 148 && i < 156 ? 32 : b));
    expect(sum).toBe(want);
    expect(str(257, 6)).toBe("ustar");
    const prefix = str(345, 155);
    out.push({ path: (prefix ? prefix + "/" : "") + str(0, 100), text: dec.decode(a.subarray(at + 512, at + 512 + size)) });
    at += 512 + Math.ceil(size / 512) * 512;
  }
  return out;
}

describe("tar", () => {
  it("gives back every file, its path and text, in order", () => {
    const files = [
      { path: "cluster.yaml", text: "kind: Cluster\n" },
      { path: "patches/machines/w-1.yaml", text: "x".repeat(700) },
      { path: "a/" + "b".repeat(120) + "/c.yaml", text: "ü\n" },
    ];
    const a = tar(files, 1_766_000_000);
    expect(a.length % 512).toBe(0);
    expect(read(a)).toEqual(files);
  });

  it("splits a long path at a slash, and refuses one that fits no header", () => {
    expect(splitPath("p/" + "n".repeat(98))).toEqual({ name: "p/" + "n".repeat(98), prefix: "" });
    expect(splitPath("p/" + "n".repeat(99))).toEqual({ name: "n".repeat(99), prefix: "p" });
    expect(splitPath("d".repeat(150) + "/f.yaml")).toEqual({ name: "f.yaml", prefix: "d".repeat(150) });
    expect(splitPath("x".repeat(101))).toBeUndefined();
    expect(() => tar([{ path: "x".repeat(101), text: "" }], 0)).toThrow(/too long/);
  });
});
