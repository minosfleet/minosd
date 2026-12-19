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
    what: "Talos holds no address of an API server, and the agent could not list the machines from the Kubernetes Nodes either",
    next: "First check that the agent may list the Nodes: an agent attached before that right needs attaching again. Then check that the control planes reach the cluster endpoint: Talos fills those addresses through it, so a name that resolves where nothing answers (split DNS) leaves them empty; a StaticHostConfig with the internal address fixes that.",
    commands: [logs, "kubectl get clusterrolebinding minosd-agent-nodes", "talosctl -n CONTROL_PLANE_IP get endpoints kube-apiserver", "talosctl -n CONTROL_PLANE_IP get resolvers"],
  },
};

/** The words for a reason; a reason this build does not know is a failed read. */
export function readFailureWords(reason: ReadFailureReason | string): Words {
  return words[reason] ?? failed;
}

/** The member list's problem code when it was made while Talos held no API server's address. */
export const NO_API_SERVER_ADDRESSES = "no-api-server-addresses";

/** Whether the cluster's conditions say that its machines were listed while Talos held no API server's address. */
export function missingAPIServerAddresses(conditions: readonly { reason?: string }[] | undefined): boolean {
  return (conditions ?? []).some((x) => x.reason === NO_API_SERVER_ADDRESSES);
}

/** What to check then: the machines are listed, from the Nodes, and apply and upgrade refuse the list. */
export const apiServerAddressesWords: Words = {
  what: "Talos holds no address of an API server, so the control planes' Talos may not reach the cluster endpoint",
  next: "The agent lists the machines from the Kubernetes Nodes, a control plane only where its own Talos says so, and apply and upgrade refuse that list until Talos holds the addresses again. Check that the control planes resolve the cluster endpoint to an address that answers; with split DNS, a StaticHostConfig with the internal address fixes it.",
  commands: ["talosctl -n CONTROL_PLANE_IP get endpoints kube-apiserver", "talosctl -n CONTROL_PLANE_IP get resolvers"],
};
