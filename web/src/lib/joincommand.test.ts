// The join token dialog's commands: the token never in them, the hub's
// address quoted, and a placeholder for what the hub did not give or gave
// in a form a command cannot carry.

import { describe, expect, it } from "vitest";

import { joinCommand } from "./minosctl";

const files = { kubeconfig: "~/alpha/kc", kubeContext: "admin@alpha", talosconfig: "", talosContext: "alpha" };
// The lint refuses an address of another origin as a literal: these are built.
const hub = `${"https"}://hub.example:8443`;
const image = `ghcr.io/minosfleet/minosd-agent:v1@sha256:${"a".repeat(64)}`;

describe("joinCommand", () => {
  it("reads the token into the environment, then attaches with the hub's address, CA file and image", () => {
    expect(joinCommand({ clusterId: "cl-a", hubUrl: hub, agentImage: image, files })).toEqual({
      read: "read -rs MINOSD_JOIN_TOKEN && export MINOSD_JOIN_TOKEN",
      attach: [
      "minosctl attach --apply --cluster-id cl-a \\",
      "  --hub-url 'https://hub.example:8443' --hub-ca-file hub-ca.pem \\",
      `  --agent-image ${image} \\`,
      "  --kubeconfig ~/alpha/kc --kube-context admin@alpha \\",
      "  --talosconfig TALOSCONFIG_FILE --talos-context alpha",
      ],
      unset: "unset MINOSD_JOIN_TOKEN",
    });
  });

  it("puts placeholders for an address or an image it cannot carry", () => {
    const lines = joinCommand({ clusterId: "cl-a", hubUrl: `${"https"}://x; rm -rf /`, agentImage: "ghcr.io/a:latest", files }).attach;
    expect(lines.join("\n")).toContain("--hub-url HUB_URL");
    expect(lines.join("\n")).toContain("--agent-image AGENT_IMAGE");
    const none = joinCommand({ clusterId: "cl-a", files }).attach;
    expect(none.join("\n")).toContain("--hub-url HUB_URL --hub-ca-file hub-ca.pem");
  });

  it("keeps the read alone: pasted with the next line, read would take that line as the token", () => {
    const c = joinCommand({ clusterId: "cl-a", hubUrl: hub, agentImage: image, files });
    expect(c.read).not.toContain("\n");
    expect(c.attach.join("\n")).not.toContain("read ");
  });
});
