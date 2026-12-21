// The processor slowdown of the timing gate (e2e/timing.spec.ts), calibrated
// on every run: the gate's limits were set on a reference machine slowed
// four times, and a slower or faster runner slowed four times measures its
// own speed as much as the console's. So the run measures the browser's
// speed with Lighthouse's benchmark and bisects the Chrome DevTools Protocol
// rate until the slowed benchmark scores the reference's score divided by
// four, as Chrome DevTools' own calibration bisects towards a device's
// score (front_end/panels/mobile_throttling/CalibrationController.ts).

/**
 * The reference: the unslowed score of the machine the limits were set on
 * (button, the project's runner), in the browser the tests run (Playwright
 * 1.65's Chromium), measured 2026-12-21 with MINOSD_TIMING_RATE=4: 5455.5,
 * and 1361.5 at rate 4. Measured again when the browser changes.
 */
export const REFERENCE_SCORE = 5455;
/** The reference machine is slowed this many times. */
export const SLOWDOWN = 4;

/**
 * Lighthouse's benchmarkIndex (core/lib/page-functions.js,
 * computeBenchmarkIndex, Apache-2.0, GoogleChrome/lighthouse v13.7.0): about
 * one second, half building strings (the garbage collector's share), half
 * copying an array. Run in the page with page.evaluate: it must close over
 * nothing.
 */
export function benchmarkIndex(): number {
  function benchmarkIndexGC() {
    const start = performance.now();
    let iterations = 0;
    while (performance.now() - start < 500) {
      let s = "";
      for (let j = 0; j < 10000; j++) s += "a";
      // Read, so that the loop is neither dead code nor an unused value.
      if (s.length !== 10000) throw new Error("benchmark");
      iterations++;
    }
    const durationInSeconds = (performance.now() - start) / 1000;
    return Math.round(iterations / 10 / durationInSeconds);
  }
  function benchmarkIndexNoGC() {
    const arrA: number[] = [];
    const arrB: number[] = [];
    for (let i = 0; i < 100000; i++) arrA[i] = arrB[i] = i;
    const start = performance.now();
    let iterations = 0;
    // The clock is read on every tenth pass only: reading it each time
    // falls on a performance cliff of some Intel processors (v8:10954).
    while (iterations % 10 !== 0 || performance.now() - start < 500) {
      const src = iterations % 2 === 0 ? arrA : arrB;
      const tgt = iterations % 2 === 0 ? arrB : arrA;
      for (let j = 0; j < src.length; j++) tgt[j] = src[j];
      iterations++;
    }
    const durationInSeconds = (performance.now() - start) / 1000;
    return Math.round(iterations / 10 / durationInSeconds);
  }
  return (benchmarkIndexGC() + benchmarkIndexNoGC()) / 2;
}

export interface Calibration {
  /** The CDP rate chosen. */
  rate: number;
  /** The browser's score at rate 1. */
  host: number;
  /** The score at the rate chosen, and the score aimed at. */
  score: number;
  target: number;
}

/** A runner the slowdown cannot bring to the target: slower than it at rate 1. */
export class TooSlow extends Error {}

const hundredths = (n: number) => Math.round(n * 100) / 100;

/**
 * Bisects the rate until measure(rate) is within tolerance of target. measure
 * gives the benchmark's score at a rate; the score falls as the rate rises.
 * The first try is the rate the host's own score says (host / target); until
 * a try scores below the target the rate grows by half, then the bounds close
 * in; at most iterations tries, and the closest try is kept.
 */
export async function calibrate(
  measure: (rate: number) => Promise<number>,
  target: number,
  { tolerance = 0.03, iterations = 10 } = {},
): Promise<Calibration> {
  if (!(target > 0)) {
    throw new Error(`calibration: a target score of ${target} (REFERENCE_SCORE not set? measure the reference with MINOSD_TIMING_RATE=4)`);
  }
  const host = await measure(1);
  if (host < target * (1 - tolerance)) {
    throw new TooSlow(`the browser scores ${host} unslowed, below the target ${target}: this runner is slower than the reference slowed ${SLOWDOWN} times`);
  }
  let lo = 1;
  let hi = Infinity;
  let rate = Math.max(1, hundredths(host / target));
  let best: Calibration = { rate: 1, host, score: host, target };
  for (let i = 0; i < iterations; i++) {
    const score = await measure(rate);
    if (Math.abs(score - target) < Math.abs(best.score - target)) {
      best = { rate, host, score, target };
    }
    if (Math.abs(score - target) <= target * tolerance) {
      break;
    }
    // Below the target: slowed too much.
    if (score < target) {
      hi = rate;
    } else {
      lo = rate;
    }
    rate = hundredths(hi === Infinity ? rate * 1.5 : (lo + hi) / 2);
  }
  return best;
}
