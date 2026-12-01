import { describe, expect, it } from "vitest";

import { conditionWord } from "./attention";
import { formsFor } from "./detach";
import { parseAuditFilter, parseBindingFilter, parseChangeFilter, parseMachineFilter } from "./filters";
import { parseLabels } from "./labels";
import { inventory, linesFor, removalWords } from "./inventory";
import { fleetNewestEnd, newestEnd, oldestEnd } from "./timeline";
import { shownValue } from "./value";

const clear = (text: string) => ({ kind: "clear" as const, text });
const digest = (n: number) => ({ kind: "digest" as const, digest: { algorithm: "hmac-sha256" as const, hex: String(n % 10).repeat(64) } });

describe("the filters of the other lists", () => {
  it("turn words into the API's query parameters", () => {
    expect(parseMachineFilter("host:node-1 role:cp stage:running ready:no talos:v1.14.5")).toEqual({
      params: { hostname: ["node-1"], role: ["controlplane"], stage: ["running"], ready: false, talosVersion: ["v1.14.5"] },
    });
    expect(parseChangeFilter("kind:modified kind:added path:machine.kubelet cluster:prod-eu-core")).toEqual({
      params: { kind: ["modified", "added"], pathPrefix: "machine.kubelet", clusterName: "prod-eu-core" },
    });
    expect(parseAuditFilter("outcome:denied action:createToken resource:tokens actor:u-1")).toEqual({
      params: { outcome: ["denied"], action: ["createToken"], resourceType: ["tokens"], actorId: ["u-1"] },
    });
    expect(parseBindingFilter("role:admin group:platform")).toEqual({ params: { role: ["admin"], subjectKind: ["group"], subjectId: ["platform"] } });
    expect(parseMachineFilter("  ")).toEqual({ params: {} });
  });

  it("send the bare words together as the search q, beside the other filters", () => {
    expect(parseMachineFilter("CP-1 eu role:worker")).toEqual({ params: { q: "CP-1 eu", role: ["worker"] } });
    expect(parseChangeFilter("kubelet kind:added")).toEqual({ params: { q: "kubelet", kind: ["added"] } });
    expect(parseAuditFilter("alice outcome:denied tokens")).toEqual({ params: { q: "alice tokens", outcome: ["denied"] } });
    expect(parseBindingFilter("Ops role:admin")).toEqual({ params: { q: "Ops", role: ["admin"] } });
    expect(parseMachineFilter("x".repeat(201)).error).toBeTruthy();
  });

  it("refuse what the API would refuse, before sending it", () => {
    for (const bad of ["role:boss", "ready:maybe", "stage:dancing", "colour:red", "talos:", "host:-bad-"]) {
      expect(parseMachineFilter(bad).error, bad).toBeTruthy();
    }
    for (const bad of ["kind:changed", "cluster:Prod", "path:a path:b", "cluster:a cluster:b"]) {
      expect(parseChangeFilter(bad).error, bad).toBeTruthy();
    }
    expect(parseAuditFilter("outcome:maybe").error).toBeTruthy();
    expect(parseBindingFilter("user:a group:b").error).toBeTruthy();
  });

  it("read labels as key=value", () => {
    expect(parseLabels("env=prod, region=eu team=")).toEqual({ labels: { env: "prod", region: "eu", team: "" } });
    expect("error" in parseLabels("env")).toBe(true);
    expect("error" in parseLabels("-env=prod")).toBe(true);
  });
});

describe("a value of the configuration", () => {
  it("never gives a digest out as a value", () => {
    expect(shownValue(digest(7))).toEqual({ kind: "digest" });
    expect(JSON.stringify(shownValue(digest(7)))).not.toContain("7777");
    expect(shownValue(clear("v1.14.5"))).toEqual({ kind: "clear", text: "v1.14.5" });
    expect(shownValue(undefined)).toEqual({ kind: "unset" });
    // A kind this interface does not know is not shown either.
    expect(shownValue({ kind: "other", text: "x" } as never)).toEqual({ kind: "digest" });
  });
});

describe("the ends of a timeline", () => {
  const at = "2026-11-21T10:00:00Z";
  it("marks where the agent did not watch", () => {
    expect(newestEnd({ name: "a", attachment: { state: "connected", mode: "observe" } })).toBeUndefined();
    expect(newestEnd({ name: "a", attachment: { state: "disconnected", mode: "observe", lastSeenAt: at } })?.title).toBe(
      "No observation since 2026-11-21 10:00 UTC",
    );
    expect(newestEnd({ name: "a", attachment: { state: "pending", mode: "observe" } })?.title).toBe("Not observed yet");
    expect(oldestEnd({ name: "a", attachment: { state: "connected", mode: "observe", attachedAt: at } }).text).toContain("first joined at 2026-11-21 10:00 UTC");
    const silent = (n: number) => Array.from({ length: n }, (_, i) => ({ name: `c${i}`, attachment: { state: "disconnected" as const, mode: "observe" as const } }));
    expect(fleetNewestEnd([], false)).toBeUndefined();
    expect(fleetNewestEnd(silent(1), false)?.title).toBe("No observation from 1 cluster");
    expect(fleetNewestEnd(silent(7), true)?.text).toContain("c0, c1, c2, c3, c4, and more");
  });
});

describe("the forms of attach's Talos change", () => {
  it("names the form of each line, newest first, from the generated inventory", () => {
    const field = "the field `machine.features.kubernetesTalosAPIAccess`";
    const doc = "the document `KubeTalosAPIAccessConfig`";
    const names = (v: string[]) => formsFor(v).map((f) => f.name);
    expect(names(["v1.13.12"])).toEqual([field]);
    // A version without its "v" is the same line.
    expect(names(["1.13.2"])).toEqual(names(["v1.13.12"]));
    // On 1.14 a cluster attached on 1.13 and upgraded still holds the field.
    expect(names(["v1.14.5"])).toEqual([doc, field]);
    expect(names(["1.14.5"])).toEqual([doc, field]);
    expect(names(["v1.13.12", "v1.14.5"])).toEqual([doc, field]);
    expect(names([])).toEqual([doc, field]);
    expect(formsFor(["v1.14.5"]).map((f) => f.attachedOn)).toEqual(["1.14", "1.13"]);
  });
});

describe("the attach inventory", () => {
  it("is generated from the code of minosctl attach, for the lines it supports", () => {
    expect(inventory.generated).toContain("internal/attach/inventory.go");
    expect(inventory.lines.map((l) => l.line)).toEqual(["1.13", "1.14"]);
    expect(inventory.objects[0]?.ref).toBe("Namespace minosd-system");
    for (const o of inventory.objects) {
      expect(Object.keys(removalWords)).toContain(o.removal);
      expect(o.ref && o.by && o.why).toBeTruthy();
    }
  });
  it("gives a cluster the change of its own lines, or of every line when it cannot tell", () => {
    expect(linesFor(["v1.13.12"]).map((l) => l.line)).toEqual(["1.13"]);
    expect(linesFor(["v1.14.5", "v1.14.6"]).map((l) => l.line)).toEqual(["1.14"]);
    expect(linesFor(["v1.13.12", "v1.14.5"]).map((l) => l.line)).toEqual(["1.13", "1.14"]);
    expect(linesFor([]).map((l) => l.line)).toEqual(["1.13", "1.14"]);
    expect(linesFor(["v1.15.0"]).map((l) => l.line)).toEqual(["1.13", "1.14"]);
  });
});

describe("health conditions", () => {
  it("read as Holds, Not met or Failing", () => {
    expect(conditionWord("true", "unhealthy").word).toBe("Holds");
    expect(conditionWord("false", "degraded").word).toBe("Not met");
    expect(conditionWord("false", "unhealthy").word).toBe("Failing");
    expect(conditionWord("unknown", "healthy").word).toBe("Unknown");
  });
});
