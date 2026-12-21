import { describe, expect, it } from "vitest";

import { calibrate, TooSlow } from "./cpu-calibrate";

// A machine whose score is its speed divided by the rate, as a slowdown
// that pauses the main thread gives, with a little noise.
const machine = (speed: number, noise = 0) => {
  let n = 0;
  return async (rate: number) => {
    n++;
    return (speed / rate) * (1 + (n % 2 ? noise : -noise));
  };
};

describe("calibrate", () => {
  it("brings a faster and a slower runner to the reference slowed four times", async () => {
    const target = 1800 / 4;
    for (const speed of [1800, 1500, 2400, 1000]) {
      const c = await calibrate(machine(speed, 0.01), target);
      expect(Math.abs(c.score - target)).toBeLessThanOrEqual(target * 0.03);
      expect(c.rate).toBeCloseTo(speed / target, 0);
      expect(c.host).toBeGreaterThan(0);
    }
  });

  it("gives the reference itself its four times", async () => {
    const c = await calibrate(machine(1800), 450);
    expect(c.rate).toBe(4);
  });

  it("finds the rate when the first try is off", async () => {
    // A score that falls slower than the rate rises: the closed form misses.
    const bent = async (rate: number) => 2000 / Math.sqrt(rate * 2);
    const c = await calibrate(bent, 500);
    expect(Math.abs(c.score - 500)).toBeLessThanOrEqual(15);
  });

  it("refuses a runner slower than the target unslowed", async () => {
    await expect(calibrate(machine(300), 450)).rejects.toBeInstanceOf(TooSlow);
  });

  it("refuses a target of nothing", async () => {
    await expect(calibrate(machine(1800), 0)).rejects.toThrow(/target/);
  });
});
