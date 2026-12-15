import { describe, expect, it } from "vitest";

import type { ApplyRefusal } from "../api/gen/minosd.schemas";
import { needed, notAppliedWhy } from "./applyWarnings";

describe("notAppliedWhy", () => {
  it("words a rule it does not know neutrally, never as the cluster's keys", () => {
    const why = notAppliedWhy({ document: "v1alpha1", notApplied: true, notAppliedFor: "aNewerRule" as ApplyRefusal, warnings: [] });
    expect(why).toBe("The manage mode does not apply it.");
  });

  it("keeps the keys reason for a hub that names no rule", () => {
    expect(notAppliedWhy({ document: "v1alpha1", notApplied: true, warnings: [] })).toContain("change only with talosctl");
  });
});

describe("needed", () => {
  it("counts the machines not compared on the lines a request chooses", () => {
    const read = [
      { line: "1.13", managed: true, warnings: [], paths: [], notCompared: 2 },
      { line: "1.14", managed: true, warnings: [], paths: [], notCompared: 1 },
      { line: "1.12", managed: false, warnings: [], paths: [] },
    ];
    expect(needed(read, null).notCompared).toBe(3);
    expect(needed(read, ["1.14"]).notCompared).toBe(1);
    expect(needed(read, ["1.12"]).notCompared).toBe(0);
  });
});
