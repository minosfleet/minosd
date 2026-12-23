// The words of applying: every state and reason of the contract has its
// own words, an unknown one is shown by its own word, and the small
// arithmetic of a request (its tally, its try window, how long it took).

import { describe, expect, it } from "vitest";

import { ApplyConflict, ApplyRequestReason, ApplyRequestState, MachineApplyReason, MachineApplyState } from "../api/gen/minosd.schemas";
import type { MachineApplyProgress } from "../api/gen/minosd.schemas";
import { calledOffBy, clock, conflictWords, hms, machineWhy, machineWord, requestWhy, requestWord, runLogCommand, stoppedOn, stepText, tally, took, underFor, WINDOW, windowEnds } from "./apply";

const m = (state: string, reason?: string): MachineApplyProgress => ({ machine: "10.0.0.1", controlPlane: false, state: state as MachineApplyProgress["state"], ...(reason ? { reason: reason as MachineApplyProgress["reason"] } : {}) });

describe("the words of applying", () => {
  it("has words of its own for every machine state and reason, request state and reason, and conflict of the contract", () => {
    expect(Object.values(MachineApplyState).map((s) => machineWord(s))).toEqual([
      ["off", "pending"],
      ["acc", "applying"],
      ["ok", "confirmed"],
      ["warn", "rolled back"],
      ["warn", "refused"],
      ["off", "skipped"],
      ["crit", "failed"],
      ["off", "not chosen"],
    ]);
    for (const r of Object.values(MachineApplyReason)) {
      // A reason the console knows is a sentence of its own, never "Reason: x." (the words of an unknown one).
      // canceled is said per state (rolled back, skipped, failed): it is never a refusal.
      const st = r === "canceled" ? "skipped" : "refused";
      expect(machineWhy(st, r), r).not.toMatch(/^Reason: /);
      expect(machineWhy(st, r), r).toMatch(/\.$/);
    }
    expect(Object.values(ApplyRequestState).map((s) => requestWord(s)[0])).toEqual(["off", "acc", "acc", "ok", "crit", "off"]);
    for (const r of Object.values(ApplyRequestReason)) {
      expect(requestWhy(r)[0], r).not.toMatch(/^Ended: /);
    }
    for (const c of Object.values(ApplyConflict)) {
      expect(conflictWords(c), c).not.toMatch(/^The hub refused it/);
    }
  });

  it("shows a value the contract adds later by its own word", () => {
    expect(machineWord("paused")).toEqual(["off", "paused"]);
    expect(machineWhy("refused", "tooHot")).toBe("Reason: tooHot.");
    expect(requestWord("queued")).toEqual(["off", "queued"]);
    expect(requestWhy("asleep")[0]).toBe("Ended: asleep.");
    expect(conflictWords("quota")).toBe("The hub refused it (quota).");
  });

  it("says of a machine under an earlier session's try what its state says, not that nothing changed", () => {
    expect(machineWhy("refused", "labelsUnknown")).toBe("Its node labels could not be read, so its layers are unknown. Nothing changed.");
    const left = machineWhy("failed", "labelsUnknown");
    expect(left).toContain("Its node labels could not be read");
    expect(left).toContain("it may hold the change");
    expect(left).not.toContain("Nothing changed");
    expect(machineWhy("skipped", "controlPlanesUnhealthy")).toBe("Not reached: a control plane no longer passes its checks.");
    const back = machineWhy("rolledBack", "controlPlanesUnhealthy");
    expect(back).toContain("control plane");
    expect(back).toContain("the machine holds its earlier configuration");
    expect(back).not.toContain("Not reached");
    // The step's own words claim nothing about the machine.
    expect(stepText({ step: "planned", outcome: "failed", reason: "labelsUnknown", at: "2026-12-05T09:14:30Z" }, (x) => x)).not.toContain("Nothing changed");
  });

  it("calls a machine that met the intent already no change, not refused", () => {
    expect(machineWord("refused", "noChange")).toEqual(["ok", "no change"]);
    expect(machineWord("refused", "fieldNotLive")).toEqual(["warn", "refused"]);
    expect(machineWhy("rolledBack", "canceled")).toMatch(/^Canceled after its try was sent/);
    expect(machineWhy("skipped", "canceled")).toBe("Not reached: canceled.");
  });

  it("says a run a save stopped was stopped by it, and sends nobody to the agent's log", () => {
    const by = calledOffBy({ cancelRequested: false, reason: "intentChanged" });
    for (const st of ["rolledBack", "refused", "skipped"]) {
      expect(machineWhy(st, "canceled", by), st).toContain("the configuration was changed while");
      expect(machineWhy(st, "canceled", by), st).not.toContain("log");
    }
    expect(calledOffBy({ cancelRequested: true, reason: "canceled" })).toBe(true);
    expect(calledOffBy({ cancelRequested: false, reason: "machineNotConfirmed" })).toBe(false);
  });

  it("says a try called off without a cancel is not a cancel, and when a try's window ends", () => {
    expect(machineWhy("rolledBack", "canceled", true)).toBe("Canceled after its try was sent; the machine holds its earlier configuration.");
    expect(machineWhy("rolledBack", "canceled", false)).toBe("Called off after its try was sent, without a cancel; the agent's log says why. The machine holds its earlier configuration.");
    expect(machineWhy("refused", "canceled", true)).toBe("Canceled before the change was sent.");
    expect(machineWhy("refused", "canceled", false)).toBe("Called off before the change was sent, without a cancel; the agent's log says why.");
    const failed = { step: "settled", outcome: "failed", at: "2026-12-13T19:58:52Z", reason: "canceled" } as NonNullable<MachineApplyProgress["steps"]>[number];
    expect(stepText(failed, (x) => x, true)).toBe("Waiting to settle: canceled");
    expect(stepText(failed, (x) => x, false)).toBe("Waiting to settle: called off without a cancel");
    const back = { step: "rolledBack", outcome: "done", at: "2026-12-13T19:58:52Z", reason: "canceled" } as NonNullable<MachineApplyProgress["steps"]>[number];
    expect(stepText(back, (x) => x)).toBe("The machine runs its earlier configuration");
    expect(machineWhy("skipped", "canceled", true)).toBe("Not reached: canceled.");
    expect(machineWhy("skipped", "canceled", false)).toBe("Not reached: called off without a cancel; the agent's log says why.");
    const step = (s: string, outcome: string, at: string, seconds?: number) => ({ step: s, outcome, at, ...(seconds ? { seconds } : {}) }) as NonNullable<MachineApplyProgress["steps"]>[number];
    const tried = { ...m("applying"), steps: [step("sentTry", "failed", "2026-12-13T19:58:00Z", 150), step("sentTry", "done", "2026-12-13T19:58:52Z", 150)] };
    expect(windowEnds(tried)).toBe("2026-12-13T20:01:22.000Z");
    expect(windowEnds({ ...m("applying"), steps: [step("sentTry", "failed", "2026-12-13T19:58:00Z", 150)] })).toBeUndefined();
    expect(windowEnds(m("pending"))).toBeUndefined();
    // Why a run was called off is in lines that name the request, in either pod of the agent.
    expect(runLogCommand("admin@c", "ar-7")).toBe(`kubectl --context admin@c -n minosd-system logs -l app.kubernetes.io/name=minosd-agent --prefix --tail=-1 | grep -F '"request":"ar-7"'`);
  });

  it("adds a request's machines up in a fixed order, and finds the one it stopped on", () => {
    const ms = [m("confirmed"), m("rolledBack", "gatesFailed"), m("skipped", "halted"), m("skipped", "halted"), m("refused", "noChange")];
    expect(tally(ms)).toBe("1 confirmed, 1 no change, 1 rolled back, 2 not reached");
    expect(tally([m("skipped", "canceled"), m("skipped", "halted")])).toBe("1 skipped, 1 not reached");
    expect(machineWord("skipped", "halted")).toEqual(["off", "not reached"]);
    expect(stoppedOn(ms)).toBe(ms[1]);
    expect(stoppedOn([m("refused", "noChange"), m("confirmed")])).toBeUndefined();
    expect(tally([m("paused")])).toBe("1 paused");
  });

  it("says how long a machine has been under its try, never how long is left, and how long a request took", () => {
    const start = "2026-11-26T09:32:24Z";
    // The window is 2.5 min, or 5 when the change restarts a control-plane pod: the console cannot know which, so it counts up.
    expect(underFor(start, Date.parse("2026-11-26T09:35:42Z"))).toBe(198);
    expect(clock(198)).toBe("3:18");
    expect(underFor(start, Date.parse("2026-11-26T09:30:00Z"))).toBe(0);
    expect(underFor(undefined, 0)).toBe(0);
    expect(underFor("not a time", 0)).toBe(0);
    expect(WINDOW).toBe("2.5 min, or 5 when a control-plane pod restarts");
    expect(machineWhy("rolledBack", "gatesFailed")).not.toContain("2 min");
    expect(machineWhy("rolledBack", "gatesFailed")).not.toContain("not tried again");
    expect(machineWhy("rolledBack", "notHealthyBefore")).toBe("Talos took its try back while the agent changed sessions. It was not tried again: Did not pass its checks before the change.");
    expect(machineWhy("refused", "notHealthyBefore")).toBe("Did not pass its checks before the change.");
    expect(machineWhy("rolledBack", "windowExpired")).not.toContain("2 min");
    expect(hms("2026-11-26T09:32:24.5+01:00")).toBe("08:32:24");
    expect(hms("garbage")).toBe("–");
    expect(took("2026-11-26T09:30:58Z", "2026-11-26T09:34:33Z")).toBe("3 min 35 s");
    expect(took("2026-11-26T09:30:58Z", "2026-11-26T09:31:06Z")).toBe("8 s");
    expect(took("2026-11-26T09:30:58Z", undefined)).toBe("");
  });
});
