import { describe, expect, it } from "vitest";

import { dropsAValue, lineDiff, MAX_CELLS } from "./linediff";

const show = (d: ReturnType<typeof lineDiff>) => d?.map((l) => l.op + l.text);

describe("lineDiff", () => {
  it("keeps the common lines and marks what was removed and added", () => {
    const before = "machine:\n  install:\n    image: a\n    disk: /dev/sda\n";
    const after = "machine:\n  install:\n    image: b\n    disk: /dev/sda\n  certSANs: [x]\n";
    expect(show(lineDiff(before, after))).toEqual([" machine:", "   install:", "-    image: a", "+    image: b", "     disk: /dev/sda", "+  certSANs: [x]"]);
  });

  it("gives every line as added from nothing, and as removed to nothing", () => {
    expect(show(lineDiff("", "a\nb\n"))).toEqual(["+a", "+b"]);
    expect(show(lineDiff("a\nb", ""))).toEqual(["-a", "-b"]);
  });

  it("gives no change for the same text", () => {
    expect(show(lineDiff("a\nb\n", "a\nb\n"))).toEqual([" a", " b"]);
  });

  it("finds the longest common lines, not only the ends", () => {
    expect(show(lineDiff("a\nx\nb\ny\nc", "a\nb\nz\nc"))).toEqual([" a", "-x", " b", "-y", "+z", " c"]);
  });

  it("refuses a pair too large to compare in the browser", () => {
    const side = Math.ceil(Math.sqrt(MAX_CELLS)) + 1;
    const a = Array.from({ length: side }, (_, i) => `a${i}`).join("\n");
    const b = Array.from({ length: side }, (_, i) => `b${i}`).join("\n");
    expect(lineDiff(a, b)).toBeNull();
  });
});

describe("dropsAValue", () => {
  const d = (a: string, b: string) => dropsAValue(lineDiff(a, b));
  it("is a value taken out, not a value changed, a comment or a section", () => {
    const v1 = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n  zone: a\n";
    expect(d(v1, "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  zone: a\n")).toBe(true);
    expect(d(v1, "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: db\n  zone: a\n")).toBe(false);
    expect(d(v1, v1 + "  # a note\n")).toBe(false);
    expect(d("machine:\n  # tier: web\n", "machine: {}\n")).toBe(false);
    expect(d("a: 1\n", "a: 1\n")).toBe(false);
  });
});
