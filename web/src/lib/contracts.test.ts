import { describe, expect, it } from "vitest";

import { contractsOf } from "./contracts";

describe("contractsOf", () => {
  it("is the newest line of the machines and the two before it; none when no version is known", () => {
    expect(contractsOf(["v1.13.12", "v1.14.7", "v1.9.1"])).toEqual(["1.14", "1.13", "1.12"]);
    expect(contractsOf(["v2.1.0"])).toEqual(["2.1", "2.0"]);
    expect(contractsOf([])).toEqual([]);
    expect(contractsOf(undefined)).toEqual([]);
    expect(contractsOf(["unknown"])).toEqual([]);
  });
});
