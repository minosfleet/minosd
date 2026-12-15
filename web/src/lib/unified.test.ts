import { describe, expect, it } from "vitest";

import { unifiedRows } from "./unified";

describe("a unified diff as rows", () => {
  it("numbers removed lines in the machine's text and the others in the result, hunk by hunk", () => {
    const d = "--- a\n+++ b\n@@ -2,3 +2,3 @@\n a: 1\n-b: 2\n+b: 3\n c: 4\n@@ -10 +10,2 @@\n x\n+y\n";
    expect(unifiedRows(d).map((r) => `${r.op}${r.no}:${r.text}`)).toEqual([
      "@2:@@ -2,3 +2,3 @@",
      " 2:a: 1",
      "-3:b: 2",
      "+3:b: 3",
      " 4:c: 4",
      "@10:@@ -10 +10,2 @@",
      " 10:x",
      "+11:y",
    ]);
  });

  it("leaves out the header and anything before the first hunk, and an empty diff is no rows", () => {
    expect(unifiedRows("")).toEqual([]);
    expect(unifiedRows("--- a\n+++ b\n")).toEqual([]);
  });
});
