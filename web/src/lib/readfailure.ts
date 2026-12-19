// What the console says of an agent that talks to the hub and cannot read
// its cluster, by the reason the agent gave (the API's open enum: a reason
// this build does not know is told as a failed read).

import type { ReadFailureReason } from "../api/gen/minosd.schemas";

type Words = { what: string; next: string; commands: string[] };

const logs = "kubectl -n minosd-system logs deploy/minosd-agent --tail 50";

const failed: Words = {
  what: "every read of the cluster fails",
  next: "Read the agent's log for the failure.",
  commands: [logs],
};

const words: Record<string, Words> = {
  talosUnreachable: {
    what: "the agent cannot open its connection to Talos",
    next: "Check that the cluster still lets the agent's pod reach Talos: kubernetesTalosAPIAccess, its roles and namespace.",
    commands: [logs, "talosctl get machineconfig -o yaml | grep -A6 kubernetesTalosAPIAccess"],
  },
  noMachinesListed: {
    what: "Talos does not answer the agent, or lists no machine",
    next: "Check that nothing blocks the agent's pod from Talos on port 50000, and that Talos lists the machines.",
    commands: [logs, "talosctl get networkruleconfigs", "talosctl get members"],
  },
  noDigestKey: {
    what: "the agent has no digest key",
    next: "Check the agent's Secrets in the minosd-system namespace.",
    commands: [logs, "kubectl -n minosd-system get secrets"],
  },
  readFailed: failed,
  noAPIServerAddresses: {
    what: "Talos on the control planes cannot reach the cluster endpoint",
    next: "Talos holds no address of an API server, so the agent cannot tell the control planes. Check that the control planes resolve the cluster endpoint to an address that answers; with split DNS, a StaticHostConfig with the internal address fixes it.",
    commands: [logs, "talosctl -n CONTROL_PLANE_IP get endpoints kube-apiserver", "talosctl -n CONTROL_PLANE_IP get resolvers"],
  },
};

/** The words for a reason; a reason this build does not know is a failed read. */
export function readFailureWords(reason: ReadFailureReason | string): Words {
  return words[reason] ?? failed;
}
