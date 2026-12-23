// The commands of the wizards, composed from what the API gives, and the
// state each wizard shows.

import { afterEach, describe, expect, it } from "vitest";

import data from "./attach-inventory.gen.json";
import { defaultLine, NS, shellQuote } from "./attachcmds";
import { addState, countdown, NO_AGENT_AFTER_MS, stepsSeen } from "./attachlink";
import { removable, removeState } from "./detachcmds";
import type { Inventory } from "./inventory";
import { attachCommand, detachCommand, keysOf, kubeFlags, LINK_CA_PLACEHOLDER, loadFiles, pathWord, PLACEHOLDERS, saveFiles, withFiles, word, type Files } from "./minosctl";

const inventory = data as Inventory;

const URL = ["https:", "", "hub.example:8443", "attach", "minosd_attach_Xy12Kp9fW3tR7vN0bL5qZ8"].join("/");
const PIN = `sha256//${"q".repeat(43)}=`;
const ID = "cl-0123456789abcdef01234567";
const FILES: Files = { kubeconfig: "~/edge/kubeconfig", kubeContext: "admin@edge", talosconfig: "~/edge/talosconfig", talosContext: "edge" };

describe("the agent's namespace", () => {
  it("is the one of the generated inventory", () => {
    expect(NS).toBe(inventory.namespace);
  });
});

describe("the Talos line", () => {
  it("picks 1.14 first, or the line the cluster reports", () => {
    expect(defaultLine(["1.13", "1.14"])).toBe("1.14");
    expect(defaultLine(["1.13", "1.14"], ["v1.13.12"])).toBe("1.13");
    expect(defaultLine(["1.13", "1.14"], ["v1.13.12", "v1.14.5"])).toBe("1.14");
    expect(defaultLine(["1.13"])).toBe("1.13");
  });
});

/** The flags of a command, each with its value: "--kube-context admin@edge" -> ["--kube-context", "admin@edge"]. */
function flagsOf(lines: string[]): Map<string, string> {
  const words = lines.join("\n").replaceAll(" \\\n", " ").split(/\s+/).filter(Boolean);
  const m = new Map<string, string>();
  for (let i = 0; i < words.length; i++) {
    const w = words[i] ?? "";
    if (w.startsWith("--")) {
      m.set(w, words[i + 1] ?? "");
    }
  }
  return m;
}

describe("minosctl attach, the add wizard's command", () => {
  const pinned = { publiclyTrusted: false, pin: PIN };

  it("asks for the link, and names the pin, the cluster id and both files with their contexts, and nothing else", () => {
    const lines = attachCommand({ url: URL, trust: pinned, clusterId: ID, files: FILES });
    expect(lines).toEqual([
      "minosctl attach --link - \\",
      `  --pin '${PIN}' --cluster-id ${ID} \\`,
      "  --kubeconfig ~/edge/kubeconfig --kube-context admin@edge \\",
      "  --talosconfig ~/edge/talosconfig --talos-context edge",
    ]);
    const f = flagsOf(lines);
    expect([...f.keys()]).toEqual(["--link", "--pin", "--cluster-id", "--kubeconfig", "--kube-context", "--talosconfig", "--talos-context"]);
    // Never a flag that --link refuses, never one that answers the question for the owner.
    for (const no of ["--hub-url", "--join-token", "--join-token-file", "--agent-image", "--talos-line", "--yes", "--context"]) {
      expect(f.has(no), no).toBe(false);
    }
  });

  it("trusts the hub as the link says: no pin where the certificate is publicly trusted, a CA file where no pin is known", () => {
    const pub = flagsOf(attachCommand({ url: URL, trust: { publiclyTrusted: true }, clusterId: ID, files: FILES }));
    expect(pub.has("--pin") || pub.has("--link-ca-file")).toBe(false);
    const none = flagsOf(attachCommand({ url: URL, trust: { publiclyTrusted: false }, clusterId: ID, files: FILES }));
    expect(none.get("--link-ca-file")).toBe(LINK_CA_PLACEHOLDER);
    expect(none.has("--pin")).toBe(false);
    // A pin of another form is not carried into the command.
    const odd = flagsOf(attachCommand({ url: URL, trust: { publiclyTrusted: false, pin: "sha256//x'; reboot" }, clusterId: ID, files: FILES }));
    expect(odd.has("--pin")).toBe(false);
  });

  it("never puts the link on the command line, where history and the list of processes keep it", () => {
    expect(attachCommand({ url: URL, trust: pinned, clusterId: ID, files: FILES }).join("\n")).not.toContain(URL);
  });

  it("is not made from an address a shell would read more into", () => {
    // Written in parts: the interface holds no address of another origin.
    const at = (scheme: string, rest: string) => [scheme, "", "hub", "attach", rest].join("/");
    for (const bad of [at("http:", "x"), at("https:", "x;reboot"), at("https:", "$(id)"), at("https:", "x y"), at("https:", "x'")]) {
      expect(attachCommand({ url: bad, trust: pinned, clusterId: ID, files: FILES }), bad).toEqual([]);
    }
  });

  it("puts a placeholder for every field left empty, never the current context", () => {
    const f = flagsOf(attachCommand({ url: URL, trust: pinned, clusterId: ID, files: { kubeconfig: "", kubeContext: " ", talosconfig: "", talosContext: "" } }));
    expect(f.get("--kubeconfig")).toBe(PLACEHOLDERS.kubeconfig);
    expect(f.get("--kube-context")).toBe(PLACEHOLDERS.kubeContext);
    expect(f.get("--talosconfig")).toBe(PLACEHOLDERS.talosconfig);
    expect(f.get("--talos-context")).toBe(PLACEHOLDERS.talosContext);
  });
});

describe("the fields as shell words", () => {
  it("leaves a plain value as it is and quotes anything a shell would read more into", () => {
    expect(word("admin@edge", "X")).toBe("admin@edge");
    expect(word("my context", "X")).toBe("'my context'");
    expect(word("a;reboot", "X")).toBe("'a;reboot'");
    expect(word("$(id)", "X")).toBe("'$(id)'");
    expect(word("it's", "X")).toBe(shellQuote("it's"));
    expect(word("*", "X")).toBe("'*'");
    expect(word("  ", "X")).toBe("X");
  });

  it("keeps ~/ outside the quotes of a path, so that the shell expands it", () => {
    expect(pathWord("~/edge/kubeconfig", "F")).toBe("~/edge/kubeconfig");
    expect(pathWord("~/my files/kubeconfig", "F")).toBe("~/'my files/kubeconfig'");
    expect(pathWord("/etc/k c", "F")).toBe("'/etc/k c'");
    expect(pathWord("~user/x", "F")).toBe("'~user/x'");
  });

  it("gives the checks the same file and context", () => {
    expect(kubeFlags(FILES)).toBe("--kubeconfig ~/edge/kubeconfig --context admin@edge");
  });
});

describe("minosctl detach, the remove wizard's command", () => {
  it("names the cluster id and both files with their contexts", () => {
    const lines = detachCommand({ clusterId: ID, files: { ...FILES, kubeContext: "admin@my edge" } });
    expect(lines[0]).toBe(`minosctl detach --cluster-id ${ID} \\`);
    const f = flagsOf(lines);
    expect([...f.keys()]).toEqual(["--cluster-id", "--kubeconfig", "--kube-context", "--talosconfig", "--talos-context"]);
    expect(lines.join("\n")).toContain("--kube-context 'admin@my edge' ");
    expect(f.has("--yes")).toBe(false);
  });
});

describe("the fields kept per cluster", () => {
  afterEach(() => localStorage.clear());

  it("start empty, never guessed, and come back as they were typed, for that cluster only", () => {
    expect(loadFiles("cl-a")).toEqual({ kubeconfig: "", kubeContext: "", talosconfig: "", talosContext: "" });
    saveFiles("cl-a", { ...FILES, kubeContext: "ops@alpha" });
    expect(loadFiles("cl-a")).toEqual({ ...FILES, kubeContext: "ops@alpha" });
    expect(loadFiles("cl-b").kubeContext).toBe("");
    // The kube context under the key the cluster's other commands share.
    expect(keysOf("cl-a").kubeContext).toBe("minosd.kubeContext.cl-a");
    expect(localStorage.getItem("minosd.kubeContext.cl-a")).toBe("ops@alpha");
  });

  it("keep a field emptied on purpose empty", () => {
    saveFiles("cl-a", { ...FILES, talosContext: "" });
    expect(loadFiles("cl-a").talosContext).toBe("");
  });
});

describe("the steps the hub sees", () => {
  const used = "2026-11-26T10:00:00Z";
  const pending = { attachment: { state: "pending", mode: "observe" } } as const;
  const usedLink = { state: "used", usedAt: used } as const;

  it("ticks nothing before the link is fetched", () => {
    expect(stepsSeen({ cluster: pending, link: { state: "active" } })).toEqual({ ran: false, talos: false, agent: false, joined: false });
  });
  it("ticks the command once the link is fetched, and the agent once the fetch's join token is used", () => {
    expect(stepsSeen({ cluster: pending, link: usedLink, tokens: [{ state: "active", createdAt: used }] })).toEqual({ ran: true, talos: false, agent: false, joined: false });
    expect(stepsSeen({ cluster: pending, link: usedLink, tokens: [{ state: "used", createdAt: used }] })).toEqual({ ran: true, talos: false, agent: true, joined: false });
    // A join token used before this link was fetched is not this agent's.
    expect(stepsSeen({ cluster: pending, link: usedLink, tokens: [{ state: "used", createdAt: "2026-11-25T10:00:00Z" }] }).agent).toBe(false);
  });
  it("ticks Talos only when the first report carries Talos versions, read through Talos API access", () => {
    const joined = { attachment: { state: "connected", mode: "observe" } } as const;
    expect(stepsSeen({ cluster: joined, link: usedLink })).toEqual({ ran: true, talos: false, agent: true, joined: true });
    const read = { ...joined, observed: { observedAt: used, talosVersions: ["v1.14.5"], health: "healthy" as const, machines: { total: 1, controlPlane: 1, worker: 0, ready: 1 } } };
    expect(stepsSeen({ cluster: read, link: usedLink })).toEqual({ ran: true, talos: true, agent: true, joined: true });
    // The view an earlier agent of the record left is not this agent's.
    expect(stepsSeen({ cluster: { ...read, observed: { ...read.observed, observedAt: "2026-11-25T10:00:00Z" } }, link: usedLink }).talos).toBe(false);
  });
});

describe("the add wizard's state", () => {
  const t0 = Date.parse("2026-11-26T10:00:00Z");
  const pending = { attachment: { state: "pending", mode: "observe" } } as const;
  const link = (state: "active" | "claimed" | "used" | "expired", usedAt?: string) => ({ state, expiresAt: "2026-11-26T11:00:00Z", ...(usedAt ? { usedAt } : {}) });

  it("waits for the fetch while the link is active", () => {
    expect(addState({ cluster: pending, link: link("active"), now: t0 })).toBe("unused");
    // Claimed by a run of the attach line, not fetched.
    expect(addState({ cluster: pending, link: link("claimed"), now: t0 })).toBe("unused");
    expect(addState({ cluster: pending, link: link("claimed"), now: Date.parse("2026-11-26T11:00:00Z") })).toBe("expired");
  });
  it("says expired once the link's time is over, also before the hub's read says so", () => {
    expect(addState({ cluster: pending, link: link("active"), now: Date.parse("2026-11-26T11:00:00Z") })).toBe("expired");
    expect(addState({ cluster: pending, link: link("expired"), now: t0 })).toBe("expired");
  });
  it("waits for the agent after the fetch, and says so plainly after two minutes", () => {
    const used = "2026-11-26T10:00:00Z";
    expect(addState({ cluster: pending, link: link("used", used), now: t0 + NO_AGENT_AFTER_MS - 1 })).toBe("waiting");
    expect(addState({ cluster: pending, link: link("used", used), now: t0 + NO_AGENT_AFTER_MS })).toBe("noAgent");
  });
  it("says refused when the join token the fetch issued expired unused", () => {
    const used = "2026-11-26T10:00:00Z";
    const tokens = [
      { state: "expired", createdAt: used },
      { state: "used", createdAt: "2026-11-25T10:00:00Z" },
    ] as const;
    expect(addState({ cluster: pending, link: link("used", used), tokens: [...tokens], now: t0 + 20 * 60_000 })).toBe("refused");
    expect(addState({ cluster: pending, link: link("used", used), tokens: [{ state: "active", createdAt: used }], now: t0 + 20 * 60_000 })).toBe("noAgent");
  });
  it("is connected once the agent reports, whatever the link says", () => {
    expect(addState({ cluster: { attachment: { state: "connected", mode: "observe" } }, link: link("used", "2026-11-26T10:00:00Z"), now: t0 })).toBe("connected");
    expect(addState({ cluster: { attachment: { state: "stale", mode: "observe" } }, link: undefined, now: t0 })).toBe("connected");
    // A cluster that was detached before is not taken for connected.
    expect(addState({ cluster: { attachment: { state: "detached", mode: "observe" } }, link: link("active"), now: t0 })).toBe("unused");
  });
  it("counts down in hours, minutes and seconds", () => {
    expect(countdown(3_587_000)).toBe("00:59:47");
    expect(countdown(-5)).toBe("00:00:00");
  });
});

describe("the remove wizard's state", () => {
  it("offers removal from the hub without the name typed only after the goodbye", () => {
    expect(removeState("connected")).toBe("waiting");
    expect(removeState("stale")).toBe("waiting");
    expect(removeState("detached")).toBe("detached");
    expect(removeState("disconnected")).toBe("silent");
    expect(removeState("pending")).toBe("pending");
    // Only the goodbye removes without the typed name; a silent agent, and a state this console does not know, never do.
    expect(["connected", "stale", "detached", "disconnected", "pending", "some-future-state"].filter((s) => removable(removeState(s)))).toEqual(["detached"]);
    expect(removeState("some-future-state")).toBe("waiting");
  });
});

describe("a check from a terminal", () => {
  it("names the cluster's files and contexts, never the current context", () => {
    expect(withFiles("talosctl health", FILES)).toBe("talosctl --talosconfig ~/edge/talosconfig --context edge health");
    expect(withFiles("kubectl get nodes -o wide", FILES)).toBe("kubectl --kubeconfig ~/edge/kubeconfig --context admin@edge get nodes -o wide");
    expect(withFiles("talosctl etcd members", { kubeconfig: "", kubeContext: "", talosconfig: "", talosContext: "" })).toBe("talosctl --talosconfig TALOSCONFIG_FILE --context TALOS_CONTEXT etcd members");
    expect(withFiles("minosctl whoami", FILES)).toBe("minosctl whoami");
  });
});
