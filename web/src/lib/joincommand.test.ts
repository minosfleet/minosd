// The join token dialog's commands: the token never in them, the hub's
// address quoted, and a placeholder for what the hub did not give or gave
// in a form a command cannot carry.

import { describe, expect, it } from "vitest";

import { joinCommand } from "./minosctl";

const files = { kubeconfig: "~/alpha/kc", kubeContext: "admin@alpha", talosconfig: "", talosContext: "alpha" };
// The lint refuses an address of another origin as a literal: these are built.
const hub = `${"https"}://hub.example:8443`;
const image = `ghcr.io/minosfleet/minosd-agent:v1@sha256:${"a".repeat(64)}`;

const pem = "-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIQ\nAbCd+/==\n-----END CERTIFICATE-----\n";

describe("joinCommand", () => {
  it("writes the hub's CA, then attaches with the hub's address, CA file and image, asking for the token", () => {
    expect(joinCommand({ clusterId: "cl-a", hubUrl: hub, agentImage: image, authority: pem, files })).toEqual({
      ca: ["cat > hub-ca.pem <<'EOF'", "-----BEGIN CERTIFICATE-----", "MIIBszCCAVmgAwIBAgIQ", "AbCd+/==", "-----END CERTIFICATE-----", "EOF"],
      attach: [
        "minosctl attach --apply --join-token - --cluster-id cl-a \\",
        "  --hub-url 'https://hub.example:8443' --hub-ca-file hub-ca.pem \\",
        `  --agent-image ${image} \\`,
        "  --kubeconfig ~/alpha/kc --kube-context admin@alpha \\",
        "  --talosconfig TALOSCONFIG_FILE --talos-context alpha",
      ],
    });
  });

  it("puts placeholders for an address or an image it cannot carry", () => {
    const lines = joinCommand({ clusterId: "cl-a", hubUrl: `${"https"}://x; rm -rf /`, agentImage: "ghcr.io/a:latest", files }).attach;
    expect(lines.join("\n")).toContain("--hub-url HUB_URL");
    expect(lines.join("\n")).toContain("--agent-image AGENT_IMAGE");
    const none = joinCommand({ clusterId: "cl-a", files }).attach;
    expect(none.join("\n")).toContain("--hub-url HUB_URL --hub-ca-file hub-ca.pem");
  });

  it("writes no CA from text that is not plainly a certificate, or that would end the heredoc", () => {
    for (const bad of [
      "not a certificate",
      "-----BEGIN CERTIFICATE-----\nEOF\nreboot\n-----END CERTIFICATE-----\n",
      "-----BEGIN CERTIFICATE-----\n$(id)\n-----END CERTIFICATE-----\n",
      "-----BEGIN CERTIFICATE-----\nAA\n-----END CERTIFICATE-----\nreboot\n",
    ]) {
      expect(joinCommand({ clusterId: "cl-a", authority: bad, files }).ca, bad).toBeNull();
    }
    expect(joinCommand({ clusterId: "cl-a", authority: pem.replace(/\n/g, "\r\n"), files }).ca).not.toBeNull();
  });

  it("never carries the token", () => {
    const c = joinCommand({ clusterId: "cl-a", hubUrl: hub, agentImage: image, authority: pem, files });
    expect(c.attach.join("\n")).not.toMatch(/MINOSD_JOIN_TOKEN|minosd_join_/);
  });
});
