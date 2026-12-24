// The words and rules of an upgrade of Talos or Kubernetes: every reason of
// the contract has its words, for each kind; a version that fails a check
// cannot be picked; the plan's order; where a paused request waits and
// what Continue runs; what a stopped upgrade leaves with its commands; and
// what a Kubernetes upgrade leaves to its owner; the steps of each machine
// as chips, a control plane that waits for its kubelet, and the line that
// names the machine the agent is at work on.

import { describe, expect, it } from "vitest";

import { UpgradeCheckReason, UpgradeConflict, UpgradeCreateRule, UpgradeNotChecked, UpgradeRequestReason, MachineUpgradeState } from "../api/gen/minosd.schemas";
import type { Machine, MachineUpgradeProgress, UpgradeTarget } from "../api/gen/minosd.schemas";
import {
  checkSays,
  checksLine,
  checkWords,
  volumesWords,
  byMinor,
  clusterBlock,
  controlPlanesLeftOut,
  CHECKS,
  failing,
  groupLine,
  kubeRound,
  leftOn,
  liveMachines,
  machineChips,
  machineMark,
  machineReasonWords,
  machineWhy,
  machineState,
  manifestsLeft,
  manifestsMark,
  notCheckedRow,
  pausedWords,
  pausesOf,
  plan,
  proxyVersionOnly,
  requestReasonWords,
  requestWhy,
  rounds,
  runningWords,
  stepWords,
  upgradeBlocked,
  upgradeConflictWords,
  upgradeRuleWords,
  versionMarks,
} from "./upgrade";

const pass = { result: "pass", reason: "supported" } as const;
const target = (over: Partial<UpgradeTarget["checks"]> = {}, rest: Partial<UpgradeTarget> = {}): UpgradeTarget => ({
  version: "v1.14.7",
  relation: "patch",
  newestPatch: true,
  checks: { path: pass, kubernetes: pass, etcd: { result: "pass", reason: "healthy" }, agent: { result: "pass", reason: "runsUpgrades" }, open: { result: "pass", reason: "nothingOpen" }, ...over },
  ...rest,
});

const machine = (id: string, host: string, role: "controlplane" | "worker", talos = "v1.14.5", kubelet = "v1.36.3"): Machine => ({
  id, clusterId: "cl-a", hostname: host, role, stage: "running", ready: true, addresses: [`10.0.0.${id.slice(3)}`], lastSeenAt: "2026-12-04T00:00:00Z", versions: { talos, kubelet, extensions: [] },
});

describe("the volumes check", () => {
  it("says what a drain does to pinned pods, by kind, may-hold not holds, and whether the list is whole", () => {
    const talos = volumesWords({ result: "warn", reason: "podsPinned", machines: 1 }, false);
    expect(talos).toContain("may then hold the drain");
    expect(talos).toContain("restart with the machine");
    const kube = volumesWords({ result: "warn", reason: "podsPinned", machines: 2 }, true);
    expect(kube).toContain("Pods on 2 machines");
    expect(kube).toContain("while the kubelet restarts");
    expect(kube).not.toContain("restart with the machine");
    expect(volumesWords({ result: "warn", reason: "podsPinnedNotAll", machines: 1 }, false)).toContain("others may have such pods too");
    expect(volumesWords({ result: "unknown", reason: "pinnedDenied" }, false)).toContain("minosctl manage on");
    expect(volumesWords({ result: "unknown", reason: "pinnedUnread" }, false)).not.toContain("minosctl manage on");
  });
});

describe("the words of each closed list", () => {
  it("every check reason has its own words", () => {
    for (const r of Object.values(UpgradeCheckReason)) {
      const w = checkWords({ result: "pass", reason: r, machines: 2 }, "v1.14.7");
      expect(w, r).not.toContain("The hub says");
      expect(w.length, r).toBeGreaterThan(10);
    }
  });
  it("every check reason has its own words for Kubernetes too, on every check", () => {
    for (const k of CHECKS) {
      for (const r of Object.values(UpgradeCheckReason)) {
        const w = checkSays(k, { result: "pass", reason: r, machines: 2 }, "v1.37.2", "kubernetes");
        expect(w, `${k} ${r}`).not.toContain("The hub says");
      }
    }
    expect(checkSays("path", { result: "fail", reason: "wouldDowngrade", machines: 2 }, "v1.36.5", "kubernetes")).toBe("2 machines run a newer Kubernetes: this would take them back.");
    expect(checkSays("kubernetes", { result: "fail", reason: "notSupported", machines: 1 }, "v1.38.1", "kubernetes")).toBe("The Talos of 1 machine does not support Kubernetes v1.38.1: upgrade Talos first.");
    expect(checkSays("kubernetes", { result: "pass", reason: "supported" }, "v1.14.7", "talos", "v1.35.1")).toBe("Kubernetes v1.35.1 is supported by Talos v1.14.7.");
    expect(checksLine(target({ kubernetes: { result: "fail", reason: "notSupported", machines: 3 } }, { version: "v1.38.1" }), "kubernetes")).toBe(
      "Talos supports it: The Talos of 3 machines does not support Kubernetes v1.38.1: upgrade Talos first.",
    );
  });
  it("what the hub does not check: each has its words and who checks it; removed APIs, flags and image signatures are the agent's", () => {
    for (const k of Object.values(UpgradeNotChecked)) {
      expect(notCheckedRow(k).says, k).not.toBe("Not checked by the hub.");
    }
    expect(notCheckedRow("removedApis").says).toContain("stops before any machine");
    expect(notCheckedRow("removedFlags").says).toContain("stops before any machine");
    expect(notCheckedRow("removedApis", true)).toEqual({ by: "AGENT", name: "Removed APIs", says: "A patch version removes none." });
    expect(notCheckedRow("removedFlags", true)).toEqual({ by: "AGENT", name: "Removed flags", says: "A patch version removes none." });
    expect(notCheckedRow("imageSignatures")).toEqual({ by: "AGENT", name: "Image signatures", says: "Checked by the agent before any machine changes." });
    expect(notCheckedRow("installer").by).toBe("AGENT");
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
  it("an early rollback has its words; one not confirmed says the machine may still run the change", () => {
    for (const r of ["rolledBackEarly", "rollbackUnconfirmed"]) {
      expect(machineReasonWords(r), r).not.toBe(r);
    }
    const l = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "rollbackUnconfirmed" }, "v1.37.3", "w-1", true, true);
    expect(l?.says).toContain("may still run the change");
    expect(l?.commands).toEqual(["talosctl -n 10.0.0.8 get staticpodstatus", "talosctl -n 10.0.0.8 service kubelet", "kubectl uncordon w-1"]);
    expect(l?.says).toContain("Its node stays cordoned");
    const w = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "rollbackUnconfirmed", fromVersion: "v1.37.2" }, "v1.37.3", "w-1", true, true);
    // The machine's lowest version is not the failed field's: the hint
    // names none.
    expect(w?.says).toContain("back to the image it ran before the request, with talosctl patch machineconfig");
    expect(w?.says).not.toContain("v1.37.2");
    const cp = leftOn({ machine: "10.0.0.7", controlPlane: true, state: "failed", reason: "rollbackUnconfirmed" }, "v1.37.3", "cp-1", true, false);
    expect(cp?.says).not.toContain("cordoned");
    expect(cp?.commands).toEqual(["talosctl -n 10.0.0.7 get staticpodstatus", "talosctl -n 10.0.0.7 service kubelet"]);
    // With the drain, a control plane may have failed on a static pod, before any cordon.
    const cpd = leftOn({ machine: "10.0.0.7", controlPlane: true, state: "failed", reason: "rollbackUnconfirmed" }, "v1.37.3", "cp-1", true, true);
    expect(cpd?.says).not.toContain("Its node stays cordoned");
    expect(cpd?.says).toContain("If the change was its kubelet");
    expect(cpd?.commands).toEqual(["talosctl -n 10.0.0.7 get staticpodstatus", "talosctl -n 10.0.0.7 service kubelet", "kubectl get node cp-1", "kubectl uncordon cp-1"]);
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "rollbackUnconfirmed" }, "v1.37.3", "w-1", false, true)).toBeUndefined();
  });
  it("a node whose cordon stays has its words", () => {
    for (const r of ["nodeReplaced", "cordonKept", "notDrainedOnlyNode", "rightsMissing"]) {
      expect(machineReasonWords(r), r).not.toBe(r);
    }
  });
  it("every refusal of a Kubernetes image has its words", () => {
    for (const r of ["imageRepositoryNotChecked", "imageNotFound", "imageRegistryUnreachable", "imageSignatureMissing", "imageSignatureInvalid", "imageSignerOther", "imageSignatureOtherImage"]) {
      expect(machineReasonWords(r), r).not.toBe(r);
    }
    expect(requestWhy({ reason: "signatureRefused", refusedBecause: "imageSignerOther" })).toBe("The agent refused it before any machine: an image was not signed by its project.");
    expect(requestWhy({ reason: "refused", refusedBecause: "imageRepositoryNotChecked" })).toContain("talosctl upgrade-k8s");
  });
  it("every refusal of a machine's installer has its words", () => {
    for (const r of ["schematicUnknown", "extensionsNoSchematic", "schematicNotAcknowledged", "schematicNotExtensionsOnly", "ownSchematicNotExtensionsOnly", "stockOtherArch", "kernelArgsConflict", "installerRefusesConfig", "notFactory", "secureBoot", "platformUnknown", "installerNotFound"]) {
      expect(machineReasonWords(r), r).not.toBe(r);
    }
  });
});

describe("why a machine stopped", () => {
  const host = (a: string) => (a === "10.5.0.3" ? "cp-2" : a);
  it("names the gate that did not pass and the machine it read", () => {
    expect(machineWhy({ reason: "gatesFailed", gate: "etcdMemberUnhealthy", gateMachine: "10.5.0.3" }, host)).toBe("a health gate did not pass: cp-2 etcd member not healthy");
    expect(machineWhy({ reason: "gatesFailed", gate: "kubernetesApiRefused" }, host)).toBe("a health gate did not pass: the Kubernetes API did not answer the agent");
    expect(machineWhy({ reason: "gatesFailed" }, host)).toBe("a health gate did not pass");
    expect(machineWhy({}, host)).toBe("");
  });
});

describe("a version", () => {
  it("cannot be picked when a check fails, and says which", () => {
    const t = target({ path: { result: "fail", reason: "wouldDowngrade", machines: 2 } });
    expect(failing(t)).toEqual(["path"]);
    expect(checksLine(t)).toBe("Upgrade path: 2 machines run a newer version: this would take them back.");
    expect(failing(target())).toEqual([]);
    expect(checksLine(target())).toBe("every check passes");
    expect(checksLine(target({ etcd: { result: "warn", reason: "twoControlPlanes" }, path: { result: "unknown", reason: "machineVersionUnknown", machines: 1 } }))).toBe("1 warn, 1 unknown");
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
  it("asked to reboot and not done, in a request that drains: the node is said cordoned, with its command", () => {
    const rb = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "rolledBackByTalos" }, "v1.14.7", "w-1", true, true);
    expect(rb?.says).toContain("may stay cordoned");
    expect(rb?.commands).toContain("kubectl uncordon w-1");
    const nr = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "installedNotRebooted", reason: "rebootNotSeen" }, "v1.14.7", "w-1", true, true);
    expect(nr?.commands).toEqual(["talosctl -n 10.0.0.8 reboot", "talosctl -n 10.0.0.8 rollback", "kubectl uncordon w-1"]);
    // Never asked to reboot (its node was given back), or no drain: no cordon is said.
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "installedNotRebooted", reason: "etcdUnhealthy" }, "v1.14.7", "w-1", true, true)?.commands).not.toContain("kubectl uncordon w-1");
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "rolledBackByTalos" }, "v1.14.7", "w-1", true, false)?.says).not.toContain("cordoned");
    // Not healthy after its reboot: the node may still be cordoned.
    for (const reason of ["gatesFailed", "machineNotBack", "versionUnexpected"]) {
      const f = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason }, "v1.14.7", "w-1", true, true);
      expect(f?.commands).toContain("kubectl uncordon w-1");
      expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason }, "v1.14.7", "w-1", true, false)).toBeUndefined();
    }
  });
  it("a cordon that may be left, given back by its node's name", () => {
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "uncordonFailed" }, "v1.14.7", "w-1", true)?.commands).toEqual(["kubectl uncordon w-1"]);
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "uncordonFailed" }, "v1.14.7", "w-1", false)).toBeUndefined();
  });
  it("puts no reported text that is not an address or a host name into a command", () => {
    expect(leftOn({ machine: "10.0.0.8; rm -rf /", controlPlane: false, state: "installedNotRebooted" }, "v1.14.7", undefined, true)?.commands).toEqual([]);
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "failed", reason: "cordoning" }, "v1.14.7", "w 1", true)?.commands).toEqual([]);
    // A Kubernetes machine whose kubelet was tried and did not stay keeps its cordon when the request drained.
    for (const reason of ["tryRolledBack", "rollbackNotSeen", "rolledBackEarly"] as const) {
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
  it("a machine done whose node is another Node at its address: it stays cordoned, give it back by its name", () => {
    const l = leftOn({ machine: "10.0.0.8", controlPlane: false, state: "done", reason: "nodeReplaced" }, "v1.14.7", "w-1", false);
    expect(l?.commands).toEqual(["kubectl uncordon w-1"]);
    expect(l?.says).toContain("stays cordoned");
  });
  it("a cordon the agent cannot say is its own, on any machine: a node may be left cordoned, check it, then uncordon it", () => {
    for (const state of ["done", "alreadyAt", "failed"] as const) {
      const l = leftOn({ machine: "10.0.0.8", controlPlane: false, state, reason: "cordonKept" }, "v1.14.7", "w-1", false);
      expect(l?.says, state).toBe("A node may be left cordoned: check it with kubectl get node, and uncordon it if it is.");
      expect(l?.commands, state).toEqual(["kubectl get node w-1", "kubectl uncordon w-1"]);
    }
    expect(machineReasonWords("cordonKept")).toContain("may be left cordoned");
  });
  it("a control plane left out is refused also for its kube-proxy image, unset or another", () => {
    expect(machineReasonWords("controlPlanesFirst")).toContain("does not run the version in every component");
    expect(machineReasonWords("controlPlanesFirst")).toContain("names another kube-proxy image or none");
  });
  it("nothing for a machine done", () => {
    expect(leftOn({ machine: "10.0.0.8", controlPlane: false, state: "done" }, "v1.14.7", "w-1", true)).toBeUndefined();
  });
});

describe("Kubernetes", () => {
  const step = (machine: string, state: MachineUpgradeState): MachineUpgradeProgress => ({ machine, controlPlane: false, state });
  const allDone = [step("mc-1", "done"), step("mc-2", "alreadyAt"), step("mc-3", "notChosen")];
  const ms = [machine("mc-1", "cp-1", "controlplane", "v1.14.5", "v1.37.2"), machine("mc-2", "cp-2", "controlplane"), machine("mc-3", "w-1", "worker"), machine("mc-4", "w-2", "worker", "v1.14.5", "1.37.2")];
  it("the plan passes over workers whose kubelet runs the version, never a control plane", () => {
    const p = plan(ms, "v1.37.2", "1", "kubernetes");
    expect(p.steps.map((s) => s.machines.map((m) => m.hostname))).toEqual([["cp-1"], ["cp-2"], ["w-1"]]);
    expect(p.already.map((m) => m.hostname)).toEqual(["w-2"]);
  });
  it("a request that names machines must name every control plane not on the version", () => {
    expect(controlPlanesLeftOut(ms, ["mc-3"], "v1.37.2").map((m) => m.hostname)).toEqual(["cp-2"]);
    expect(controlPlanesLeftOut(ms, ["mc-3", "mc-2"], "v1.37.2")).toEqual([]);
  });
  it("a request done by an agent that did not sync leaves the manifests, with the command only for a version fit for it; nothing for Talos or a synced request", () => {
    expect(manifestsLeft({ kind: "kubernetes", state: "done", toVersion: "v1.37.2" })?.command).toBe("talosctl upgrade-k8s --to v1.37.2");
    expect(manifestsLeft({ kind: "kubernetes", state: "done", toVersion: "v1.37.2", manifests: { state: "done" } })).toBeUndefined();
    expect(manifestsLeft({ kind: "kubernetes", state: "done", toVersion: "v1.37.2\nrm" })?.command).toBeUndefined();
    expect(manifestsLeft({ kind: "talos", state: "done", toVersion: "v1.14.7" })).toBeUndefined();
    // A request still running, or stopped before every machine, leaves nothing of the manifests yet.
    expect(manifestsLeft({ kind: "kubernetes", state: "running", toVersion: "v1.37.2" })).toBeUndefined();
    const stopped = [step("mc-1", "done"), step("mc-3", "skipped")];
    expect(manifestsLeft({ kind: "kubernetes", state: "failed", toVersion: "v1.37.2", machines: stopped, manifests: { state: "skipped", reason: "halted" } })).toBeUndefined();
    expect(manifestsLeft({ kind: "kubernetes", state: "running", toVersion: "v1.37.2", machines: allDone, manifests: { state: "syncingManifests" } })).toBeUndefined();
  });
  it("a final request whose machines all run the version and whose sync is not done leaves the manifests, whatever ended it", () => {
    for (const [state, manifests] of [
      ["failed", { state: "skipped", reason: "halted" }],
      ["failed", { state: "syncingManifests" }],
      ["canceled", { state: "pending" }],
      ["canceled", undefined],
    ] as const) {
      const f = manifestsLeft({ kind: "kubernetes", state, toVersion: "v1.37.2", machines: allDone, manifests });
      expect(f?.command, `${state} ${manifests?.state}`).toBe("talosctl upgrade-k8s --to v1.37.2");
    }
    expect(manifestsLeft({ kind: "kubernetes", state: "failed", toVersion: "v1.37.2", machines: allDone, manifests: { state: "syncingManifests" } })?.says).toContain("did not finish");
    expect(manifestsLeft({ kind: "kubernetes", state: "done", toVersion: "v1.37.2", machines: allDone, manifests: { state: "done" } })).toBeUndefined();
    // On a final request a step pending or syncing did not finish; on an open one it is what it says.
    expect(manifestsMark("syncingManifests", false)).toEqual(["warn", "not finished"]);
    expect(manifestsMark("pending", false)).toEqual(["warn", "not finished"]);
    expect(manifestsMark("syncingManifests", true)).toEqual(["acc", "syncing"]);
    expect(manifestsMark("skipped", false)).toEqual(["off", "not run"]);
  });
  it("an object kept for want of an annotation: the card says the command deletes it and how to keep it", () => {
    const f = manifestsLeft({ kind: "kubernetes", state: "failed", toVersion: "v1.37.2", machines: allDone, manifests: { state: "failed", reason: "manifestsNotOwned" } });
    expect(f?.says).toContain("carries no inventory annotation, so it was kept");
    expect(f?.says).toContain("The first command below deletes it");
    expect(f?.says).toContain("kube-system/talos-bootstrap-manifests-inventory");
    expect(f?.says).not.toContain("not Talos's");
    expect(f?.command).toBe("talosctl upgrade-k8s --to v1.37.2");
    expect(f?.keep).toBe("talosctl upgrade-k8s --to v1.37.2 --manifests-no-prune");
    expect(manifestsLeft({ kind: "kubernetes", state: "failed", toVersion: "v1.37.2\nrm", machines: allDone, manifests: { state: "failed", reason: "manifestsNotOwned" } })?.keep).toBeUndefined();
  });
  it("the card says the command moves the kubelets of machines the request left out, and an agent lost is not known to have finished", () => {
    const mixed = [step("mc-1", "done"), step("mc-3", "notChosen")];
    expect(manifestsLeft({ kind: "kubernetes", state: "canceled", toVersion: "v1.37.2", machines: mixed, manifests: { state: "pending" } })?.says).toContain("--upgrade-kubelet=false");
    expect(manifestsLeft({ kind: "kubernetes", state: "canceled", toVersion: "v1.37.2", machines: [step("mc-1", "done")], manifests: { state: "pending" } })?.says).not.toContain("--upgrade-kubelet");
    const lost = manifestsLeft({ kind: "kubernetes", state: "failed", reason: "agentLost", toVersion: "v1.37.2", machines: allDone, manifests: { state: "syncingManifests" } });
    expect(lost?.says).toContain("is not known to have finished");
    expect(lost?.says).not.toContain("did not finish");
  });
  it("a failed sync of the manifests says why and how to finish", () => {
    const f = manifestsLeft({ kind: "kubernetes", state: "failed", toVersion: "v1.37.2", machines: allDone, manifests: { state: "failed", reason: "manifestsNotReady" } });
    expect(f?.command).toBe("talosctl upgrade-k8s --to v1.37.2");
    expect(f?.says).toContain("the bootstrap manifests were not ready in time");
    expect(manifestsMark("syncingManifests")).toEqual(["acc", "syncing"]);
    expect(manifestsMark("failed")).toEqual(["crit", "failed"]);
    expect(manifestsMark("done")).toEqual(["ok", "synced"]);
  });
});

describe("pauses and steps", () => {
  it("a step in words", () => {
    expect(stepWords({ part: "kubelet" }, "cp-1")).toBe("the kubelet of cp-1");
    expect(stepWords({ part: "controlPlaneImages" }, "cp-2")).toBe("the control-plane images of cp-2");
    expect(stepWords({ part: "controlPlaneImages" }, "cp-2", { state: "pending" })).toBe("the control-plane images of cp-2");
    expect(stepWords({ part: "controlPlaneImages" }, "cp-2", { state: "upgradingApiServer" })).toBe("the controller manager, scheduler and kube-proxy field of cp-2");
    expect(stepWords({ part: "controlPlaneImages" }, "cp-2", { state: "upgradingApiServer", kubeProxyOff: "versionOnly" })).toBe("the controller manager, scheduler and kube-proxy version of cp-2");
    expect(stepWords({ part: "controlPlaneImages" }, "cp-2", { state: "upgradingApiServer", kubeProxyOff: "noImage" })).toBe("the controller manager and scheduler of cp-2");
    expect(stepWords({ part: "machine" }, "w-1")).toBe("w-1");
  });
  it("a paused request says the cluster is whole and what Continue runs", () => {
    expect(pausedWords({ pauseAfterEachStep: true, kind: "talos" }, "cp-3")).toBe("Paused between steps: no node is cordoned, no machine is being changed, nothing times out. Continue runs cp-3, then it pauses again.");
    expect(pausedWords({ pauseAfterEachStep: true, kind: "kubernetes" }, undefined)).toContain("no change is being tried");
    expect(pausedWords({ pauseAfterEachStep: false, kind: "talos" }, undefined)).toContain("after the first worker");
  });
  it("the pauses a request runs with: a run without pauses ends the first worker's", () => {
    expect(pausesOf({ pauseAfterEachStep: true, pauseAfterFirstWorker: true, runsWithoutPauses: false })).toBe("each");
    expect(pausesOf({ pauseAfterEachStep: false, pauseAfterFirstWorker: true, runsWithoutPauses: false })).toBe("first");
    expect(pausesOf({ pauseAfterEachStep: false, pauseAfterFirstWorker: true, runsWithoutPauses: true })).toBe("none");
  });
  it("a refusal names what was asked", () => {
    expect(upgradeConflictWords("ended", "stop")).toBe("It ended before the stop arrived: nothing to stop.");
    expect(upgradeConflictWords("ended", "pause")).toBe("It has ended: nothing to pause or run.");
    expect(upgradeConflictWords("agentCannotStep", "pause")).toBe("The agent does not run upgrades step by step: update the agent first.");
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

describe("the steps of a machine", () => {
  const m = (machine: string, controlPlane: boolean, state: string, reason?: string): MachineUpgradeProgress =>
    ({ machine, controlPlane, state, ...(reason ? { reason } : {}) }) as MachineUpgradeProgress;
  const req = (kind: string, machines: MachineUpgradeProgress[], over: Record<string, unknown> = {}) => ({ kind, drain: true, state: "running", machines, ...over }) as never;
  const line = (cs: { name: string; state: string }[]) => cs.map((c) => `${c.name}:${c.state}`).join(" ");

  it("Talos: install, cordon, drain, reboot, check, uncordon; cordon, drain and uncordon only with a drain", () => {
    const x = m("10.0.0.7", true, "rebooting");
    expect(line(machineChips(x, req("talos", [x])))).toBe("install:done cordon:done drain:done reboot:now check:todo uncordon:todo");
    expect(line(machineChips(x, req("talos", [x], { drain: false })))).toBe("install:done reboot:now check:todo");
    const p = m("10.0.0.8", false, "pending");
    expect(machineChips(p, req("talos", [p])).every((c) => c.state === "todo")).toBe(true);
    const d = m("10.0.0.8", false, "done");
    expect(machineChips(d, req("talos", [d])).every((c) => c.state === "done")).toBe(true);
    const i = m("10.0.0.8", false, "installed");
    expect(line(machineChips(i, req("talos", [i])))).toBe("install:done cordon:now drain:todo reboot:todo check:todo uncordon:todo");
    expect(line(machineChips(i, req("talos", [i], { drain: false })))).toBe("install:done reboot:now check:todo");
    expect(machineChips(m("a", false, "notChosen"), req("talos", []))).toEqual([]);
    expect(machineChips(m("a", false, "alreadyAt"), req("talos", []))).toEqual([]);
  });

  it("Kubernetes: a control plane's components then its kubelet; a worker's pull, drain, kubelet, uncordon, the drain's only with a drain", () => {
    const cp = m("10.0.0.7", true, "upgradingScheduler");
    expect(line(machineChips(cp, req("kubernetes", [cp])))).toBe("pull:done apiserver:done controller-manager:done scheduler:now kube-proxy field:todo kubelet:todo");
    expect(line(machineChips(cp, req("kubernetes", [cp], { drain: false })))).toBe("pull:done apiserver:done controller-manager:done scheduler:now kube-proxy field:todo kubelet:todo");
    const cpd = m("10.0.0.7", true, "draining");
    expect(line(machineChips(cpd, req("kubernetes", [cpd])))).toBe("pull:done apiserver:done controller-manager:done scheduler:done kube-proxy field:done kubelet:now");
    const w = m("10.0.0.8", false, "draining");
    expect(line(machineChips(w, req("kubernetes", [w])))).toBe("pull:done drain:now kubelet:todo uncordon:todo");
    const wk = m("10.0.0.8", false, "upgradingKubelet");
    expect(line(machineChips(wk, req("kubernetes", [wk], { drain: false })))).toBe("pull:done kubelet:now");
  });

  it("a failed machine is red on the step its reason names, the steps before it done; a reason that names none marks nothing", () => {
    const t = m("10.0.0.8", false, "failed", "drainBlocked");
    expect(line(machineChips(t, req("talos", [t])))).toBe("install:done cordon:done drain:fail reboot:todo check:todo uncordon:todo");
    const rb = m("10.0.0.8", false, "rolledBackByTalos", "rolledBackByTalos");
    expect(line(machineChips(rb, req("talos", [rb], { state: "failed" })))).toBe("install:done cordon:done drain:done reboot:done check:fail uncordon:todo");
    const w = m("10.0.0.8", false, "failed", "tryRolledBack");
    expect(line(machineChips(w, req("kubernetes", [w], { state: "failed" })))).toBe("pull:done drain:done kubelet:fail uncordon:todo");
    const cp = m("10.0.0.7", true, "failed", "tryRolledBack");
    expect(machineChips(cp, req("kubernetes", [cp], { state: "failed" })).every((c) => c.state === "todo")).toBe(true);
    const behind = m("10.0.0.7", true, "failed", "apiServerBehind");
    expect(machineChips(behind, req("kubernetes", [behind], { state: "failed" })).every((c) => c.state === "todo")).toBe(true);
    const wb = m("10.0.0.8", false, "failed", "apiServerBehind");
    expect(line(machineChips(wb, req("kubernetes", [wb], { state: "failed" })))).toBe("pull:done drain:done kubelet:fail uncordon:todo");
    const n = m("10.0.0.8", false, "installedNotRebooted", "canceled");
    expect(line(machineChips(n, req("talos", [n], { state: "canceled" })))).toBe("install:done cordon:todo drain:todo reboot:todo check:todo uncordon:todo");
  });

  // Seen on a cluster: controlplane-1 finished its kube-proxy field and the
  // agent moved to controlplane-2's API server; the page kept controlplane-1
  // at work on its kube-proxy field and named it in the line.
  it("in the kubelet turn the control plane preparing its kubelet is the one at work; the others wait for theirs", () => {
    const cp1 = m("10.0.0.7", true, "settingKubeProxy");
    const cp2 = m("10.0.0.8", true, "preparingKubelet");
    const cp3 = m("10.0.0.9", true, "settingKubeProxy");
    const r = req("kubernetes", [cp1, cp2, cp3]);
    expect(liveMachines(r)).toEqual([cp2]);
    expect(machineState(cp2, r)).toEqual({ tone: "acc", word: "running", live: true });
    expect(line(machineChips(cp2, r))).toBe("pull:done apiserver:done controller-manager:done scheduler:done kube-proxy field:done kubelet:now");
    expect(machineState(cp1, r).word).toBe("waits for kubelet");
    expect(machineState(cp3, r).word).toBe("waits for kubelet");
    const paused = req("kubernetes", [cp1, cp2, cp3], { state: "paused" });
    expect(liveMachines(paused)).toEqual([]);
    expect(machineState(cp2, paused)).toEqual({ tone: "off", word: "waits for kubelet", live: false });
  });

  // Every API server moves before any other component: a control plane whose
  // API server is moved waits for the others, then for its turn.
  it("a control plane whose API server is moved waits for the other API servers and for its turn", () => {
    const cp1 = m("10.0.0.7", true, "upgradingApiServer");
    const cp2 = m("10.0.0.8", true, "upgradingApiServer");
    const cp3 = m("10.0.0.9", true, "pullingImages");
    const r = req("kubernetes", [cp1, cp2, cp3]);
    expect(liveMachines(r)).toEqual([cp3]);
    expect(machineState(cp1, r)).toEqual({ tone: "off", word: "waits for API servers", live: false });
    expect(machineState(cp2, r).word).toBe("waits for API servers");
    expect(line(machineChips(cp1, r))).toBe("pull:done apiserver:done controller-manager:todo scheduler:todo kube-proxy field:todo kubelet:todo");
    // The last API server: the earlier ones wait, it is at work.
    const cp3a = m("10.0.0.9", true, "upgradingApiServer");
    const r2 = req("kubernetes", [cp1, cp2, cp3a]);
    expect(liveMachines(r2)).toEqual([cp3a]);
    expect(line(machineChips(cp3a, r2))).toBe("pull:done apiserver:now controller-manager:todo scheduler:todo kube-proxy field:todo kubelet:todo");
    // The second pass: one control plane on its controller manager, the others wait.
    const cp1c = m("10.0.0.7", true, "upgradingControllerManager");
    const r3 = req("kubernetes", [cp1c, cp2, cp3a]);
    expect(liveMachines(r3)).toEqual([cp1c]);
    expect(machineState(cp3a, r3)).toEqual({ tone: "off", word: "waits for its turn", live: false });
    // Paused between steps: nothing is at work.
    const paused = req("kubernetes", [cp1, cp2, cp3a], { state: "paused" });
    expect(liveMachines(paused)).toEqual([]);
    expect(machineState(cp3a, paused).word).toBe("waits for API servers");
  });

  // Seen on a cluster: between two control planes of the second pass the last
  // one's apiserver chip lit again, as if it were upgraded a second time.
  it("the mark goes over three control planes as the agent does: no step once done is shown at work again, between steps included", () => {
    const [A, C, S, P, K] = ["upgradingApiServer", "upgradingControllerManager", "upgradingScheduler", "settingKubeProxy", "upgradingKubelet"];
    const [w, i, q, d] = ["pending", "pullingImages", "preparingKubelet", "done"];
    // Each report in turn, and the control plane at work with its step ("" between steps).
    const walk: [string[], string][] = [
      [[i, w, w], "1 pull"],
      [[A, w, w], "1 apiserver"],
      [[A, i, w], "2 pull"],
      [[A, A, w], "2 apiserver"],
      [[A, A, i], "3 pull"],
      [[A, A, A], "3 apiserver"],
      [[C, A, A], "1 controller-manager"],
      [[S, A, A], "1 scheduler"],
      [[P, A, A], ""],
      [[P, C, A], "2 controller-manager"],
      [[P, S, A], "2 scheduler"],
      [[P, P, A], ""],
      [[P, P, C], "3 controller-manager"],
      [[P, P, S], "3 scheduler"],
      [[P, P, P], "3 kube-proxy field"],
      [[q, P, P], "1 kubelet"],
      [[K, P, P], "1 kubelet"],
      [[d, P, P], ""],
      [[d, q, P], "2 kubelet"],
      [[d, K, P], "2 kubelet"],
      [[d, d, P], ""],
      [[d, d, K], "3 kubelet"],
    ];
    // The round goes up only, in step with the walk: 6 reports of API servers, 9 of the other images, the kubelets.
    expect(walk.map(([states]) => kubeRound(req("kubernetes", states.map((s, n) => m(`cp-${n + 1}`, true, s))))).join("")).toBe("1111112222222223333333");
    const behind = [new Set<string>(), new Set<string>(), new Set<string>()];
    for (const [states, at] of walk) {
      const cps = states.map((s, n) => m(`cp-${n + 1}`, true, s));
      const r = req("kubernetes", cps);
      const now = cps.flatMap((cp, n) => machineChips(cp, r).filter((c) => c.state === "now").map((c) => `${n + 1} ${c.name}`));
      expect(now, states.join(" ")).toEqual(at ? [at] : []);
      expect(liveMachines(r).map((x) => x.machine), states.join(" ")).toEqual(at ? [`cp-${at[0]}`] : []);
      cps.forEach((cp, n) => {
        const done = new Set(machineChips(cp, r).filter((c) => c.state === "done").map((c) => c.name));
        for (const step of behind[n]!) {
          expect(done.has(step), `${states.join(" ")}: cp-${n + 1} ${step} stays done`).toBe(true);
        }
        behind[n] = done;
      });
    }
    expect(runningWords(req("kubernetes", [m("cp-1", true, P!), m("cp-2", true, A!), m("cp-3", true, A!)]), (x) => x.machine)).toBe("0 of 3 machines done; kubelets go after the last control plane.");
  });

  it("a control plane whose kube-proxy field is done while another is at work waits for its kubelet: not at work, its kubelet still to come, not named", () => {
    const cp1 = m("10.0.0.7", true, "settingKubeProxy");
    const cp2 = m("10.0.0.8", true, "upgradingApiServer");
    const cp3 = m("10.0.0.9", true, "pending");
    const r = req("kubernetes", [cp1, cp2, cp3]);
    expect(machineState(cp1, r)).toEqual({ tone: "off", word: "waits for kubelet", live: false });
    expect(line(machineChips(cp1, r))).toBe("pull:done apiserver:done controller-manager:done scheduler:done kube-proxy field:done kubelet:todo");
    expect(machineState(cp2, r)).toEqual({ tone: "acc", word: "running", live: true });
    expect(liveMachines(r)).toEqual([cp2]);
    const names = (x: MachineUpgradeProgress) => x.machine;
    expect(runningWords(r, names)).toBe("10.0.0.8: API server tried, waiting for it. 0 of 3 machines done; kubelets go after the last control plane.");
    // A later control plane in its kube-proxy field: the earlier one waits.
    const cp2b = m("10.0.0.8", true, "settingKubeProxy");
    const r2 = req("kubernetes", [cp1, cp2b, cp3]);
    expect(liveMachines(r2)).toEqual([cp2b]);
    expect(machineState(cp1, r2).word).toBe("waits for kubelet");
    // The first control plane's kubelet: every other control plane waits.
    const cp1k = m("10.0.0.7", true, "upgradingKubelet");
    const r3 = req("kubernetes", [cp1k, m("10.0.0.8", true, "settingKubeProxy"), m("10.0.0.9", true, "settingKubeProxy")]);
    expect(liveMachines(r3)).toEqual([cp1k]);
    // Between one control plane's kubelet done and the next one's turn (its
    // gates), the last control plane whose field was set is not at work.
    const cp1d = m("10.0.0.7", true, "done");
    const last = m("10.0.0.9", true, "settingKubeProxy");
    const r4 = req("kubernetes", [cp1d, m("10.0.0.8", true, "settingKubeProxy"), last]);
    expect(liveMachines(r4)).toEqual([]);
    expect(machineState(last, r4)).toEqual({ tone: "off", word: "waits for kubelet", live: false });
    expect(runningWords(r4, names)).toBe("1 of 3 machines done.");
    // Paused between steps: nothing is at work.
    expect(liveMachines(req("kubernetes", [cp1, cp3], { state: "paused" }))).toEqual([]);
    expect(machineState(cp1, req("kubernetes", [cp1, cp3], { state: "paused" })).word).toBe("waits for kubelet");
    // Alone in its kube-proxy field, it is at work on it; Talos has no such wait.
    expect(machineState(cp1, req("kubernetes", [cp1, cp3])).live).toBe(true);
    expect(machineState(m("a", true, "rebooting"), req("talos", [])).word).toBe("rebooting");
  });

  // kube-proxy off, with no image named (a network plugin in its place): the
  // agent has no field to move, so a control plane stays upgradingScheduler.
  it("without a kube-proxy field one control plane at most is at work, and one past its scheduler waits for its kubelet", () => {
    const [A, C, S, K, q, d] = ["upgradingApiServer", "upgradingControllerManager", "upgradingScheduler", "upgradingKubelet", "preparingKubelet", "done"];
    const walk: [string[], string][] = [
      [[A, A, A], "1:3 apiserver"],
      [[C, A, A], "2:1 controller-manager"],
      [[S, A, A], "2:1 scheduler"],
      [[S, C, A], "2:2 controller-manager"],
      [[S, S, A], "2:2 scheduler"],
      [[S, S, C], "2:3 controller-manager"],
      [[S, S, S], "2:3 scheduler"],
      [[q, S, S], "3:1 kubelet"],
      [[K, S, S], "3:1 kubelet"],
      [[d, S, S], "3:"],
      [[d, K, S], "3:2 kubelet"],
      [[d, d, S], "3:"],
      [[d, d, K], "3:3 kubelet"],
    ];
    for (const [states, at] of walk) {
      const cps = states.map((s, n) => m(`cp-${n + 1}`, true, s));
      const r = req("kubernetes", cps);
      const now = cps.flatMap((cp, n) => machineChips(cp, r).filter((c) => c.state === "now").map((c) => `${n + 1} ${c.name}`));
      expect(`${kubeRound(r)}:${now.join()}`, states.join(" ")).toBe(at);
      expect(liveMachines(r).map((x) => x.machine), states.join(" ")).toEqual(now.map((x) => `cp-${x[0]}`));
    }
    const paused = req("kubernetes", [m("cp-1", true, S!), m("cp-2", true, S!)], { state: "paused" });
    expect(liveMachines(paused)).toEqual([]);
    // A worker at work: every control plane is behind it.
    expect(liveMachines(req("kubernetes", [m("cp-1", true, S!), m("w-1", false, K!)])).map((x) => x.machine)).toEqual(["w-1"]);
  });

  it("where kube-proxy is off its step is its version, or no step when no image is named; the heading says the same", () => {
    const cp = (state: string, kubeProxyOff?: "versionOnly" | "noImage") => ({ ...m("10.0.0.7", true, state), kubeProxyOff });
    const names = (x: MachineUpgradeProgress) => machineChips(x, req("kubernetes", [x])).map((c) => `${c.name}:${c.state}`).slice(3).join(" ");
    expect(names(cp("settingKubeProxy"))).toBe("scheduler:done kube-proxy field:now kubelet:todo");
    expect(names(cp("settingKubeProxy", "versionOnly"))).toBe("scheduler:done kube-proxy version:now kubelet:todo");
    // Before the agent began on the machine nobody said whether kube-proxy is on.
    expect(names(cp("pending"))).toBe("scheduler:todo kube-proxy:todo kubelet:todo");
    expect(names(cp("pending", "versionOnly"))).toBe("scheduler:todo kube-proxy version:todo kubelet:todo");
    expect(names(cp("upgradingScheduler", "noImage"))).toBe("scheduler:now kubelet:todo");
    expect(names(cp("done", "noImage"))).toBe("scheduler:done kubelet:done");
    const second = (...cps: MachineUpgradeProgress[]) => rounds(req("kubernetes", cps))[1];
    expect(second(cp("pending", "noImage"), cp("pending", "noImage"))).toBe("controller manager, scheduler");
    expect(second(cp("pending", "noImage"), cp("pending", "versionOnly"))).toBe("controller manager, scheduler, kube-proxy version");
    expect(second(cp("pending"), cp("pending", "versionOnly"))).toBe("controller manager, scheduler, kube-proxy");
    const off = (...cps: MachineUpgradeProgress[]) => proxyVersionOnly(req("kubernetes", cps));
    expect(off(cp("done", "noImage"))).toBe("");
    expect(off(cp("done", "versionOnly"), cp("done", "noImage"))).toBe("kube-proxy is off on this cluster: only its version in the configuration changes, nothing starts.");
    expect(off(cp("done", "versionOnly"), cp("done"))).toBe("kube-proxy is off on 1 control plane: only its version in the configuration changes, nothing starts.");
    // One the request does not touch may have it on: nothing is said of the cluster.
    expect(off(cp("pending", "versionOnly"), cp("alreadyAt"))).toContain("off on 1 control plane:");
    expect(off(cp("pending", "versionOnly"), cp("notChosen"))).toContain("off on 1 control plane:");
    expect(off(cp("pending", "versionOnly"), cp("alreadyAt", "versionOnly"))).toContain("off on this cluster:");
    expect(off(cp("pending"), cp("alreadyAt", "versionOnly"))).toBe("");
    // A request that ended there says the step by the same name.
    expect(machineState(cp("settingKubeProxy", "versionOnly"), req("kubernetes", [], { state: "lost" })).word).toBe("kube-proxy version");
    expect(machineState(cp("settingKubeProxy"), req("kubernetes", [], { state: "lost" })).word).toBe("kube-proxy field");
    expect(runningWords(req("kubernetes", [cp("settingKubeProxy", "versionOnly")]), (x) => x.machine)).toContain("10.0.0.7: kube-proxy version in its configuration.");
  });

  it("a request says no round where there is none: Talos, one control plane, nothing begun, all done, ended, an earlier agent's order", () => {
    const cps = (...states: string[]) => states.map((s, n) => m(`cp-${n + 1}`, true, s));
    const w = m("w-1", false, "upgradingKubelet");
    expect(kubeRound(req("talos", cps("rebooting", "pending")))).toBe(0);
    expect(kubeRound(req("kubernetes", [...cps("upgradingApiServer"), m("w-1", false, "pending")]))).toBe(0);
    expect(kubeRound(req("kubernetes", cps("pending", "pending")))).toBe(0);
    expect(kubeRound(req("kubernetes", [...cps("done", "done"), w]))).toBe(0);
    expect(kubeRound(req("kubernetes", cps("done", "upgradingKubelet"), { state: "failed" }))).toBe(0);
    expect(kubeRound(req("kubernetes", cps("settingKubeProxy", "upgradingApiServer", "pending")))).toBe(0);
    // One not chosen, or at the version already, is in no round.
    expect(kubeRound(req("kubernetes", cps("upgradingApiServer", "notChosen", "alreadyAt")))).toBe(0);
    expect(kubeRound(req("kubernetes", cps("upgradingScheduler", "upgradingApiServer", "notChosen")))).toBe(2);
    // A control plane drains in its kubelet's turn; a pause keeps the round.
    expect(kubeRound(req("kubernetes", cps("draining", "settingKubeProxy")))).toBe(3);
    expect(kubeRound(req("kubernetes", cps("settingKubeProxy", "upgradingApiServer"), { state: "paused" }))).toBe(2);
  });

  it("the line names the machine at work, how many more, and how many are done", () => {
    const names = (x: MachineUpgradeProgress) => x.machine;
    const r = req("talos", [m("cp-1", true, "done"), m("w-1", false, "draining"), m("w-2", false, "rebooting"), m("w-3", false, "pending")]);
    expect(runningWords(r, names)).toBe("w-1: draining the node, and 1 more. 1 of 4 machines done.");
    expect(runningWords(req("talos", [m("cp-1", true, "pending")]), names)).toBe("0 of 1 machine done.");
  });
});

describe("versions by minor", () => {
  const pass = { result: "pass", reason: "supported" } as const;
  const ok = { path: pass, kubernetes: pass, etcd: pass, agent: pass, open: pass };
  const t = (version: string, over: Partial<UpgradeTarget> = {}): UpgradeTarget => ({ version, relation: "other", newestPatch: false, checks: ok, ...over });
  const skips = { ...ok, path: { result: "fail", reason: "skipsMinor" } as const };

  it("a minor none of whose versions can be picked is one line, with the version to go through", () => {
    const gs = byMinor([t("v1.38.1", { checks: skips, via: "v1.37.3" }), t("v1.38.0", { checks: skips, via: "v1.37.3" }), t("v1.37.3"), t("v1.37.2"), t("v1.36.9")]);
    expect(gs.map((g) => `${g.minor}:${g.versions.length}:${g.closed}`)).toEqual(["v1.38:2:true", "v1.37:2:false", "v1.36:1:false"]);
    expect(groupLine(gs[0]!, "kubernetes")).toBe("Upgrade path: More than one minor on: upgrade one minor at a time. Go through v1.37.3 first.");
    expect(checksLine(t("v1.38.1", { checks: skips, via: "v1.37.3" }), "kubernetes")).toContain("Go through v1.37.3 first.");
  });

  it("a Talos minor this minosd does not know is one line that says what it needs", () => {
    const unknown = { ...ok, path: { result: "fail", reason: "targetUnknown" } as const, kubernetes: { result: "unknown", reason: "targetUnknown" } as const };
    const gs = byMinor([t("v1.15.0", { checks: unknown }), t("v1.14.9")]);
    expect(gs.map((g) => `${g.minor}:${g.closed}`)).toEqual(["v1.15:true", "v1.14:false"]);
    expect(groupLine(gs[0]!, "talos")).toBe("Talos v1.15 needs a newer minosd: this one does not know it yet.");
    expect(checkSays("kubernetes", { result: "fail", reason: "targetUnknown", machines: 2 }, "v1.38.1", "kubernetes")).toBe(
      "The Talos of 2 machines is newer than this minosd knows: update minosd first.",
    );
  });

  it("a minor stays open while one of its versions can be picked, and a cluster's own block closes none", () => {
    const down = { ...ok, path: { result: "fail", reason: "wouldDowngrade", machines: 1 } as const };
    expect(byMinor([t("v1.37.3"), t("v1.37.1", { checks: down })])[0]!.closed).toBe(false);
    const agentOff = { ...ok, agent: { result: "fail", reason: "agentObserves" } as const };
    expect(byMinor([t("v1.37.3", { checks: agentOff })])[0]!.closed).toBe(false);
    // Talos too old for this Kubernetes: closed, no version to go through.
    const talos = { ...ok, kubernetes: { result: "fail", reason: "notSupported", machines: 2 } as const };
    const g = byMinor([t("v1.39.0", { checks: talos })])[0]!;
    expect(g.closed).toBe(true);
    expect(groupLine(g, "kubernetes")).not.toContain("Go through");
  });
});
