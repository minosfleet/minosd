// What the console says of an agent that talks to the hub and cannot read
// its cluster, by the reason the agent gave (the API's open enum: a reason
// this build does not know is told as a failed read).

import type { ReadFailureReason } from "../api/gen/minosd.schemas";

type Words = { what: string; next: string; commands: string[] };

const logs = "kubectl -n minosd-system logs deploy/minosd-agent --tail 50";

const failed: Words = {
  what: "all reads are failing",
  next: "Check the agent log.",
  commands: [logs],
};

const words: Record<string, Words> = {
  talosUnreachable: {
    what: "can't connect to the Talos API",
    next: "Check the roles and namespaces in kubernetesTalosAPIAccess.",
    commands: [logs, "talosctl get machineconfig -o yaml | grep -A6 kubernetesTalosAPIAccess"],
  },
  noMachinesListed: {
    what: "no machines found through the Talos API",
    next: "Check that port 50000 is reachable from the agent pod and that Talos lists members.",
    commands: [logs, "talosctl get networkruleconfigs", "talosctl get members"],
  },
  noDigestKey: {
    what: "the agent's digest key is missing",
    next: "Check the agent's Secrets in the minosd-system namespace.",
    commands: [logs, "kubectl -n minosd-system get secrets"],
  },
  readFailed: failed,
  noAPIServerAddresses: {
    what: "no API server address found in Talos or in the Node list",
    next: "Check the agent's permission to list Nodes and that control planes reach the cluster endpoint.",
    commands: ["kubectl get clusterrolebinding minosd-agent-nodes", "talosctl -n CONTROL_PLANE_IP get endpoints kube-apiserver"],
  },
};

/** The words for a reason; a reason this build does not know is a failed read. */
export function readFailureWords(reason: ReadFailureReason | string): Words {
  return words[reason] ?? failed;
}
