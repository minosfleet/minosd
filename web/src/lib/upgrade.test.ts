// The words and rules of a Talos upgrade: every reason of the contract has
// its words, a version that fails a check cannot be picked, the plan's
// order, and what a stopped upgrade leaves with its commands.

import { describe, expect, it } from "vitest";

import { UpgradeCheckReason, UpgradeConflict, UpgradeCreateRule, UpgradeRequestReason, MachineUpgradeState } from "../api/gen/minosd.schemas";
import type { Machine, UpgradeTarget } from "../api/gen/minosd.schemas";
import { checksLine, checkWords, clusterBlock, failing, leftOn, machineMark, machineReasonWords, plan, requestReasonWords, requestWhy, upgradeBlocked, upgradeConflictWords, upgradeRuleWords, versionMarks } from "./upgrade";

const pass = { result: "pass", reason: "supported" } as const;
const target = (over: Partial<UpgradeTarget["checks"]> = {}, rest: Partial<UpgradeTarget> = {}): UpgradeTarget => ({
  version: "v1.14.7",
  relation: "patch",
  newestPatch: true,
  checks: { path: pass, kubernetes: pass, etcd: { result: "pass", reason: "healthy" }, agent: { result: "pass", reason: "runsUpgrades" }, open: { result: "pass", reason: "nothingOpen" }, ...over },
  ...rest,
});

const machine = (id: string, host: string, role: "controlplane" | "worker", talos = "v1.14.5"): Machine => ({
  id, clusterId: "cl-a", hostname: host, role, stage: "running", ready: true, addresses: [`10.0.0.${id.slice(3)}`], lastSeenAt: "2026-12-04T00:00:00Z", versions: { talos, extensions: [] },
});

describe("the words of each closed list", () => {
  it("every check reason has its own words", () => {
    for (const r of Object.values(UpgradeCheckReason)) {
      const w = checkWords({ result: "pass", reason: r, machines: 2 }, "v1.14.7");
      expect(w, r).not.toContain("The hub says");
      expect(w.length, r).toBeGreaterThan(10);
    }
  });
  it("counts the machines a reason is about", () => {
    expect(checkWords({ result: "fail", reason: "notSupported", machines: 3 }, "v1.16.0")).toBe("Talos does not support the step to v1.16.0 from the version of 3 machines.");
    expect(checkWords({ result: "fail", reason: "wouldDowngrade", machines: 1 }, "v1.14.6")).toBe("1 machine runs a newer version: this would take it back.");
    expect(checkWords({ result: "pass", reason: "supported" }, "v1.14.7", "v1.35.1")).toBe("Kubernetes v1.35.1 is supported by Talos v1.14.7.");
  });
  it("every reason of a request, conflict, rule and machine state", () => {
    for (const r of Object.values(UpgradeRequestReason)) {
      expect(requestReasonWords(r), r).not.toBe("");
    }
    for (const c of Object.values(UpgradeConflict)) {
      expect(upgradeConflictWords(c), c).not.toContain("refused it (");
    }
    for (const r of Object.values(UpgradeCreateRule)) {
      expect(upgradeRuleWords(r), r).not.toBe("The hub refused the request's fields.");
    }
    for (const s of Object.values(MachineUpgradeState)) {
      expect(machineMark(s)[1], s).not.toMatch(/[A-Z]{2}|[a-z][A-Z]/);
    }
  });
  it("a refusal before any machine says the agent's word for it, and only a refusal does", () => {
    expect(requestWhy({ reason: "refused", refusedBecause: "schematicUnknown" })).toBe("The agent refused it before any machine: its schematic is not known.");
    expect(requestWhy({ reason: "signatureRefused", refusedBecause: "signatureInvalid" })).toBe("The agent refused it before any machine: the installer's signature did not verify.");
    expect(requestWhy({ reason: "pathRefused", refusedBecause: "talosTooOld" })).toBe("The agent refused it before any machine: its Talos is too old for this upgrade.");
    expect(requestWhy({ reason: "refused" })).toBe("The agent refused it before any machine.");
    expect(requestWhy({ reason: "machineFailed", refusedBecause: "busy" })).toBe(requestReasonWords("machineFailed"));
  });
  it("a node whose cordon stays has its words", () => {
    for (const r of ["nodeReplaced", "cordonKept", "notDrainedOnlyNode", "rightsMissing"]) {
      expect(machineReasonWords(r), r).not.toBe(r);
    }
  });
  it("every refusal of a machine's installer has its words", () => {
    for (const r of ["schematicUnknown", "extensionsNoSchematic", "schematicNotAcknowledged", "schematicNotExtensionsOnly", "ownSchematicNotExtensionsOnly", "stockOtherArch", "notFactory", "secureBoot", "platformUnknown", "installerNotFound"]) {
      expect(machineReasonWords(r), r).not.toBe(r);
    }
  });
});

describe("a version", () => {
  it("cannot be picked when a check fails, and says which", () => {
    const t = target({ path: { result: "fail", reason: "wouldDowngrade", machines: 2 } });
    expect(failing(t)).toEqual(["path"]);
    expect(checksLine(t)).toBe("Upgrade path: 2 machines run a newer version: this would take them back.");
    expect(failing(target())).toEqual([]);
    expect(checksLine(target())).toBe("every check passes");
    expect(checksLine(target({ etcd: { result: "warn", reason: "twoControlPlanes" }, path: { result: "unknown", reason: "targetUnknown" } }))).toBe("1 warn, 1 unknown");
  });
  it("carries its marks", () => {
    expect(versionMarks(target())).toEqual(["patch", "newest patch"]);
    expect(versionMarks(target({}, { relation: "nextMinor", newestPatch: false }))).toEqual(["next minor"]);
    expect(versionMarks(target({}, { relation: "other", newestPatch: false }))).toEqual([]);
  });
  it("a check the same for every version that fails blocks them all", () => {
    expect(clusterBlock([target({ open: { result: "fail", reason: "applyOpen" } })])).toBe("An apply of this cluster is not finished.");
    expect(clusterBlock([target()])).toBe("");
    expect(clusterBlock([])).toBe("");
  });
});

describe("the plan", () => {
  const ms = [
    machine("mc-5", "w-3", "worker"),
    machine("mc-2", "cp-2", "controlplane"),
    machine("mc-4", "w-2", "worker"),
    machine("mc-1", "cp-1", "controlplane"),
    machine("mc-3", "w-1", "worker"),
    machine("mc-6", "w-4", "worker"),
    machine("mc-7", "w-5", "worker", "v1.14.7"),
  ];
  it("takes control planes one at a time, a first worker alone, then batches; passes over machines at the version", () => {
    const p = plan(ms, "v1.14.7", "2");
    expect(p.steps.map((s) => [s.phase, s.batch, s.machines.map((m) => m.hostname)])).toEqual([
      ["cp", 0, ["cp-1"]],
      ["cp", 0, ["cp-2"]],
      ["first", 0, ["w-1"]],
      ["batch", 1, ["w-2", "w-3"]],
      ["batch", 2, ["w-4"]],
    ]);
    expect(p.already.map((m) => m.hostname)).toEqual(["w-5"]);
  });
  it("a percentage of the workers, rounded up", () => {
    expect(plan(ms, "v1.14.7", "10%").steps.filter((s) => s.phase === "batch").map((s) => s.machines.length)).toEqual([1, 1, 1]);
  });
});

describe("what a stopped upgrade leaves", () => {
  it("installed and not rebooted: reboot it, or roll back", () => {
    const l = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "installedNotRebooted", fromVersion: "v1.14.5" }, "v1.14.7", "w-1", true);
    expect(l?.commands).toEqual(["talosctl -n 10.0.0.8 reboot", "talosctl -n 10.0.0.8 rollback"]);
    expect(l?.says).toContain("boots at the machine's next reboot");
  });
  it("rolled back by Talos: nothing to undo, and where to read why", () => {
    expect(leftOn({ machine: "10.0.0.8", controlPlane: true, state: "rolledBackByTalos" }, "v1.14.7", undefined, true)?.commands).toEqual(["talosctl -n 10.0.0.8 version", "talosctl -n 10.0.0.8 dmesg"]);
  });
  it("a cordon that may be left, given back by its node's name", () => {
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "uncordonFailed" }, "v1.14.7", "w-1", true)?.commands).toEqual(["kubectl uncordon w-1"]);
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "uncordonFailed" }, "v1.14.7", "w-1", false)).toBeUndefined();
  });
  it("puts no reported text that is not an address or a host name into a command", () => {
    expect(leftOn({ machine: "10.0.0.8; rm -rf /", controlPlane: false, state: "installedNotRebooted" }, "v1.14.7", undefined, true)?.commands).toEqual([]);
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "cordoning" }, "v1.14.7", "w 1", true)?.commands).toEqual([]);
    // A Kubernetes machine whose kubelet was tried and did not stay keeps its cordon when the request drained.
    for (const reason of ["tryRolledBack", "rollbackNotSeen"] as const) {
      expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason }, "v1.37.3", "w-1", true, true)?.commands).toEqual(["kubectl uncordon w-1"]);
      expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason }, "v1.37.3", "w-1", true, false)).toBeUndefined();
      expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason }, "v1.37.3", "w-1", false, true)).toBeUndefined();
    }
  });
  it("a control plane whose try did not stay may have failed before any cordon: its cordon is not said as a fact", () => {
    for (const reason of ["tryRolledBack", "rollbackNotSeen"] as const) {
      const l = leftOn({ machine: "10.0.0.7", controlPlane: true, state: "failed", reason }, "v1.37.3", "cp-1", true, true);
      expect(l?.says).not.toContain("so its node stays cordoned");
      expect(l?.says).toContain("If it was the kubelet");
      expect(l?.commands).toEqual(["kubectl get node cp-1", "kubectl uncordon cp-1"]);
    }
    const w = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "tryRolledBack" }, "v1.37.3", "w-1", true, true);
    expect(w?.says).toContain("so its node stays cordoned");
  });
  it("a machine done whose node stays cordoned: give it back by its node's name", () => {
    for (const reason of ["nodeReplaced", "cordonKept"]) {
      const l = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "done", reason }, "v1.14.7", "w-1", false);
      expect(l?.commands, reason).toEqual(["kubectl uncordon w-1"]);
      expect(l?.says, reason).toContain("stays cordoned");
    }
  });
  it("nothing for a machine done", () => {
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "done" }, "v1.14.7", "w-1", true)).toBeUndefined();
  });
});

describe("who may start", () => {
  const c = { id: "cl-a", name: "a", labels: {}, etag: "1", createdAt: "", updatedAt: "", apply: "onRequest", attachment: { state: "connected", mode: "manage" } } as never;
  it("an operator of a managed cluster taking requests", () => {
    expect(upgradeBlocked(c, true)).toBe("");
    expect(upgradeBlocked(c, false)).toContain("views only");
    expect(upgradeBlocked({ ...(c as object), attachment: { state: "connected", mode: "observe" } } as never, true)).toContain("Management on");
    expect(upgradeBlocked({ ...(c as object), apply: "report" } as never, true)).toContain("paused");
  });
});
