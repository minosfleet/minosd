import { describe, expect, it } from "vitest";

import { IntentNotComparedReason, IntentRefusalReason, type Cluster, type IntentReport } from "../api/gen/minosd.schemas";
import { fleetIssues, issuesOf } from "./attention";
import { cannotCompare, whyNot } from "./cannotCompare";
import { ago, minorLine, utc, utcInstant } from "./format";
import { setStreamLost } from "./stream";
import { agentTone, lastKnown, modeWord, viewState } from "./tone";
import { blocked } from "./applyStart";
import { clusterState } from "../ui/clusterCells";
import { movedFields, movedFor, movedText, reasonWords } from "./intent";
import { parseClusterFilter } from "./query";

describe("parseClusterFilter", () => {
  it("turns words into the API's query parameters", () => {
    expect(parseClusterFilter("name:prod-eu-core health:degraded health:unhealthy agent:connected mode:manage talos:v1.14.5 env=prod label:team")).toEqual({
      params: {
        name: ["prod-eu-core"],
        health: ["degraded", "unhealthy"],
        attachmentState: ["connected"],
        mode: ["manage"],
        talosVersion: ["v1.14.5"],
        label: "env=prod,team",
      },
    });
    expect(parseClusterFilter("   ")).toEqual({ params: {} });
  });

  it("sends the bare words together as the search q, beside the other filters", () => {
    expect(parseClusterFilter("13")).toEqual({ params: { q: "13" } });
    expect(parseClusterFilter("  Stand   13 health:degraded ")).toEqual({ params: { q: "Stand 13", health: ["degraded"] } });
    expect(parseClusterFilter("Köln =x")).toEqual({ params: { q: "Köln =x" } });
    expect(parseClusterFilter("a".repeat(200))).toEqual({ params: { q: "a".repeat(200) } });
    expect(parseClusterFilter(`${"a".repeat(100)} ${"b".repeat(100)}`).error).toBeTruthy();
  });

  it("refuses what the API would refuse, before sending it", () => {
    for (const bad of ["health:sick", "agent:gone", "mode:own", "colour:red", "name:Prod", "talos:", "label:=x"]) {
      expect(parseClusterFilter(bad).error, bad).toBeTruthy();
    }
  });
});

describe("ago", () => {
  const now = Date.parse("2026-11-22T12:00:00Z");
  it("says how long ago in at most two units", () => {
    expect(ago("2026-11-22T11:59:18Z", now)).toBe("42s");
    expect(ago("2026-11-22T11:43:00Z", now)).toBe("17m");
    expect(ago("2026-11-22T08:48:00Z", now)).toBe("3h 12m");
    expect(ago("2026-11-20T08:00:00Z", now)).toBe("2d 4h");
    expect(ago("2026-11-23T00:00:00Z", now)).toBe("0s");
    expect(ago(undefined, now)).toBe("—");
  });
  it("names the minor line of a version", () => {
    expect(minorLine("v1.14.5")).toBe("v1.14");
    expect(minorLine("1.13.0-alpha.1")).toBe("1.13");
  });
});

function cluster(name: string, over: Partial<Cluster> = {}, observed: Partial<NonNullable<Cluster["observed"]>> | null = {}): Cluster {
  return {
    id: `cl-${name}`,
    name,
    createdAt: "2026-11-01T00:00:00Z",
    etag: "1",
    leadBy: "hub",
    attachment: { state: "connected", mode: "observe" },
    ...(observed === null
      ? {}
      : {
          observed: {
            observedAt: "2026-11-22T00:00:00Z",
            talosVersions: ["v1.14.5"],
            health: "healthy",
            machines: { total: 3, controlPlane: 3, worker: 0, ready: 3 },
            ...observed,
          },
        }),
    ...over,
  };
}

describe("issues", () => {
  it("finds nothing in a healthy cluster", () => {
    expect(issuesOf(cluster("ok"))).toEqual([]);
  });

  it("does not say of an unhealthy cluster that minosd changes nothing: it may be in the manage mode", () => {
    const [i] = issuesOf(cluster("m", { attachment: { state: "connected", mode: "manage" } }, { health: "unhealthy" }));
    expect(i?.sentence).toBe("The agent reports failing health conditions.");
  });

  it("names every kind, most severe first", () => {
    const kinds = issuesOf(
      cluster("bad", { attachment: { state: "disconnected", mode: "observe" } }, {
        health: "unhealthy",
        talosVersions: ["v1.13.12", "v1.14.5"],
        machines: { total: 5, controlPlane: 3, worker: 2, ready: 4 },
        talosAPIAccessOff: true,
      }),
    ).map((i) => i.kind);
    expect(kinds).toEqual(["agent-offline", "unhealthy", "not-ready", "mixed-versions", "talos-access-off"]);
  });

  it("says a version older than the hub's last upgrade, with the upgrade and where to fix it", () => {
    const issues = issuesOf(
      cluster("back", {}, {
        behind: [
          {
            kind: "kubernetes",
            expected: "v1.37.3",
            older: ["v1.37.1"],
            requestId: "up-1",
            endedAt: "2026-12-16T15:42:00Z",
            requestedBy: { kind: "user", id: "us-1", name: "demo@minosd.test" },
          },
        ],
      }),
    );
    expect(issues.map((i) => i.kind)).toEqual(["went-back"]);
    const i = issues[0]!;
    expect(i.tone).toBe("crit");
    expect(i.title).toBe("Kubernetes went back");
    expect(i.detail).toBe("v1.37.3 → v1.37.1, not through this hub");
    expect(i.sentence).toContain("by demo@minosd.test");
    expect(i.next).toBe("Set v1.37.3 where you keep the configuration, or upgrade again from Upgrades.");
    expect(i.to?.path).toBe("/clusters/cl-back/upgrades");
  });

  it("gives every issue a sentence, a next step and commands of the standard tools", () => {
    const all = [
      ...issuesOf(cluster("p", { attachment: { state: "pending", mode: "observe" } }, null)),
      ...issuesOf(cluster("d", {}, { health: "degraded" })),
      ...issuesOf(cluster("b", { attachment: { state: "disconnected", mode: "observe" } }, { health: "unhealthy", talosVersions: ["a", "b"], machines: { total: 2, controlPlane: 1, worker: 1, ready: 1 }, talosAPIAccessOff: true })),
    ];
    expect(new Set(all.map((i) => i.kind)).size).toBe(7);
    for (const i of all) {
      expect(i.sentence).toMatch(/\.$/);
      expect(i.next).toMatch(/\.$/);
      expect(i.commands.length).toBeGreaterThan(0);
      for (const c of i.commands) {
        expect(c).toMatch(/^(talosctl|kubectl) /);
      }
    }
  });

  it("says a silent agent before it is offline", () => {
    const stale = issuesOf(cluster("s", { attachment: { state: "stale", mode: "observe" } }));
    expect(stale.map((i) => `${i.kind}:${i.tone}`)).toEqual(["agent-silent:warn"]);
    expect(stale[0]?.commands).toEqual(["kubectl -n minosd-system get deployments,pods"]);
    expect(issuesOf(cluster("d", { attachment: { state: "disconnected", mode: "observe" } })).map((i) => i.kind)).toEqual(["agent-offline"]);
  });

  it("orders a fleet by severity, then by name", () => {
    const issues = fleetIssues([
      cluster("b", { attachment: { state: "pending", mode: "observe" } }, null),
      cluster("a", {}, { health: "degraded" }),
      cluster("c", { attachment: { state: "disconnected", mode: "observe" } }),
    ]);
    expect(issues.map((i) => `${i.cluster.name}:${i.kind}`)).toEqual(["c:agent-offline", "a:degraded", "b:waiting"]);
  });
});

// The review: a cluster whose intent was invalid on both its machines, or
// differed, and a fleet overview that said "Nothing needs attention".
describe("the configuration in Needs attention", () => {
  const counts = (c: Partial<{ matches: number; differs: number; absent: number; invalid: number; notCompared: number; cannotCompare: number; notImported: number; changedOnMachine: number; version: number }>) => ({
    intent: { matches: 0, differs: 0, absent: 0, invalid: 0, notCompared: 0, cannotCompare: 0, notImported: 0, changedOnMachine: 0, version: 7, ...c },
  });
  it("raises a healthy cluster whose intent is invalid on its nodes, before warnings and after unhealthy clusters", () => {
    const issues = fleetIssues([
      cluster("a", {}, { health: "degraded" }),
      cluster("q", {}, counts({ invalid: 2, differs: 1 })),
      cluster("z", {}, { health: "unhealthy" }),
    ]);
    expect(issues.map((i) => `${i.cluster.name}:${i.kind}:${i.tone}`)).toEqual(["z:unhealthy:crit", "q:intent:crit", "a:degraded:warn"]);
    expect(issues[1]?.title).toBe("Configuration invalid");
    expect(issues[1]?.detail).toBe("the intent cannot be taken on 2 nodes");
    expect(issues[1]?.to?.path).toBe("/clusters/cl-q/intent");
  });
  it("warns of machines changed outside minosd, and only notes a version nobody applied yet", () => {
    const [i] = issuesOf(cluster("q", {}, counts({ differs: 1, matches: 1, changedOnMachine: 1 })));
    expect([i?.kind, i?.tone, i?.title, i?.detail, i?.to?.text]).toEqual(["intent", "warn", "Configuration out of sync", "1 machine out of sync", "View diff"]);
    const [w] = issuesOf(cluster("q", {}, counts({ differs: 1, matches: 1 })));
    expect([w?.kind, w?.tone, w?.title, w?.detail, w?.to?.text]).toEqual(["intent", "acc", "New version not applied", "Version 7", "Review changes"]);
    expect(issuesOf(cluster("q", { leadBy: "external" }, counts({ differs: 1 })))[0]?.detail).toBe("Version 7, from Git");
  });
  it("notes an upgrade the description asks for, after what is wrong", () => {
    const requestedUpgrades = [{ kind: "kubernetes" as const, fromVersion: "v1.36.8", toVersion: "v1.37.2", file: "cluster.yaml", savedAt: "2026-12-01T00:00:00Z" }];
    const issues = issuesOf(cluster("q", { leadBy: "external" }, { requestedUpgrades, health: "degraded" }));
    expect(issues.map((i) => [i.kind, i.tone, i.title])).toEqual([
      ["degraded", "warn", issues[0]?.title],
      ["upgrade-requested", "acc", "Kubernetes upgrade requested"],
    ]);
    expect([issues[1]?.detail, issues[1]?.to?.path]).toEqual(["v1.36.8 → v1.37.2, from Git", "/clusters/cl-q/upgrades"]);
  });
  it("raises a machine not in the configuration, beside a difference", () => {
    const issues = issuesOf(cluster("q", {}, counts({ differs: 1, notImported: 1 })));
    expect(issues.map((i) => i.title)).toEqual(["Not in the configuration", "New version not applied"]);
    expect(issues[0]?.detail).toBe("1 machine not in the configuration");
    expect(issues[0]?.sentence).toBe("1 machine is not in the cluster's configuration: Apply leaves it until imported.");
  });
  it("counts a node on which a declared path is absent with the nodes that differ", () => {
    expect(issuesOf(cluster("a", {}, counts({ matches: 2, absent: 1 }))).map((i) => [i.kind, i.sentence])).toEqual([["intent", "Version 7 would change 1 machine."]]);
    expect(issuesOf(cluster("b", {}, counts({ differs: 1, absent: 2 }))).map((i) => i.sentence)).toEqual(["Version 7 would change 3 machines."]);
  });

  it("raises machines that cannot be compared, for which waiting does not help", () => {
    const [i] = issuesOf(cluster("q", {}, counts({ matches: 1, notCompared: 3, cannotCompare: 2 })));
    expect([i?.kind, i?.tone, i?.title, i?.detail]).toEqual(["intent", "warn", "Cannot be compared", "2 machines cannot be compared with the configuration"]);
  });
  it("raises nothing where every node matches, none is compared yet, or the cluster is detached", () => {
    expect(issuesOf(cluster("m", {}, counts({ matches: 2 })))).toEqual([]);
    expect(issuesOf(cluster("n", {}, counts({ notCompared: 2 })))).toEqual([]);
    expect(issuesOf(cluster("d", { attachment: { state: "detached", mode: "observe" } }, counts({ invalid: 2 })))).toEqual([]);
  });
});

describe("moved fields", () => {
  const at = (p: string) => `the patched configuration fails Talos validation at ${p}`;
  it("names the move from the agent's message on the line that made it, never before", () => {
    expect(movedFor(at("machine.nodeTaints"), "v1.14.5")).toEqual({ field: movedFields[2], line: "1.14" });
    expect(movedFor(at("machine.kubelet.nodeIP.validSubnets"), "v1.15.0")?.field.to).toBe("nodeIP");
    expect(movedFor(at("machine.nodeLabels"), "v1.13.12")).toBeUndefined();
    expect(movedFor(at("machine.nodeLabelsX"), "v1.14.5")).toBeUndefined();
    expect(movedFor("the patched configuration fails Talos validation", "v1.14.5")).toBeUndefined();
    expect(movedFor(at("machine.nodeLabels"), undefined)).toBeUndefined();
  });

  it("writes the owner's block as the new document, only under the field's own parents", () => {
    const nodeIP = movedFields.find((f) => f.to === "nodeIP")!;
    const text = "machine:\n  kubelet:\n    nodeIP:\n      validSubnets:\n        - 10.0.0.0/8\n  network: {}\n";
    expect(movedText(text, nodeIP)).toBe("apiVersion: v1alpha1\nkind: KubeNodeConfig\nnodeIP:\n  validSubnets:\n    - 10.0.0.0/8");
    expect(movedText("machine:\n  nodeIP:\n    x: y\n", nodeIP)).toBeUndefined();
    expect(movedText("machine:\n  nodeTaints: {a: b:NoSchedule}\n", movedFields[2]!)).toBe("apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints: {a: b:NoSchedule}");
    expect(movedText("---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n", movedFields[0]!)).toBeUndefined();
  });
});

describe("a moved field's block with comments in it", () => {
  const labels = movedFields[0]!;
  const doc = (body: string) => `apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n${body}`;
  it("goes on past a comment written at the start of a line, and keeps the comment", () => {
    expect(movedText("machine:\n  nodeLabels:\n    rack: r1\n# asked by the network team\n    zone: z2\n", labels)).toBe(doc("  rack: r1\n  # asked by the network team\n  zone: z2"));
    expect(movedText("machine:\n  nodeLabels:\n  # both of the lab\n    rack: r1\n", labels)).toBe(doc("  # both of the lab\n  rack: r1"));
  });
  it("leaves out a comment that belongs to what follows the block", () => {
    expect(movedText("machine:\n  nodeLabels:\n    rack: r1\n  # the nameservers\n  network: {}\n", labels)).toBe(doc("  rack: r1"));
  });
});

describe("a lost live stream", () => {
  it("shows a connected cluster as last known, grey, until the stream is open again", () => {
    const now = Date.parse("2026-12-13T12:00:00Z");
    expect(lastKnown("connected", "2026-12-13T11:59:20Z", now)).toBeUndefined();
    expect(agentTone("connected")).toBe("ok");
    setStreamLost(now - 5000);
    try {
      expect(lastKnown("connected", "2026-12-13T11:59:20Z", now)).toBe("last known, 40s ago");
      expect(agentTone("connected")).toBe("off");
      expect(agentTone("disconnected")).toBe("crit");
    } finally {
      setStreamLost(undefined);
    }
    expect(lastKnown("connected", "2026-12-13T11:59:20Z", now)).toBeUndefined();
  });
});

describe("utc", () => {
  // One instant written with three offsets reads the same everywhere.
  it("converts any offset to UTC", () => {
    for (const iso of ["2026-12-13T18:41:02Z", "2026-12-13T20:41:02.382793+02:00", "2026-12-13T11:41:02-07:00"]) {
      expect(utc(iso)).toBe("2026-12-13 18:41 UTC");
    }
  });
  it("crosses midnight to the UTC day", () => {
    expect(utc("2026-12-13T23:30:00-07:00")).toBe("2026-12-14 06:30 UTC");
    expect(utc("2026-12-14T01:15:00+02:00")).toBe("2026-12-13 23:15 UTC");
  });
  it("leaves a text that is not an instant as it is", () => {
    expect(utcInstant("soon")).toBe("soon");
  });
});

describe("an agent that cannot read its cluster", () => {
  const now = Date.parse("2026-11-22T12:00:00Z");
  const blind = (state: "connected" | "stale" | "disconnected", reason = "noMachinesListed") =>
    cluster("b", { attachment: { state, mode: "manage", lastSeenAt: "2026-11-22T11:50:00Z", readFailure: { reason: reason as never, since: "2026-11-22T11:51:00Z" } } });

  it("is its own state, raised with a next step for its reason, never as offline", () => {
    const c = blind("connected");
    expect(clusterState(c)).toEqual({ tone: "crit", word: "Cannot read" });
    const issues = issuesOf(c);
    expect(issues.map((i) => i.kind)).toEqual(["cannot-read"]);
    expect(issues[0]?.detail).toBe("Talos does not answer the agent, or lists no machine");
    expect(issues[0]?.commands).toContain("talosctl get networkruleconfigs");
    expect(issuesOf(blind("stale")).map((i) => i.kind)).toEqual(["cannot-read"]);
    // Talos holds no API server's address: the cluster endpoint.
    const ep = issuesOf(blind("connected", "noAPIServerAddresses"))[0];
    expect(ep?.detail).toBe("Talos holds no API server address, and the Nodes gave no list");
    // The Nodes right is checked first, then the endpoint.
    expect(ep?.commands?.indexOf("kubectl get clusterrolebinding minosd-agent-nodes")).toBeLessThan(ep?.commands?.indexOf("talosctl -n CONTROL_PLANE_IP get endpoints kube-apiserver") ?? -1);
    expect(ep?.next).toMatch(/^Check the agent's right to list the Nodes/);
    // A reason this build does not know is a failed read.
    expect(issuesOf(blind("connected", "somethingNew"))[0]?.detail).toBe("every read of the cluster fails");
  });

  it("shows what the agent last sent as last known", () => {
    const c = blind("connected");
    expect(viewState(c.attachment)).toBe("cannotRead");
    expect(lastKnown(viewState(c.attachment), c.attachment.lastSeenAt, now)).toBe("last known, 10m ago");
    expect(viewState({ state: "connected" })).toBe("connected");
  });

  it("offers no apply: the agent can neither compare nor apply", () => {
    expect(blocked(cluster("a", { apply: "onRequest", attachment: { state: "connected", mode: "manage" } }), true)).toBe("");
    expect(blocked({ ...blind("connected"), apply: "onRequest" }, true)).toBe("The agent cannot read the cluster: nothing can be applied until it reads again.");
    expect(blocked({ ...blind("disconnected"), apply: "onRequest" }, true)).toBe("");
  });

  it("is offline when the agent went silent after its word", () => {
    const c = blind("disconnected");
    expect(clusterState(c).word).toBe("Agent offline");
    expect(issuesOf(c).map((i) => i.kind)).toEqual(["agent-offline"]);
  });
});

describe("reasonWords", () => {
  it("tells a document of its header alone from a text with no document", () => {
    expect(reasonWords("headerOnly")).toBe("A document of its header alone names no field, so it could not be compared. Give it one, with its usual value if need be (for a kernel module, parameters: []).");
    expect(reasonWords("empty")).toBe("No document, only comments or blank lines.");
  });

  it("has words for every reason the hub gives, never its code", () => {
    for (const r of Object.values(IntentRefusalReason)) {
      expect(reasonWords(r), r).not.toContain(`(${r})`);
    }
    expect(reasonWords("identityValue")).toContain("it stays on the machines as it is");
  });

  it("does not call a mistyped field of settings YAML the hub does not take", () => {
    expect(reasonWords("unknownField")).toBe("Talos has no field of this name here.");
    expect(reasonWords("invalidValue")).toBe("Talos cannot read this value as the field's.");
  });
});

describe("the agent's mode in a word", () => {
  it("is the hub's own word for a mode this console does not know, never Observe", () => {
    expect(["manage", "observe", "strict"].map(modeWord)).toEqual(["Manage", "Observe", "strict"]);
  });
});

describe("a machine that cannot be compared", () => {
  const at = Date.parse("2026-12-23T10:00:00Z");
  const r = (reason: string, since: string, comparison = "none") => ({ comparison, notCompared: { reason, since } }) as unknown as IntentReport;
  it("is one for which waiting does not help, as the hub counts it", () => {
    const now = "2026-12-23T10:00:00Z", long = "2026-12-23T09:50:00Z", less = "2026-12-23T09:50:01Z";
    for (const x of ["notJudged", "tooLarge", "intentRefused", "reportRefused", "secretElsewhere", "ofALaterHub"]) {
      expect(cannotCompare(r(x, now), at), x).toBe(true);
    }
    for (const x of ["notRead", "notSaid"]) {
      expect([cannotCompare(r(x, long), at), cannotCompare(r(x, less), at)], x).toEqual([true, false]);
    }
    expect(cannotCompare(r("nothingReaches", long), at)).toBe(false);
    expect(cannotCompare(r("tooLarge", long, "current"), at)).toBe(false);
    expect(cannotCompare(undefined, at)).toBe(false);
  });
  it("has words for every reason of the contract but the one with nothing to do, and names a later one", () => {
    for (const x of Object.values(IntentNotComparedReason).filter((v) => v !== "nothingReaches")) {
      expect(whyNot(x).what, x).not.toContain("does not know");
    }
    expect(whyNot("ofALaterHub").what).toContain("(ofALaterHub)");
  });
});
