// What the console says of an upgrade at each report of real runs of the
// agent's engine (src/test/upgrade-runs.gen.json, written from it by make
// web-upgrade-runs-gen). The order the agent works in is taken from there and
// never written down here.
import { describe, expect, it } from "vitest";

import type { MachineUpgradeProgress } from "../api/gen/minosd.schemas";
import runs from "../test/upgrade-runs.gen.json";
import { kubeRound, liveMachines, machineChips } from "./upgrade";

describe.each(runs)("$name", (run) => {
  const reports = run.reports as MachineUpgradeProgress[][];
  const asked = (machines: MachineUpgradeProgress[]) => ({ kind: run.kind, drain: run.drain, state: "running", machines }) as never;

  // The agent works on one machine at a time, or on as many workers as go at
  // once, and a report says what changed: at work are, at most, the machines
  // whose states changed last.
  it("no machine is shown at work but those the agent reported on last", () => {
    let latest: string[] = [];
    let shown = 0;
    reports.forEach((ms, i) => {
      const before = new Map((reports[i - 1] ?? []).map((m) => [m.machine, m.state]));
      for (const m of ms.filter((x) => before.has(x.machine) && before.get(x.machine) !== x.state)) {
        latest = [m.machine, ...latest.filter((x) => x !== m.machine)].slice(0, m.controlPlane ? 1 : run.atOnce);
      }
      const live = liveMachines(asked(ms)).map((m) => m.machine);
      expect(live.filter((m) => !latest.includes(m)), `report ${i}: ${ms.map((m) => m.state).join(" ")}`).toEqual([]);
      shown = Math.max(shown, live.length);
    });
    expect(shown).toBe(run.atOnce);
  });

  it("a machine whose step has just begun is shown at work, in one step", () => {
    reports.slice(1).forEach((ms, i) => {
      const before = new Map(reports[i]!.map((m) => [m.machine, m.state]));
      for (const m of ms.filter((x) => before.get(x.machine) !== x.state && x.state !== "done" && x.state !== "settingKubeProxy")) {
        const now = machineChips(m, asked(ms)).filter((c) => c.state === "now");
        expect(now.length, `report ${i + 1}: ${m.machine} ${m.state}`).toBe(1);
      }
    });
  });

  it("a step once done stays done, and the last report has every step done", () => {
    const behind = new Map<string, string[]>();
    for (const [i, ms] of reports.entries()) {
      for (const m of ms) {
        const done = machineChips(m, asked(ms)).filter((c) => c.state === "done").map((c) => c.name);
        expect(done, `report ${i}: ${m.machine} ${m.state}`).toEqual(expect.arrayContaining(behind.get(m.machine) ?? []));
        behind.set(m.machine, done);
      }
    }
    const end = reports.at(-1)!;
    expect(end.flatMap((m) => machineChips(m, asked(end))).filter((c) => c.state !== "done")).toEqual([]);
  });

  it("the step the agent left for another machine is done", () => {
    let left = 0;
    reports.slice(1).forEach((ms, i) => {
      const was = reports[i]!;
      const before = new Map(was.map((m) => [m.machine, m]));
      if (!ms.some((m) => before.get(m.machine)!.state !== m.state)) {
        return;
      }
      // Workers that go at once are at work beside each other.
      for (const m of ms.filter((x) => before.get(x.machine)!.state === x.state && (x.controlPlane || run.atOnce === 1))) {
        for (const c of machineChips(before.get(m.machine)!, asked(was)).filter((x) => x.state === "now")) {
          left++;
          expect(machineChips(m, asked(ms)).find((x) => x.name === c.name)?.state, `report ${i + 1}: ${m.machine} ${c.name}`).toBe("done");
        }
      }
    });
    const cps = reports[0]!.filter((m) => m.controlPlane).length;
    expect(left > 0).toBe(run.kind === "kubernetes" && cps > 1);
  });

  it("the round only goes up, through all three where there are several control planes of Kubernetes", () => {
    const rounds = reports.map((ms) => kubeRound(asked(ms))).filter((n) => n > 0);
    expect(rounds).toEqual([...rounds].sort((a, b) => a - b));
    const several = run.kind === "kubernetes" && reports[0]!.filter((m) => m.controlPlane).length > 1;
    expect([...new Set(rounds)]).toEqual(several ? [1, 2, 3] : []);
  });
});
