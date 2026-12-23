import { describe, expect, it } from "vitest";
import { RELEASES, agentsLine, attachLine, lineSteps, runStopped } from "./attachline";

const URL_ = ["https:", "", "hub.example:8443", "attach", "minosd_attach_x"].join("/");
const PIN = `sha256//${"q".repeat(43)}=`;

describe("the attach line", () => {
  it("takes the script from the hub's release and pins the hub", () => {
    expect(attachLine({ url: URL_, trust: { publiclyTrusted: false, pin: PIN }, version: "v0.2.0-alpha.16" })).toEqual({
      lines: [`sh -c "$(curl -fsSL ${RELEASES}/v0.2.0-alpha.16/attach.sh)" \\`, `  attach '${URL_}' --pin '${PIN}'`],
      fromHub: false,
    });
  });

  it("takes the hub's own script, pinned, from a hub that runs no release", () => {
    for (const version of [undefined, "", "dev", "v0.2.0-alpha.15-12-gabcdef0", "v0.2.0-alpha.16; rm -rf /"]) {
      const l = attachLine({ url: URL_, trust: { publiclyTrusted: false, pin: PIN }, version });
      expect(l.fromHub).toBe(true);
      expect(l.lines[0]).toBe(`sh -c "$(curl -fsSL --pinnedpubkey '${PIN}' -k ${new URL(URL_).origin}/attach.sh)" \\`);
    }
  });

  it("pins nothing where the hub is publicly trusted", () => {
    const l = attachLine({ url: URL_, trust: { publiclyTrusted: true }, version: "v1.0.0" });
    expect(l.lines.join("\n")).not.toContain("pin");
    expect(attachLine({ url: URL_, trust: { publiclyTrusted: true } }).lines[0]).toBe(`sh -c "$(curl -fsSL ${new URL(URL_).origin}/attach.sh)" \\`);
  });

  it("gives no line without a pin or public trust, or for a link it cannot carry", () => {
    expect(attachLine({ url: URL_, trust: { publiclyTrusted: false }, version: "v1.0.0" }).lines).toEqual([]);
    expect(attachLine({ url: URL_, trust: { publiclyTrusted: false, pin: "sha256//short" }, version: "v1.0.0" }).lines).toEqual([]);
    expect(attachLine({ url: ["http:", "", "hub.example", "attach", "x"].join("/"), trust: { publiclyTrusted: true }, version: "v1.0.0" }).lines).toEqual([]);
  });
});

describe("the line on the agents' address", () => {
  const LINK = ["https:", "", "link.example:8443", "attach", "minosd_attach_x"].join("/");
  const SUM = "0123456789abcdef".repeat(4);
  const SCRIPT = "fedcba9876543210".repeat(4);
  const via = { secretUrl: LINK, caSha256: SUM, scriptSha256: SCRIPT };

  it("takes the release's script and trusts the address by the link CA's sum", () => {
    const l = agentsLine({ via, version: "v0.2.0-alpha.19" });
    expect(l.fromHub).toBe(false);
    expect(l.lines).toEqual([`sh -c "$(curl -fsSL ${RELEASES}/v0.2.0-alpha.19/attach.sh)" \\`, `  attach '${LINK}' --ca-sha256 ${SUM}`]);
    expect(l.lines.join("\n")).not.toContain("pin");
  });

  it("offers a form that needs nothing but that address, and runs the hub's script only when both sums match", () => {
    const text = agentsLine({ via, version: "v0.2.0-alpha.19" }).offline.join("\n");
    expect(text).toContain(`curl -fsSk -o "$d/link-ca.pem" 'https://link.example:8443/link-ca.pem' && minosd_sum "$d/link-ca.pem" ${SUM}`);
    expect(text).toContain(`-o "$d/attach.sh" 'https://link.example:8443/attach.sh' && minosd_sum "$d/attach.sh" ${SCRIPT}`);
    expect(text.indexOf(`minosd_sum "$d/link-ca.pem"`)).toBeLessThan(text.indexOf("/attach.sh"));
    expect(text.indexOf(`minosd_sum "$d/attach.sh"`)).toBeLessThan(text.indexOf(`sh "$d/attach.sh"`));
    expect(text.endsWith(`  sh "$d/attach.sh" '${LINK}' --ca-sha256 ${SUM}`)).toBe(true);
    expect(text).not.toContain('sh -c "$(curl');
  });

  it("gives that form as the line for a hub that runs no release", () => {
    const l = agentsLine({ via, version: "dev" });
    expect(l.fromHub).toBe(true);
    expect(l.lines.join("\n")).toContain("link-ca.pem");
    expect(l.offline).toEqual([]);
  });

  it("gives no line for a sum or a link it cannot carry", () => {
    expect(agentsLine({ via: { ...via, caSha256: SUM.toUpperCase() }, version: "v1.0.0" }).lines).toEqual([]);
    expect(agentsLine({ via: { ...via, caSha256: `${SUM} ; rm` }, version: "v1.0.0" }).lines).toEqual([]);
    expect(agentsLine({ via: { ...via, scriptSha256: "x" }, version: "v1.0.0" }).lines).toEqual([]);
    expect(agentsLine({ via: { ...via, secretUrl: ["http:", "", "link.example", "attach", "x"].join("/") }, version: "v1.0.0" }).lines).toEqual([]);
  });
});

describe("the six steps", () => {
  const titles = (s: ReturnType<typeof lineSteps>) => s.map((x) => `${x.title}:${x.done ? "done" : "-"}`);

  it("ticks nothing before the run", () => {
    expect(titles(lineSteps({ link: { state: "active" }, cluster: { attachment: { state: "pending" } } as never }))).toEqual([
      "Link claimed by a run:-",
      "Cluster checked:-",
      "Your yes in the terminal:-",
      "Talos access switched on:-",
      "Agent connected:-",
      "Mode, as chosen there:-",
    ]);
  });

  it("ticks what a link fetched by flags lets the hub see, the mode with the agent", () => {
    const s = lineSteps({ link: { state: "used", usedAt: "2026-12-16T00:00:00Z" }, cluster: { attachment: { state: "connected" }, observed: { observedAt: "2026-12-16T00:01:00Z", talosVersions: ["v1.14.7"] } } as never });
    expect(s.every((x) => x.done)).toBe(true);
  });

  it("attached to its record again: the view the last agent left does not tick Talos access, the new agent's report does", () => {
    const at = (observedAt: string) => lineSteps({ link: { state: "used", usedAt: "2026-12-16T00:00:00Z" }, cluster: { attachment: { state: "connected" }, observed: { observedAt, talosVersions: ["v1.14.7"] } } as never });
    expect(at("2026-12-15T09:00:00Z").filter((x) => !x.done).map((x) => x.title)).toEqual(["Talos access switched on"]);
    expect(at("2026-12-16T00:00:20Z").every((x) => x.done)).toBe(true);
  });

  it("waits for the run's mode when the run claimed the link", () => {
    const s = lineSteps({ link: { state: "used", claimedAt: "2026-12-16T00:00:00Z" }, cluster: { attachment: { state: "connected" }, observed: { observedAt: "2026-12-16T00:01:00Z", talosVersions: ["v1.14.7"] } } as never });
    expect(s.at(-1)?.done).toBe(false);
  });

  it("knows a stop only before the mode", () => {
    expect(runStopped({ progress: [{ step: "stopped", at: "x" }] })).toBe(true);
    expect(runStopped({ progress: [{ step: "modeSet", at: "x" }, { step: "stopped", at: "x" }] })).toBe(false);
    expect(runStopped({ progress: [] })).toBe(false);
  });
});
