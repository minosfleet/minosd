import { describe, expect, it } from "vitest";

import type { UpgradeCheckRequest, UpgradeFinding } from "../api/gen/minosd.schemas";
import { findingName, findingWords, manifestName, manifestsCount, readCheck } from "./upgradecheck";

const answer = (over: Partial<UpgradeCheckRequest> = {}): UpgradeCheckRequest => ({
  id: "uc-1", clusterId: "cl-a", kind: "kubernetes", toVersion: "v1.37.2", allowPreRelease: false, state: "ready", findings: [], findingsMore: false, manifests: [], manifestsMore: false,
  manifestsRead: true, requestedBy: { kind: "user" }, createdAt: "2026-12-24T00:00:00Z", ...over,
});
const host = (m: { machine: string }) => m.machine;
const flag: UpgradeFinding = { name: "flag/kube-apiserver/x", kind: "flag", component: "kube-apiserver", value: "x", machines: [{ machine: "10.0.0.7" }] };
const read = (c: UpgradeCheckRequest, names: string[] = [], leave = false) => {
  const v = readCheck(c, new Set(names), leave, host);
  return { ...v, marks: Object.fromEntries(v.rows.map((r) => [r.key, r.mark[0]])) };
};

describe("an agent's check", () => {
  it("passes every row when nothing was found", () => {
    expect(read(answer())).toMatchObject({ stops: "", marks: { removedApis: "PASS", removedFlags: "PASS", imageSignatures: "PASS", bootstrapManifests: "PASS" } });
    expect(read(answer({ kind: "talos" })).marks).toEqual({ installer: "PASS" });
  });

  it("wants every finding confirmed by its own name", () => {
    const c = answer({ findings: [flag, { ...flag, name: "flag/kube-apiserver/y", value: "y" }] });
    expect(read(c).stops).toBe("Confirm 2 findings to continue.");
    expect(read(c, ["flag/kube-apiserver/x"])).toMatchObject({ stops: "Confirm 1 finding to continue.", marks: { removedFlags: "CONFIRM" } });
    expect(read(c, ["flag/kube-apiserver/x", "flag/kube-apiserver/y"])).toMatchObject({ stops: "", marks: { removedFlags: "CONFIRMED" } });
    // One it could not name cannot be confirmed.
    expect(read({ ...c, findingsMore: true }, ["flag/kube-apiserver/x", "flag/kube-apiserver/y"]).stops).toContain("Too many findings");
  });

  it("never lets a signature through, on whatever machine, and claims nothing of the rows it did not reach", () => {
    for (const why of ["imageSignatureMissing", "imageSignatureInvalid", "imageSignerOther", "imageSignatureOtherImage"]) {
      const v = read(answer({ refusedBecause: why, manifestsRead: false }), [], true);
      expect(v.stops, why).toBe("A signature can't be skipped.");
      expect(v.marks, why).toEqual({ removedApis: "NOT REACHED", removedFlags: "NOT REACHED", imageSignatures: "FAIL", bootstrapManifests: "NOT REACHED" });
    }
    expect(read(answer({ kind: "talos", refusedBecause: "signatureInvalid", refusedOn: { machine: "10.0.0.7" } }))).toMatchObject({ stops: "A signature can't be skipped.", marks: { installer: "FAIL" } });
  });

  it("does not stop at what the options can answer: a machine left out, another schematic, manifests left as they are", () => {
    const one = read(answer({ refusedBecause: "configUnread", refusedOn: { machine: "10.0.0.7" } }));
    expect(one.stops).toBe("");
    expect(one.rows.at(-1)).toMatchObject({ key: "other", mark: ["FAIL", "crit"], says: "10.0.0.7: its configuration could not be read." });
    expect(read(answer({ kind: "talos", refusedBecause: "schematicUnknown" })).stops).toBe("");
    const manifests = answer({ refusedBecause: "manifestsOutsideSync", manifestsRead: false });
    expect(read(manifests).stops).toBe("The agent would refuse this upgrade now.");
    expect(read(manifests, [], true)).toMatchObject({ stops: "", marks: { bootstrapManifests: "SKIPPED" } });
    expect(read(answer({ refusedBecause: "busy" })).stops).toBe("The agent would refuse this upgrade now.");
  });

  it("says a finding, a manifest and their count in words", () => {
    expect(findingWords(flag, "1.37", host)).toEqual({ what: "--x, kube-apiserver on 10.0.0.7", why: "kube-apiserver does not start with this flag. Remove it from the configuration first." });
    expect(findingWords({ ...flag, kind: "featureGate", component: "kubelet", value: "Gate" }, "1.37", host).why).toBe("The kubelet does not start with this gate. Remove it from the configuration first.");
    expect(findingName("flag/kubelet/x")).toBe("--x, kubelet");
    expect(findingName("api//a.v1.b")).toBe("a.v1.b");
    expect(manifestName({ action: "create", kind: "Namespace", name: "cilium-secrets" })).toBe("Namespace cilium-secrets");
    expect(manifestsCount([{ action: "delete", kind: "Service", name: "a" }, { action: "change", kind: "Service", name: "b" }], true)).toBe("2 objects and more: 1 changed, 1 deleted.");
  });
});
