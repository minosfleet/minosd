// What a held drain's hint says, from the budget's counts the agent sent:
// a budget that never lets the pod go, one short of healthy, two budgets
// over one pod, and counts the agent could not send.

import { describe, expect, it } from "vitest";

import type { DrainHold } from "../api/gen/minosd.schemas";
import { holdHints, timeLeft } from "./HeldPods";

const h = (over: Partial<DrainHold>): DrainHold => ({ namespace: "db", pod: "pg-1", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["pg"], always: false, ...over });

describe("holdHints", () => {
  it("always: change the budget or delete the pod, at the pause or, when the boxes are below, now", () => {
    const x = h({ always: true, disruptionsAllowed: 0, currentHealthy: 3, desiredHealthy: 3, expectedPods: 3 });
    expect(holdHints([x], false)).toEqual(["pg never allows evictions. Change it, or delete the pod once the upgrade pauses."]);
    // The agent takes picks during the wait: the boxes are below.
    expect(holdHints([x], false, true)).toEqual(["pg never allows evictions. Change it, or delete the pod."]);
    expect(holdHints([x], true)).toEqual(["pg never allows evictions. Change it, or delete the pod."]);
  });

  it("made by an operator: move the pod its operator's way, not by changing the budget the operator keeps", () => {
    const x = h({ pod: "pg-2", budgets: ["pg-primary"], always: true, disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, controllerKind: "Cluster", controllerName: "pg" });
    expect(holdHints([x], false)).toEqual(["pg-primary never allows evictions. Move the pod through its operator (Cluster pg), for example a switchover, or delete the pod once the upgrade pauses."]);
    expect(holdHints([x], true)).toEqual(["pg-primary never allows evictions. Move the pod through its operator (Cluster pg), for example a switchover, or delete the pod."]);
    expect(holdHints([{ ...x, controllerKind: "StatefulSet" }], false)[0]).toContain("Change it, or delete the pod once the upgrade pauses.");
  });

  it("short of healthy: it lets go once one more is healthy", () => {
    expect(holdHints([h({ disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 2, expectedPods: 3 })], false)).toEqual(["pg allows an eviction once 3 pods are healthy."]);
  });

  it("two budgets over one pod: the Eviction API refuses it whatever they allow", () => {
    expect(holdHints([h({ budgets: ["pg", "pg-primary"] })], true)).toEqual(["2 PDBs match db/pg-1, so it can't be evicted. Change them, or delete the pod."]);
  });

  it("one line per budget", () => {
    const a = h({ always: true });
    const b = h({ pod: "pg-2", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b02", always: true });
    expect(holdHints([a, b], false)).toHaveLength(1);
  });
});

describe("timeLeft", () => {
  it("in seconds, minutes and hours, never below zero", () => {
    expect(timeLeft(-5)).toBe("0 s");
    expect(timeLeft(45_000)).toBe("45 s");
    expect(timeLeft(432_000)).toBe("7 min 12 s");
    expect(timeLeft(3_780_000)).toBe("1 h 3 min");
  });
});
