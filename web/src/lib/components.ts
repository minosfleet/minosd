// What the console says under a cluster's Components table: why a part of
// them is not shown, or not known.

import type { ClusterComponents } from "../api/gen/minosd.schemas";

const KUBE_NOTE: Record<string, string> = {
  denied: "kube-system not readable: attach again to add the agent's Role there.",
  failed: "kube-system could not be read.",
  tooMany: "More than 256 Deployments or DaemonSets in kube-system: the first 256 are shown.",
  notReported: "The agent is older than the hub: attach again to see every component.",
};

/** What a part of Talos's report not answered means, as the note says it. */
const PART_NOTE: Record<string, string> = {
  staticPods: "Talos did not answer for the static pods: those rows are unknown.",
  services: "Talos did not answer for its services: etcd or the kubelet is unknown.",
  etcdStatus: "Talos did not answer for etcd status: its version is missing.",
  kubeletStatus: "Talos did not answer for kubelet status: its image is missing.",
};

/** What the notes under the table say, for the components as read. */
export function componentNotes(data: ClusterComponents | undefined, observed: boolean): string[] {
  if (!data) {
    return [];
  }
  const notes: string[] = [];
  // An agent that never reported says nothing of its age.
  const kube = KUBE_NOTE[data.kubernetes];
  if (kube && (data.kubernetes !== "notReported" || (observed && data.observedAt))) {
    notes.push(kube);
  }
  for (const part of data.talosNotRead) {
    notes.push(PART_NOTE[part] ?? `Talos did not answer for ${part}.`);
  }
  return notes;
}
