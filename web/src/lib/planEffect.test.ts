import { describe, expect, it } from "vitest";

import type { ApplyWarningsLine, IntentReport } from "../api/gen/minosd.schemas";

import { effectDetail, planByEffect } from "./planEffect";

function report(machineId: string, paths: [string, string, IntentReport["paths"][number]["state"]][], over: Partial<IntentReport> = {}): IntentReport {
  return {
    machineId,
    clusterId: "c",
    hostname: machineId,
    comparison: "current",
    intentVersion: 9,
    talosVersion: "v1.14.7",
    paths: paths.map(([document, path, state]) => ({ document, path, state })),
    ...over,
  } as IntentReport;
}

const lines: ApplyWarningsLine[] = [
  {
    line: "1.14",
    managed: true,
    warnings: ["restartsKubelet", "nextBoot", "mayCutNetwork"],
    paths: [
      { document: "v1alpha1", path: "machine.kubelet.extraArgs", warnings: ["restartsKubelet"], notApplied: false },
      { document: "v1alpha1", path: "machine.install.extraKernelArgs", warnings: ["nextBoot"], notApplied: false },
      { document: "ResolverConfig", path: "nameservers", warnings: ["mayCutNetwork"], notApplied: false },
    ],
  } as ApplyWarningsLine,
];

describe("planByEffect", () => {
  it("says a change by hand only at the machine that has it", () => {
    const labels: ApplyWarningsLine[] = [{ line: "1.14", managed: true, warnings: ["overwritesChange"], paths: [{ document: "KubeNodeConfig", path: "labels.a", warnings: ["overwritesChange"], notApplied: false }] } as ApplyWarningsLine];
    const byHand = report("w-1", [["KubeNodeConfig", "labels.a", "differs"]]);
    byHand.paths = byHand.paths.map((p) => ({ ...p, changedOnMachine: true }));
    const got = planByEffect([report("cp-1", [["KubeNodeConfig", "labels.a", "differs"]]), byHand], labels, 9);
    expect(got.map((p) => p.warnings)).toEqual([[], ["overwritesChange"]]);
  });

  it("puts each machine in the heaviest group one of its changed paths gives", () => {
    const got = planByEffect(
      [
        report("cp-1", [["v1alpha1", "machine.kubelet.extraArgs", "matches"], ["ResolverConfig", "nameservers", "matches"]]),
        report("w-1", [["v1alpha1", "machine.kubelet.extraArgs", "differs"], ["v1alpha1", "machine.install.extraKernelArgs", "absent"]]),
        report("w-2", [["v1alpha1", "machine.install.extraKernelArgs", "differs"]]),
        report("w-3", [["ResolverConfig", "nameservers", "differs"], ["v1alpha1", "machine.sysctls", "absent"]]),
        report("w-4", [["v1alpha1", "machine.kubelet.extraArgs", "invalid"]]),
        report("w-5", [], { intentVersion: 8 }),
        report("w-6", [], { comparison: "outdated" }),
      ],
      lines,
      9,
    );
    expect(got.map((p) => [p.hostname, p.effect])).toEqual([
      ["cp-1", "none"],
      ["w-1", "restarts"],
      ["w-2", "later"],
      ["w-3", "inPlace"],
      ["w-4", "invalid"],
      ["w-5", "notCompared"],
      ["w-6", "notCompared"],
    ]);
    expect(got[1]?.warnings).toEqual(["restartsKubelet", "nextBoot"]);
    expect(got[3]?.changes).toEqual(["ResolverConfig · nameservers", "v1alpha1 · machine.sysctls"]);
    expect(got[3]?.warnings).toEqual(["mayCutNetwork"]);
    expect(effectDetail(got[1]!)).toBe("kubelet");
    expect(effectDetail(got[2]!)).toBe("after the next reboot");
  });
  it("never says no change of a machine whose fields are counted and not named: what the apply does to them is not known", () => {
    const got = planByEffect(
      [
        report("w-1", [["v1alpha1", "machine.kubelet.extraArgs", "matches"]], { unnamedExtra: 3 }),
        report("w-2", [["v1alpha1", "machine.kubelet.extraArgs", "differs"]], { unnamedExtra: 1 }),
        report("w-3", [["v1alpha1", "machine.kubelet.extraArgs", "invalid"]], { unnamedExtra: 1 }),
      ],
      lines,
      9,
    );
    expect(got.map((p) => [p.effect, effectDetail(p)])).toEqual([
      ["notCompared", "3 fields not in the configuration, names unknown"],
      ["notCompared", "1 field not in the configuration, names unknown"],
      ["invalid", ""],
    ]);
    // What the report does name is still said.
    expect(got[1]?.changes).toEqual(["v1alpha1 · machine.kubelet.extraArgs"]);
  });
  it("reads a path's warnings on the machine's own line", () => {
    const got = planByEffect([report("w-1", [["v1alpha1", "machine.kubelet.extraArgs", "differs"]], { talosVersion: "v1.13.12" })], lines, 9);
    expect(got[0]?.effect).toBe("inPlace");
  });
});
