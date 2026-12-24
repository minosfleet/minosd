import { describe, expect, it } from "vitest";

import { headline } from "./apply";

describe("headline", () => {
  it("never says machine 0: a rollout listed whole and not begun is 0 of them", () => {
    expect(headline("running", 0, 12)).toBe("0 of 12 machines");
    expect(headline("failed", 0, 12)).toBe("Failed before the first machine");
    expect(headline("canceled", 0, 12)).toBe("Canceled before the first machine");
    expect(headline("running", 3, 12)).toBe("Machine 3 of 12");
    expect(headline("failed", 4, 12)).toBe("Failed on machine 4 of 12");
  });

  it("says stopped, not failed, where no machine failed: a new version of the configuration ended the run", () => {
    expect(headline("failed", 1, 2, false)).toBe("Stopped at machine 1 of 2");
  });
});
