import { describe, expect, it } from "vitest";

import type { ApplyRefusal } from "../api/gen/minosd.schemas";
import { notAppliedWhy } from "./applyWarnings";

describe("notAppliedWhy", () => {
  it("words a rule it does not know neutrally, never as the cluster's keys", () => {
    const why = notAppliedWhy({ document: "v1alpha1", notApplied: true, notAppliedFor: "aNewerRule" as ApplyRefusal, warnings: [] });
    expect(why).toBe("The manage mode does not apply it.");
  });

  it("keeps the keys reason for a hub that names no rule", () => {
    expect(notAppliedWhy({ document: "v1alpha1", notApplied: true, warnings: [] })).toContain("change only with talosctl");
  });
});
