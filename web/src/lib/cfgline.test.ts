import { describe, expect, it } from "vitest";
import type { MachineApplyProgress } from "../api/gen/minosd.schemas";
import { configLine, namesText, type LineInput } from "./cfgline";

const base: LineInput = { version: 7, manage: true, live: true, refused: false, total: 12, compared: 12, matches: 12, differ: 0, invalid: 0, names: [] };
const m = (state: MachineApplyProgress["state"]): MachineApplyProgress => ({ machine: "10.0.0.1", controlPlane: false, state });

describe("the first line of Configuration", () => {
  it("says the cluster runs the version when every machine matches", () => {
    expect(configLine(base)).toEqual({ kind: "inStep", tone: "ok", title: "The cluster runs version 7.", facts: "12 of 12 machines match" });
  });
  it("says it in the past, never in green, when the agent is away", () => {
    expect(configLine({ ...base, live: false })).toMatchObject({ kind: "inStep", tone: "info", title: "The cluster ran version 7 at the last comparison." });
  });
  it("names the machines that differ after the version was applied", () => {
    const l = configLine({ ...base, matches: 11, differ: 1, names: ["w-4"], last: { state: "done", intentVersion: 7, machines: [] } });
    expect(l).toEqual({ kind: "differ", tone: "warn", title: "1 machine differs from version 7.", facts: "w-4" });
  });
  it("says a newer version is saved and not applied, with what would change", () => {
    const l = configLine({ ...base, version: 8, matches: 0, differ: 12, names: ["a", "b", "c", "d"], last: { state: "done", intentVersion: 7, machines: [] } });
    expect(l).toEqual({ kind: "notApplied", tone: "warn", title: "Version 8 is saved and not applied.", facts: "12 machines would change: a, b, c and 9 more" });
  });
  it("does not say 'not applied' of an observed cluster, which applies nothing", () => {
    expect(configLine({ ...base, manage: false, differ: 2, names: ["a", "b"] }).kind).toBe("differ");
  });
  it("counts an apply's machines that ended, of those chosen", () => {
    const l = configLine({ ...base, last: { state: "running", intentVersion: 8, machines: [m("confirmed"), m("skipped"), m("applying"), m("pending"), m("notChosen")] } });
    expect(l).toEqual({ kind: "applying", tone: "info", title: "Applying version 8.", facts: "2 of 4 machines done" });
  });
  it("says a failed apply of this version before the comparison", () => {
    expect(configLine({ ...base, differ: 1, names: ["a"], last: { state: "failed", intentVersion: 7, machines: [] } }).kind).toBe("failed");
  });
  it("puts a refusal and an invalid version first", () => {
    expect(configLine({ ...base, refused: true, differ: 3 }).kind).toBe("refused");
    expect(configLine({ ...base, invalid: 2, differ: 3 })).toMatchObject({ kind: "invalid", tone: "err", title: "Version 7 is invalid on 2 of 12 machines." });
    expect(configLine({ ...base, live: false, invalid: 2 })).toMatchObject({ tone: "info", title: "Version 7 was invalid on 2 of 12 machines at the last comparison." });
  });
  it("says of a comparison that was not read only that, never that the version reaches nothing", () => {
    expect(configLine({ ...base, total: 0, compared: 0, matches: 0, unread: true })).toEqual({ kind: "notRead", tone: "warn", title: "The comparison with version 7 was not read.", facts: "the hub did not answer" });
  });
  it("says the version only of the machines compared, never in green, while others are not", () => {
    expect(configLine({ ...base, compared: 1, matches: 1 })).toEqual({ kind: "inStep", tone: "info", title: "The machines compared run version 7.", facts: "1 of 12 machines match" });
    expect(configLine({ ...base, live: false, compared: 1, matches: 1 })).toMatchObject({ tone: "info", title: "The machines compared ran version 7 at the last comparison." });
  });
  it("says what is not compared yet, and a version that reaches nothing", () => {
    expect(configLine({ ...base, compared: 0, matches: 0 }).kind).toBe("notCompared");
    expect(configLine({ ...base, total: 0, compared: 0, matches: 0 }).kind).toBe("nothing");
  });
});

describe("names of machines", () => {
  it("lists up to three, then counts the rest", () => {
    expect(namesText(["a"], 1)).toBe("a");
    expect(namesText(["a", "b"], 2)).toBe("a and b");
    expect(namesText(["a", "b", "c"], 3)).toBe("a, b and c");
    expect(namesText(["a", "b", "c", "d"], 5)).toBe("a, b, c and 2 more");
  });
});
