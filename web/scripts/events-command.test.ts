import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

import { eventsCommand } from "../src/lib/apply.ts";

// The command the console hands out to read why an apply stopped must let
// through every Event the agent writes for a step, as the agent's own code
// writes them: their namespace, their reasons Apply<State> and their
// message. A field selector compares whole values, so a command that
// filtered by reason=Apply would let none through; this fails then.
const file = (path: string) => readFileSync(fileURLToPath(new URL(path, import.meta.url)), "utf8");

/** Whether an Event, as `kubectl get events` lists it, comes through a command: its namespace, field selectors and greps. */
function through(cmd: string, ev: { namespace: string; reason: string; line: string }): boolean {
  const [get = "", ...pipes] = cmd.split("|").map((x) => x.trim());
  if (/(?:-n|--namespace)[ =](\S+)/.exec(get)?.[1] !== ev.namespace) {
    return false;
  }
  for (const [, field, value] of get.matchAll(/--field-selector[ =](\w+)=(\S+)/g)) {
    if (field === "reason" && value !== ev.reason) {
      return false;
    }
  }
  return pipes.every((p) => {
    const g = /^grep (\S+)$/.exec(p);
    return g ? ev.line.includes(g[1] ?? "") : false;
  });
}

describe("the Events command", () => {
  const engine = file("../../internal/agent/apply/engine.go");
  const events = file("../../internal/agent/apply/events.go");

  it("lets through every Event the agent writes for a step", () => {
    const states = [...engine.matchAll(/^\s+\w+\s+State = "(\w+)"/gm)].map((m) => m[1] ?? "");
    expect(states).toEqual(expect.arrayContaining(["pending", "applying", "confirmed", "rolledBack", "refused", "skipped", "failed"]));
    // The reason is "Apply" and the state with its first letter upper-cased.
    expect(events).toMatch(/Reason:\s+"Apply" \+ s\.State\.Title\(\)/);
    expect(engine).toMatch(/strings\.ToUpper\(string\(s\[:1\]\)\) \+ string\(s\[1:\]\)/);
    const namespace = /namespace\s+= "([^"]+)"/.exec(events)?.[1] ?? "";
    const object = /deployment\s+= "([^"]+)"/.exec(events)?.[1] ?? "";
    const message = /msg := "([^"]+)"/.exec(events)?.[1] ?? "";
    expect([namespace, object, message]).toEqual(["minosd-system", "minosd-agent", "minosd-agent apply: machine "]);

    const cmd = eventsCommand("admin@alpha");
    expect(cmd).toContain("--context admin@alpha ");
    for (const st of states) {
      const reason = `Apply${st.charAt(0).toUpperCase()}${st.slice(1)}`;
      const line = `12s   Warning   ${reason}   deployment/${object}   ${message}10.0.0.1: ${st} (intentInvalid)`;
      expect(through(cmd, { namespace, reason, line }), reason).toBe(true);
    }
  });

  it("would refuse the old filter by a reason no Event has", () => {
    expect(through("kubectl -n minosd-system get events --field-selector reason=Apply", { namespace: "minosd-system", reason: "ApplyRefused", line: "minosd-agent apply: machine x: refused" })).toBe(false);
  });

  it("quotes a context that is not a plain name", () => {
    expect(eventsCommand("prod west")).toContain("--context 'prod west' ");
    expect(eventsCommand("a'b; rm -rf /")).toContain(`--context 'a'\\''b; rm -rf /' `);
  });
});
