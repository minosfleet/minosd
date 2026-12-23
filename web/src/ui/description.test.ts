import { describe, expect, it } from "vitest";

import { running } from "../lib/described";

describe("running", () => {
  it("says the versions the machines run, most first", () => {
    expect(running(["v1.14.5", "v1.14.7", "v1.14.7", undefined, "v1.14.7"])).toBe("v1.14.7 on 3, v1.14.5 on 1");
  });
  it("says when nothing was reported", () => {
    expect(running([undefined])).toBe("not reported");
  });
});
