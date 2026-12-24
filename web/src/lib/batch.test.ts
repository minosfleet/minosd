import { describe, expect, it } from "vitest";

import { batchSize, metadataOnly, rolloutEstimate } from "./apply";

describe("the batches of a rollout", () => {
  it("sizes a batch by count or by a percentage rounded up, never 0 and at most 50", () => {
    expect(batchSize("1", 10)).toBe(1);
    expect(batchSize("5", 2)).toBe(5);
    expect(batchSize("10%", 3)).toBe(1);
    expect(batchSize("10%", 25)).toBe(3);
    expect(batchSize("10%", 0)).toBe(1);
    expect(batchSize("50%", 200)).toBe(50);
    expect(batchSize("x", 10)).toBe(1);
  });

  it("estimates control planes alone, the first worker alone, then batches", () => {
    // 3 control planes, 1 first worker, 196 more in batches of 20: 3 + 1 + 10 steps of 15 s.
    expect(rolloutEstimate(3, 197, "10%", true)).toContain("up to 4 min or more");
    expect(rolloutEstimate(3, 197, "1", false)).toContain("up to 6.7 h or more");
    expect(rolloutEstimate(1, 2, "1", true)).toContain("up to 50 s or more");
  });

  it("takes node labels and annotations for metadata, and nothing else", () => {
    expect(metadataOnly([{ document: "v1alpha1", path: 'machine.nodeLabels."a/b"' }, { document: "KubeNodeConfig", path: "annotations.x" }])).toBe(true);
    expect(metadataOnly([{ document: "v1alpha1", path: "machine.nodeTaints.t" }])).toBe(false);
    expect(metadataOnly([{ document: "v1alpha1", path: "machine.nodeLabelsX" }])).toBe(false);
    expect(metadataOnly([{ document: "v1alpha1", path: "machine.nodeLabels.a" }, { document: "v1alpha1", path: "machine.sysctls.x" }])).toBe(false);
    expect(metadataOnly([])).toBe(false);
  });
});
