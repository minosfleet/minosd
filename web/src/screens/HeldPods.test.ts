// What a held drain's hint says, from the budget's counts the agent sent:
// a budget that never lets the pod go, one short of healthy, two budgets
// over one pod, and counts the agent could not send.

import { describe, expect, it } from "vitest";

import type { DrainHold } from "../api/gen/minosd.schemas";
import { holdHints, timeLeft } from "./HeldPods";

const h = (over: Partial<DrainHold>): DrainHold => ({ namespace: "db", pod: "pg-1", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01", budgets: ["pg"], always: false, ...over });

describe("holdHints", () => {
  it("always: no replica count changes it, at the wait and at the pause", () => {
    const x = h({ always: true, disruptionsAllowed: 0, currentHealthy: 3, desiredHealthy: 3, expectedPods: 3 });
    expect(holdHints([x], false)).toEqual(["pg allows no disruption while its 3 pods run (3 kept healthy of 3): no replica count changes that. Change the budget, or pick pg-1 at the pause."]);
    // The agent takes picks during the wait: the boxes are below.
    expect(holdHints([x], false, true)[0]).toContain("Change the budget, or pick pg-1 below.");
    expect(holdHints([x], true)).toEqual(["pg allows no disruption while its 3 pods run (3 kept healthy of 3): no replica count changes that. Change the budget and Continue, or pick pg-1 below."]);
  });

  it("made by an operator: move the pod its operator's way, not by changing the budget the operator keeps", () => {
    const x = h({ pod: "pg-2", budgets: ["pg-primary"], always: true, disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 1, expectedPods: 1, controllerKind: "Cluster", controllerName: "pg" });
    expect(holdHints([x], false)).toEqual([
      "pg-primary allows no disruption while its one pod runs (1 kept healthy of 1): no replica count changes that. Cluster pg made pg-2: move it the operator's way, as a switchover, and the drain goes on; or pick pg-2 at the pause.",
    ]);
    expect(holdHints([x], true)).toEqual([
      "pg-primary allows no disruption while its one pod runs (1 kept healthy of 1): no replica count changes that. Cluster pg made pg-2: move it the operator's way, as a switchover, then Continue; or pick pg-2 below.",
    ]);
    expect(holdHints([{ ...x, controllerKind: "StatefulSet" }], false)[0]).toContain("Change the budget, or pick pg-2 at the pause.");
  });

  it("short of healthy: it lets go once one more is healthy", () => {
    expect(holdHints([h({ disruptionsAllowed: 0, currentHealthy: 1, desiredHealthy: 2, expectedPods: 3 })], false)).toEqual([
      "pg keeps 2 healthy and has 1: it lets a pod go once 3 are healthy. If pods of it wait elsewhere, the drain goes on by itself.",
    ]);
  });

  it("two budgets over one pod: the Eviction API refuses it whatever they allow", () => {
    expect(holdHints([h({ budgets: ["pg", "pg-primary"] })], true)).toEqual(["Two budgets select db/pg-1 (pg, pg-primary): Kubernetes refuses its eviction while more than one does. Change them, or pick pg-1 below."]);
  });

  it("one line per budget, and no counts said when none came", () => {
    const a = h({ always: true });
    const b = h({ pod: "pg-2", podUid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b02", always: true });
    expect(holdHints([a, b], false)).toEqual(["pg allows no disruption: no replica count changes that. Change the budget, or pick pg-1 at the pause."]);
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
